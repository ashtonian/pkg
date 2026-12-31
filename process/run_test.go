//go:build unit

package process

import (
	"errors"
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

func TestAFailureIsOneLineWithItsReasonsCauseFirst(t *testing.T) {
	first, second := errors.New("first"), errors.New("second")
	third := errors.Join(errors.New("third"), errors.New("fourth"))
	err := failure("tool", cause{ReasonTimeout, nil}, cause{ReasonExit, first}, cause{ReasonLingering, second}, cause{ReasonSupervision, third})
	require.EqualError(t, err, "execute tool: first; second; third; fourth")
	require.ErrorIs(t, err, first)
	require.ErrorIs(t, err, second)
	failed, ok := errors.AsType[*Error](err)
	require.True(t, ok)
	require.Equal(t, ReasonExit, failed.Reason)
	require.Equal(t, "tool", failed.Name)
	require.NoError(t, failure("tool", cause{ReasonExit, nil}))
}
