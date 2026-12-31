package state

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// A write's temporary file is called temporaryPrefix and a [rand.Text], which
// is at least temporaryLetters long and may grow.
const (
	temporaryPrefix  = ".state-"
	temporaryLetters = 26
)

// sweepBatch is how many names Sweep reads from the directory at a time.
const sweepBatch = 256

// Sweep removes the temporary files that writes left when their process was
// killed: the regular files with such a name that have not changed for age. It
// returns how many it removed, and stops at the first it cannot remove. Run it
// when a program starts, so that crashes do not fill the directory.
//
// age must be positive, and longer than any write to the directory takes. A
// write whose file is swept while it runs fails with nothing published. An
// hour suits documents of any size the package accepts.
func (d *Dir) Sweep(ctx context.Context, age time.Duration) (int, error) {
	if d.root == nil {
		err := errNotOpen()
		return 0, err
	}
	if age <= 0 {
		err := fmt.Errorf("state sweep age must be positive, got %s", age)
		return 0, err
	}
	names, err := temporaries(ctx, d.root)
	if err != nil {
		return 0, err
	}
	removed := 0
	before := time.Now().Add(-age)
	for _, name := range names {
		err = ctx.Err()
		if err != nil {
			return removed, err
		}
		info, err := d.root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			err = fmt.Errorf("sweep state directory: %w", err)
			return removed, err
		}
		changed := info.ModTime()
		if !regular(info) || changed.After(before) {
			continue
		}
		err = discard(d.root, name)
		if err != nil {
			err = fmt.Errorf("sweep state directory: %w", err)
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// temporaries is the names in root a write could have given its temporary
// file. It reads them all before any is removed: a directory that changes while
// it is read can skip entries.
func temporaries(ctx context.Context, root *os.Root) (names []string, err error) {
	directory, err := root.Open(".")
	if err != nil {
		err = fmt.Errorf("open state directory: %w", err)
		return nil, err
	}
	defer func() { err = errors.Join(err, directory.Close()) }()
	for {
		err = ctx.Err()
		if err != nil {
			return nil, err
		}
		batch, readErr := directory.Readdirnames(sweepBatch)
		for _, name := range batch {
			if temporary(name) {
				names = append(names, name)
			}
		}
		if errors.Is(readErr, io.EOF) {
			return names, nil
		}
		if readErr != nil {
			err = fmt.Errorf("read state directory: %w", readErr)
			return nil, err
		}
	}
}

func temporary(name string) bool {
	random, prefixed := strings.CutPrefix(name, temporaryPrefix)
	if !prefixed || len(random) < temporaryLetters {
		return false
	}
	other := strings.Trim(random, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567")
	base32 := other == ""
	return base32
}
