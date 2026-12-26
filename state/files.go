// Package state keeps small local state files safe to read and write from
// cooperating processes: bounded reads, atomic private writes, creation that
// refuses an existing entry, access through an [os.Root] that a renamed
// directory cannot redirect, a lock file, and a SHA-256 digest of a JSON
// document's content.
//
// Writes stage a mode-0600 temporary file, sync it, publish it by rename or
// by an exclusive link, then sync the directory. An error after publication
// leaves the new document in place, so read it before acting on the error. A
// context's error is never one of those: it means nothing was published, or
// that a read returned nothing.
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
	"path/filepath"
)

// ReadJSON decodes the JSON document in file, at most maxBytes long, into
// target, following symlinks. It fails as [ReadFile] does, and a decode error
// names the file.
func ReadJSON(ctx context.Context, file string, maxBytes int64, target any) error {
	data, err := ReadFile(ctx, file, maxBytes)
	if err != nil {
		return err
	}
	err = decodeDocument(ctx, file, data, target, false)
	return err
}

// ReadJSONStrict is ReadJSON that also refuses fields target does not have
// and anything after the document.
func ReadJSONStrict(ctx context.Context, file string, maxBytes int64, target any) error {
	data, err := ReadFile(ctx, file, maxBytes)
	if err != nil {
		return err
	}
	err = decodeDocument(ctx, file, data, target, true)
	return err
}

// ReadJSONAt is ReadJSON for the leaf name in root. It refuses a symlink.
func ReadJSONAt(ctx context.Context, root *os.Root, name string, maxBytes int64, target any) error {
	data, err := ReadFileAt(ctx, root, name, maxBytes)
	if err != nil {
		return err
	}
	err = decodeDocument(ctx, name, data, target, false)
	return err
}

// ReadJSONStrictAt is ReadJSONStrict for the leaf name in root. It refuses
// a symlink.
func ReadJSONStrictAt(ctx context.Context, root *os.Root, name string, maxBytes int64, target any) error {
	data, err := ReadFileAt(ctx, root, name, maxBytes)
	if err != nil {
		return err
	}
	err = decodeDocument(ctx, name, data, target, true)
	return err
}

func decodeDocument(ctx context.Context, name string, data []byte, target any, strict bool) error {
	err := ctx.Err()
	if err != nil {
		return err
	}
	if !strict {
		err = json.Unmarshal(data, target)
		if err != nil {
			err = fmt.Errorf("decode state %s: %w", name, err)
			return err
		}
		return nil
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

// WriteJSON replaces file atomically with value as indented JSON, mode 0600,
// creating missing parent directories with mode 0700. A symlink at file is
// replaced by the document, not written through. A document over maxBytes is
// refused before anything is created, with an error that matches [ErrTooLarge].
func WriteJSON(ctx context.Context, file string, maxBytes int64, value any) error {
	err := commitFile(ctx, file, maxBytes, jsonDocument(value), true)
	return err
}

// WriteBytes is WriteJSON for a copy of data as it is.
func WriteBytes(ctx context.Context, file string, maxBytes int64, data []byte) error {
	err := commitFile(ctx, file, maxBytes, bytesDocument(data), true)
	return err
}

// CreateJSON is WriteJSON that creates file only if no entry, symlinks
// included, has its name; otherwise its error matches fs.ErrExist.
func CreateJSON(ctx context.Context, file string, maxBytes int64, value any) error {
	err := commitFile(ctx, file, maxBytes, jsonDocument(value), false)
	return err
}

// CreateBytes is CreateJSON for a copy of data as it is.
func CreateBytes(ctx context.Context, file string, maxBytes int64, data []byte) error {
	err := commitFile(ctx, file, maxBytes, bytesDocument(data), false)
	return err
}

// WriteJSONAt is WriteJSON for the leaf name in root.
func WriteJSONAt(ctx context.Context, root *os.Root, name string, maxBytes int64, value any) error {
	err := commitLeaf(ctx, root, name, maxBytes, jsonDocument(value), true)
	return err
}

// WriteBytesAt is WriteBytes for the leaf name in root.
func WriteBytesAt(ctx context.Context, root *os.Root, name string, maxBytes int64, data []byte) error {
	err := commitLeaf(ctx, root, name, maxBytes, bytesDocument(data), true)
	return err
}

// CreateJSONAt is CreateJSON for the leaf name in root.
func CreateJSONAt(ctx context.Context, root *os.Root, name string, maxBytes int64, value any) error {
	err := commitLeaf(ctx, root, name, maxBytes, jsonDocument(value), false)
	return err
}

// CreateBytesAt is CreateBytes for the leaf name in root.
func CreateBytesAt(ctx context.Context, root *os.Root, name string, maxBytes int64, data []byte) error {
	err := commitLeaf(ctx, root, name, maxBytes, bytesDocument(data), false)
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

func encodeDocument(ctx context.Context, name string, maxBytes int64, content document) ([]byte, error) {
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
	if size > maxBytes {
		err = tooLarge(name, size, maxBytes)
		return nil, err
	}
	err = ctx.Err()
	if err != nil {
		return nil, err
	}
	return data, nil
}

func commitFile(ctx context.Context, file string, maxBytes int64, content document, replace bool) (err error) {
	name := filepath.Base(file)
	if file == "" || os.IsPathSeparator(file[len(file)-1]) || !stateName(name) {
		err = fmt.Errorf("state path %q must end in a file name", file)
		return err
	}
	err = checkBound(maxBytes)
	if err != nil {
		return err
	}
	err = writePlatform()
	if err != nil {
		return err
	}
	data, err := encodeDocument(ctx, file, maxBytes, content)
	if err != nil {
		return err
	}
	directory := filepath.Dir(file)
	err = os.MkdirAll(directory, 0o700)
	if err != nil {
		err = fmt.Errorf("create state directory: %w", err)
		return err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		err = fmt.Errorf("open state directory: %w", err)
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	err = commitAt(ctx, root, name, data, replace)
	return err
}

func commitLeaf(ctx context.Context, root *os.Root, name string, maxBytes int64, content document, replace bool) error {
	err := checkLeaf(root, name)
	if err != nil {
		return err
	}
	err = checkBound(maxBytes)
	if err != nil {
		return err
	}
	err = writePlatform()
	if err != nil {
		return err
	}
	data, err := encodeDocument(ctx, name, maxBytes, content)
	if err != nil {
		return err
	}
	err = commitAt(ctx, root, name, data, replace)
	return err
}

func stateName(name string) bool {
	ok := name != "" && name != "." && name != ".." && !filepath.IsAbs(name) && filepath.Base(name) == name
	return ok
}

func commitAt(ctx context.Context, root *os.Root, name string, data []byte, replace bool) (err error) {
	ctxErr := ctx.Err()
	if ctxErr != nil {
		return ctxErr
	}
	temporary := ".ops-state-" + rand.Text()
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		err = fmt.Errorf("create state temporary file: %w", err)
		return err
	}
	defer func() {
		if file != nil {
			err = errors.Join(err, file.Close())
		}
		if temporary != "" {
			removeErr := root.Remove(temporary)
			if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				err = errors.Join(err, removeErr)
			}
		}
	}()
	chmodErr := file.Chmod(0o600)
	if chmodErr != nil {
		return chmodErr
	}
	_, writeErr := file.Write(data)
	if writeErr != nil {
		err = fmt.Errorf("write state: %w", writeErr)
		return err
	}
	syncErr := file.Sync()
	if syncErr != nil {
		err = fmt.Errorf("sync state: %w", syncErr)
		return err
	}
	closeErr := file.Close()
	file = nil
	if closeErr != nil {
		err = fmt.Errorf("close state: %w", closeErr)
		return err
	}
	ctxErr = ctx.Err()
	if ctxErr != nil {
		return ctxErr
	}
	if replace {
		renameErr := root.Rename(temporary, name)
		if renameErr != nil {
			err = fmt.Errorf("replace state: %w", renameErr)
			return err
		}
	} else {
		linkErr := root.Link(temporary, name)
		if linkErr != nil {
			err = fmt.Errorf("create state: %w", linkErr)
			return err
		}
		removeErr := root.Remove(temporary)
		if removeErr != nil {
			err = fmt.Errorf("remove committed state temporary file: %w", removeErr)
			return err
		}
	}
	temporary = ""
	// The document is published: finish making it durable whatever ctx says, so
	// that ctx's error keeps meaning nothing was written.
	err = syncDirectory(root)
	return err
}
