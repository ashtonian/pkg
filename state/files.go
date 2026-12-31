// Package state keeps small local state files safe to read and write from
// cooperating processes: bounded reads, atomic private writes, creation that
// refuses an existing entry, access through an [os.Root] that a renamed
// directory cannot redirect, a lock file, and a SHA-256 digest of a JSON
// document's content.
//
// A write stages a mode-0600 temporary file, syncs it, publishes it by rename
// or by an exclusive link, then syncs the directory. An error that matches
// [ErrPublished] came after publication: the new document is in place. Any
// other error, a context's included, means nothing was published.
package state

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// ReadBytes returns the exact bytes of the regular file called name. A file
// over the Dir's bound matches [ErrTooLarge], a missing one [os.ErrNotExist],
// and a symlink, FIFO, device or directory [ErrNotRegular], refused without
// blocking. A context that ends before the end of the file is reached returns
// its error and no data.
func (d *Dir) ReadBytes(ctx context.Context, name string) ([]byte, error) {
	err := ctx.Err()
	if err != nil {
		return nil, err
	}
	err = d.check(name)
	if err != nil {
		return nil, err
	}
	info, err := d.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	err = checkInput(info, name, d.maxBytes)
	if err != nil {
		return nil, err
	}
	file, err := d.root.OpenFile(name, os.O_RDONLY|nonblockingReadFlag(), 0)
	if err != nil {
		return nil, err
	}
	data, err := readAndCloseRegular(ctx, file, name, info, d.maxBytes)
	return data, err
}

// ReadJSON decodes the JSON document called name into target. It fails as
// [Dir.ReadBytes] does, and a decode error names the file. Discard target
// after an error.
func (d *Dir) ReadJSON(ctx context.Context, name string, target any) error {
	data, err := d.readDocument(ctx, name)
	if err != nil {
		return err
	}
	err = json.Unmarshal(data, target)
	if err != nil {
		err = fmt.Errorf("decode state %s: %w", name, err)
		return err
	}
	return nil
}

// ReadJSONStrict is ReadJSON that also refuses fields target does not have
// and anything after the document.
func (d *Dir) ReadJSONStrict(ctx context.Context, name string, target any) error {
	data, err := d.readDocument(ctx, name)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(target)
	if err != nil {
		err = fmt.Errorf("decode state %s: %w", name, err)
		return err
	}
	var extra any
	err = decoder.Decode(&extra)
	if !errors.Is(err, io.EOF) {
		err = fmt.Errorf("decode state %s: it must contain exactly one JSON document", name)
		return err
	}
	return nil
}

// readDocument is ReadBytes that checks ctx once more before the decode.
func (d *Dir) readDocument(ctx context.Context, name string) ([]byte, error) {
	data, err := d.ReadBytes(ctx, name)
	if err != nil {
		return nil, err
	}
	err = ctx.Err()
	if err != nil {
		return nil, err
	}
	return data, nil
}

// WriteJSON replaces the file called name atomically with value as indented
// JSON, mode 0600. A symlink with that name is replaced by the document, not
// written through. A document over the Dir's bound is refused before anything
// is created, with an error that matches [ErrTooLarge].
func (d *Dir) WriteJSON(ctx context.Context, name string, value any) error {
	err := d.commit(ctx, name, jsonDocument(value), true)
	return err
}

// WriteBytes is WriteJSON for a copy of data as it is.
func (d *Dir) WriteBytes(ctx context.Context, name string, data []byte) error {
	err := d.commit(ctx, name, bytesDocument(data), true)
	return err
}

// CreateJSON is WriteJSON that creates the file only if no entry, symlinks
// included, has its name; otherwise its error matches [os.ErrExist].
func (d *Dir) CreateJSON(ctx context.Context, name string, value any) error {
	err := d.commit(ctx, name, jsonDocument(value), false)
	return err
}

// CreateBytes is CreateJSON for a copy of data as it is.
func (d *Dir) CreateBytes(ctx context.Context, name string, data []byte) error {
	err := d.commit(ctx, name, bytesDocument(data), false)
	return err
}

// document produces what a write publishes, once the write's arguments are
// known to be good.
type document func() ([]byte, error)

func jsonDocument(value any) document {
	encode := func() ([]byte, error) {
		data, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return nil, err
		}
		data = append(data, '\n')
		return data, nil
	}
	return encode
}

func bytesDocument(data []byte) document {
	clone := func() ([]byte, error) {
		content := bytes.Clone(data)
		return content, nil
	}
	return clone
}

func (d *Dir) commit(ctx context.Context, name string, content document, replace bool) error {
	err := d.check(name)
	if err != nil {
		return err
	}
	err = writePlatform()
	if err != nil {
		return err
	}
	data, err := d.encode(ctx, name, content)
	if err != nil {
		return err
	}
	temporary, err := stage(ctx, d.root, data)
	if err != nil {
		return err
	}
	err = publish(d.root, temporary, name, replace)
	if err != nil {
		err = errors.Join(err, discard(d.root, temporary))
		return err
	}
	// The document is published: finish making it durable whatever ctx says, so
	// that ctx's error keeps meaning nothing was written.
	discardErr := discard(d.root, temporary)
	syncErr := syncDirectory(d.root)
	err = errors.Join(discardErr, syncErr)
	if err != nil {
		err = fmt.Errorf("state file %s %w: %w", name, ErrPublished, err)
		return err
	}
	return nil
}

func (d *Dir) encode(ctx context.Context, name string, content document) ([]byte, error) {
	err := ctx.Err()
	if err != nil {
		return nil, err
	}
	data, err := content()
	if err != nil {
		err = fmt.Errorf("encode state %s: %w", name, err)
		return nil, err
	}
	size := int64(len(data))
	if size > d.maxBytes {
		err = tooLarge(name, size, d.maxBytes)
		return nil, err
	}
	err = ctx.Err()
	if err != nil {
		return nil, err
	}
	return data, nil
}

// stage writes data to a new temporary file in root, synced and closed, and
// returns its name. After an error, and when ctx has ended, it leaves none.
func stage(ctx context.Context, root *os.Root, data []byte) (string, error) {
	temporary := temporaryPrefix + rand.Text()
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		err = fmt.Errorf("create state temporary file: %w", err)
		return "", err
	}
	err = fill(file, data)
	closeErr := file.Close()
	if err == nil && closeErr != nil {
		err = fmt.Errorf("close state: %w", closeErr)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		err = errors.Join(err, discard(root, temporary))
		return "", err
	}
	return temporary, nil
}

func fill(file *os.File, data []byte) error {
	// The umask can have taken bits from the mode the file was created with.
	err := file.Chmod(0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err != nil {
		err = fmt.Errorf("write state: %w", err)
		return err
	}
	err = file.Sync()
	if err != nil {
		err = fmt.Errorf("sync state: %w", err)
		return err
	}
	return nil
}

func publish(root *os.Root, temporary, name string, replace bool) error {
	if replace {
		err := root.Rename(temporary, name)
		if err != nil {
			err = fmt.Errorf("replace state: %w", err)
			return err
		}
		return nil
	}
	err := root.Link(temporary, name)
	if err != nil {
		err = fmt.Errorf("create state: %w", err)
		return err
	}
	return nil
}

// discard removes a write's temporary file, which a rename or a [Dir.Sweep]
// may already have taken.
func discard(root *os.Root, temporary string) error {
	err := root.Remove(temporary)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		err = fmt.Errorf("remove state temporary file: %w", err)
		return err
	}
	return nil
}
