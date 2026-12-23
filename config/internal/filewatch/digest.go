package filewatch

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// Digest is what the file or directory at path holds, to compare with what it
// held before: a file's SHA-256, or one over each name directly in a
// directory with the digest of the file it leads to. A name leading anywhere
// else, such as a volume's ..data, counts by where it leads, and a directory
// that cannot be listed as an empty one. ok is false when path is neither a
// directory nor a file that can be read.
func Digest(path string) (sum [sha256.Size]byte, ok bool) {
	names, isDir := namesIn(path)
	if !isDir {
		data, err := os.ReadFile(path)
		if err != nil {
			return sum, false
		}
		sum = sha256.Sum256(data)
		return sum, true
	}
	held := sha256.New()
	for _, name := range names {
		entry := filepath.Join(path, name)
		_, _ = fmt.Fprintf(held, "%q %q\n", name, entryHolds(entry)) // a hash's Write never fails
	}
	copy(sum[:], held.Sum(nil))
	return sum, true
}

// entryHolds is a regular file's digest, or where any other path leads. Only
// a regular file is opened: reading a pipe would wait for its writer.
func entryHolds(path string) string {
	info, err := os.Stat(path)
	regular := err == nil && info.Mode().IsRegular()
	if !regular {
		target := resolvePath(path).target
		return target
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	held := string(sum[:])
	return held
}
