//go:build !darwin

package config

import (
	"io"
	"os"
)

// readAll reads f to its end, at most limit bytes of it.
func readAll(f *os.File, limit int64) ([]byte, error) {
	bounded := io.LimitReader(f, limit)
	data, err := io.ReadAll(bounded)
	return data, err
}
