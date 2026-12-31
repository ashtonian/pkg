package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// DefaultMaxBytes is the byte bound of a [Dir] that [WithMaxBytes] gives no
// other.
const DefaultMaxBytes = 1 << 20

// Dir is a directory of state files. Its methods take a file's leaf name,
// never a path, and work through an [os.Root]: renaming or replacing the
// directory's path does not redirect them, and they follow no symlink. A Dir
// is safe for concurrent use. Get one from [OpenDir] or [NewDir].
type Dir struct {
	root     *os.Root
	maxBytes int64
	// owned reports that Close closes root.
	owned bool
}

// Option configures a [Dir].
type Option func(*Dir)

// WithMaxBytes bounds each file the Dir reads or writes, from 1 byte to
// 128 MiB. The default is [DefaultMaxBytes]. Files that need different bounds
// take a Dir each, over one root with [NewDir].
func WithMaxBytes(maxBytes int64) Option {
	option := func(d *Dir) {
		d.maxBytes = maxBytes
	}
	return option
}

// OpenDir opens directory, creating it and its missing parents with mode 0700.
// To leave a missing directory missing, open it with [os.OpenRoot] and pass it
// to [NewDir]. The caller closes the Dir.
func OpenDir(directory string, options ...Option) (*Dir, error) {
	d, err := newDir(options)
	if err != nil {
		return nil, err
	}
	if directory == "" {
		err = errors.New("state directory must not be empty")
		return nil, err
	}
	err = os.MkdirAll(directory, 0o700)
	if err != nil {
		err = fmt.Errorf("create state directory: %w", err)
		return nil, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		err = fmt.Errorf("open state directory: %w", err)
		return nil, err
	}
	d.root, d.owned = root, true
	return d, nil
}

// NewDir is a Dir over root, which stays the caller's to close.
func NewDir(root *os.Root, options ...Option) (*Dir, error) {
	d, err := newDir(options)
	if err != nil {
		return nil, err
	}
	if root == nil {
		err = errors.New("state root must not be nil")
		return nil, err
	}
	d.root = root
	return d, nil
}

func newDir(options []Option) (*Dir, error) {
	d := &Dir{maxBytes: DefaultMaxBytes}
	for _, option := range options {
		option(d)
	}
	err := checkBound(d.maxBytes)
	if err != nil {
		return nil, err
	}
	return d, nil
}

// Close closes the directory that [OpenDir] opened. It releases no [Lock], and
// closes nothing for a Dir from [NewDir].
func (d *Dir) Close() error {
	if !d.owned {
		return nil
	}
	err := d.root.Close()
	return err
}

// check refuses a Dir without a root, and a name that is not a leaf of it.
func (d *Dir) check(name string) error {
	if d.root == nil {
		err := errNotOpen()
		return err
	}
	leaf := name != "" && name != "." && name != ".." && !filepath.IsAbs(name) && filepath.Base(name) == name
	if !leaf {
		err := fmt.Errorf("state name %q must be one leaf name", name)
		return err
	}
	return nil
}

// errNotOpen refuses the zero Dir.
func errNotOpen() error {
	err := errors.New("state directory is not open: use OpenDir or NewDir")
	return err
}
