package filewatch

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Digest is what the file or directory at path holds, to compare with what it
// held before: a regular file's SHA-256, or one over each name directly in a
// directory with the digest of the file it leads to. A name leading anywhere
// else, such as a volume's ..data, counts by where it leads, and a directory
// that cannot be listed as an empty one. ok is false when path is neither a
// directory nor a regular file that can be read: any other path, a pipe say,
// is not opened, since reading it would wait for its writer.
func Digest(path string) (sum [sha256.Size]byte, ok bool) {
	names, isDir := namesIn(path)
	if !isDir {
		if !isRegular(path) {
			return sum, false
		}
		sum, ok = hashFile(path)
		return sum, ok
	}
	held := sha256.New()
	for _, name := range names {
		entry := filepath.Join(path, name)
		_, _ = fmt.Fprintf(held, "%q %q\n", name, entryHolds(entry)) // a hash's Write never fails
	}
	copy(sum[:], held.Sum(nil))
	return sum, true
}

// entryHolds is a regular file's digest, or where any other path leads.
func entryHolds(path string) string {
	if !isRegular(path) {
		target := resolvePath(path).target
		return target
	}
	sum, ok := hashFile(path)
	if !ok {
		return ""
	}
	held := string(sum[:])
	return held
}

func isRegular(path string) bool {
	info, err := os.Stat(path)
	regular := err == nil && info.Mode().IsRegular()
	return regular
}

// hashFile is the SHA-256 of the file at path, hashed as it is read: a file
// of any size costs one buffer. ok is false when it cannot be read.
func hashFile(path string) (sum [sha256.Size]byte, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return sum, false
	}
	defer func() { _ = f.Close() }() // nothing was written through it
	held := sha256.New()
	_, err = io.Copy(held, f)
	if err != nil {
		return sum, false
	}
	copy(sum[:], held.Sum(nil))
	return sum, true
}
