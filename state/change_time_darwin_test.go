//go:build integration

package state

import (
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// changeTime is when info's inode last changed.
func changeTime(t *testing.T, info os.FileInfo) time.Time {
	t.Helper()
	stat, ok := info.Sys().(*syscall.Stat_t)
	require.True(t, ok)
	seconds, nanoseconds := stat.Ctimespec.Unix()
	changed := time.Unix(seconds, nanoseconds)
	return changed
}
