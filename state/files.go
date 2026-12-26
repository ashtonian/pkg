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
// target, following symlinks. A missing file's error matches os.ErrNotExist.
func ReadJSON(ctx context.Context, file string, maxBytes int64, target any) error {
	err := readJSON(ctx, file, maxBytes, target, false)
	return err
}

// ReadJSONStrict is ReadJSON that also refuses fields target does not have
// and anything after the document.
func ReadJSONStrict(ctx context.Context, file string, maxBytes int64, target any) error {
	err := readJSON(ctx, file, maxBytes, target, true)
	return err
}
func readJSON(ctx context.Context, file string, maxBytes int64, target any, strict bool) error {
	data, err := ReadFile(ctx, file, maxBytes)
	if err != nil {
		return err
	}
	err = decodeDocument(ctx, data, target, strict)
	return err
}

func decodeDocument(ctx context.Context, data []byte, target any, strict bool) error {
	err := ctx.Err()
	if err != nil {
		return err
	}
	if strict {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		err = decoder.Decode(target)
		if err != nil {
			err = fmt.Errorf("decode state: %w", err)
			return err
		}
		var extra any
		err = decoder.Decode(&extra)
		if !errors.Is(err, io.EOF) {
			err = errors.New("state must contain exactly one JSON document")
			return err
		}
	} else {
		err = json.Unmarshal(data, target)
		if err != nil {
			err = fmt.Errorf("decode state: %w", err)
			return err
		}
	}
	return nil
}

// WriteJSON replaces file atomically with value as indented JSON, mode 0600,
// creating missing parent directories with mode 0700. A symlink at file is
// replaced by the document, not written through. It has no size bound: use
// WriteJSONBounded for values sized from outside input.
func WriteJSON(ctx context.Context, file string, value any) error {
	err := writeJSON(ctx, file, value, 0)
	return err
}

// WriteJSONBounded is WriteJSON that refuses, before creating anything, a
// document larger than maxBytes, which must be 1 byte to 128 MiB.
func WriteJSONBounded(ctx context.Context, file string, maxBytes int64, value any) error {
	if maxBytes <= 0 || maxBytes > 128<<20 {
		err := errors.New("state write bound must be between 1 byte and 128 MiB")
		return err
	}
	err := writeJSON(ctx, file, value, maxBytes)
	return err
}
func writeJSON(ctx context.Context, file string, value any, maxBytes int64) (err error) {
	err = commitJSON(ctx, file, value, maxBytes, true)
	return err
}

// CreateJSONBounded is WriteJSONBounded that creates file only if no entry,
// symlinks included, has its name; otherwise its error matches fs.ErrExist.
func CreateJSONBounded(ctx context.Context, file string, maxBytes int64, value any) error {
	if maxBytes <= 0 || maxBytes > 128<<20 {
		err := errors.New("state write bound must be between 1 byte and 128 MiB")
		return err
	}
	err := commitJSON(ctx, file, value, maxBytes, false)
	return err
}

func encodeJSON(ctx context.Context, value any, maxBytes int64) ([]byte, error) {
	err := ctx.Err()
	if err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		err = fmt.Errorf("encode state: %w", err)
		return nil, err
	}
	data = append(data, '\n')
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		err = errors.New("state document exceeds write bound")
		return nil, err
	}
	err = ctx.Err()
	return data, err
}

func commitJSON(ctx context.Context, file string, value any, maxBytes int64, replace bool) (err error) {
	matched := file == "" || os.IsPathSeparator(file[len(file)-1]) || !stateName(filepath.Base(file))
	if matched {
		err = errors.New("state destination requires a file name")
		return err
	}
	err = writePlatform()
	if err != nil {
		return err
	}
	data, err := encodeJSON(ctx, value, maxBytes)
	if err != nil {
		return err
	}
	directory := filepath.Dir(file)
	mkdirAllErr := os.MkdirAll(directory, 0o700)
	if mkdirAllErr != nil {
		err = fmt.Errorf("create state directory: %w", mkdirAllErr)
		return err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		err = fmt.Errorf("open state directory: %w", err)
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	err = commitAt(ctx, root, filepath.Base(file), data, replace)
	return err
}

func stateName(name string) bool {
	ok := name != "" && name != "." && name != ".." && !filepath.IsAbs(name) && filepath.Base(name) == name
	return ok
}

// ReadJSONStrictAt is ReadJSONStrict for the leaf name in root. It refuses
// a symlink.
func ReadJSONStrictAt(ctx context.Context, root *os.Root, name string, maxBytes int64, target any) error {
	data, err := ReadFileAt(ctx, root, name, maxBytes)
	if err != nil {
		return err
	}
	err = decodeDocument(ctx, data, target, true)
	return err
}

// WriteJSONAt replaces the leaf name in root atomically with value as
// indented JSON, mode 0600, at most maxBytes long.
func WriteJSONAt(ctx context.Context, root *os.Root, name string, maxBytes int64, value any) error {
	err := writeAt(ctx, root, name, maxBytes, value, true)
	return err
}

// WriteBytesAt replaces the leaf name in root atomically with a copy of data,
// mode 0600, at most maxBytes long.
func WriteBytesAt(ctx context.Context, root *os.Root, name string, maxBytes int64, data []byte) error {
	if root == nil || !stateName(name) || maxBytes <= 0 || maxBytes > 128<<20 || int64(len(data)) > maxBytes {
		err := errors.New("rooted byte write requires a directory, leaf name and bounded content")
		return err
	}
	err := ctx.Err()
	if err != nil {
		return err
	}
	err = commitAt(ctx, root, name, bytes.Clone(data), true)
	return err
}

// CreateJSONAt is WriteJSONAt that creates name only if no entry has it;
// otherwise its error matches fs.ErrExist.
func CreateJSONAt(ctx context.Context, root *os.Root, name string, maxBytes int64, value any) error {
	err := writeAt(ctx, root, name, maxBytes, value, false)
	return err
}

func writeAt(ctx context.Context, root *os.Root, name string, maxBytes int64, value any, replace bool) error {
	if root == nil || !stateName(name) || maxBytes <= 0 || maxBytes > 128<<20 {
		err := errors.New("rooted state write requires a directory, leaf name and bounded size")
		return err
	}
	data, err := encodeJSON(ctx, value, maxBytes)
	if err != nil {
		return err
	}
	err = commitAt(ctx, root, name, data, replace)
	return err
}

func commitAt(ctx context.Context, root *os.Root, name string, data []byte, replace bool) (err error) {
	ctxErr := ctx.Err()
	if ctxErr != nil {
		return ctxErr
	}
	err = writePlatform()
	if err != nil {
		return err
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

// CreateBytesAt is WriteBytesAt that creates name only if no entry has it;
// otherwise its error matches fs.ErrExist.
func CreateBytesAt(ctx context.Context, root *os.Root, name string, maxBytes int64, data []byte) error {
	if root == nil || !stateName(name) || maxBytes < 1 || maxBytes > 128<<20 || int64(len(data)) > maxBytes {
		err := errors.New("byte creation requires a rooted bounded payload")
		return err
	}
	err := commitAt(ctx, root, name, bytes.Clone(data), false)
	return err
}
