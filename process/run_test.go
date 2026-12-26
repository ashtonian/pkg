//go:build unit

package process

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNewNamesTheOptionItRefuses(t *testing.T) {
	tests := []struct {
		name    string
		options []Option
		want    string
	}{
		{"zero timeout", []Option{WithTimeout(0)}, "process: timeout must be positive, got 0s"},
		{"negative grace", []Option{WithGrace(-time.Second)}, "process: grace must be positive, got -1s"},
		{"no output", []Option{WithMaxOutputBytes(0)}, "process: max output bytes must be between 1 and 67108864, got 0"},
		{"too much output", []Option{WithMaxOutputBytes(1 << 30)}, "process: max output bytes must be between 1 and 67108864, got 1073741824"},
		{"the first of three", []Option{WithMaxOutputBytes(0), WithGrace(0), WithTimeout(0)}, "process: timeout must be positive, got 0s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			supervisor, err := New(tt.options...)
			require.EqualError(t, err, tt.want)
			require.Nil(t, supervisor)
		})
	}
}
