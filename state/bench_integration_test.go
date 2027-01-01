//go:build integration && (linux || darwin)

package state

import (
	"encoding/json"
	"testing"
	"time"
)

type benchState struct {
	Cursor  string            `json:"cursor"`
	Updated time.Time         `json:"updated"`
	Counts  map[string]int    `json:"counts"`
	Labels  map[string]string `json:"labels"`
}

func newBenchState() benchState {
	document := benchState{
		Cursor:  "0197f0a2c5d07d4f",
		Updated: time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC),
		Counts:  map[string]int{"read": 120, "written": 12, "failed": 1},
		Labels:  map[string]string{"host": "a", "region": "b"},
	}
	return document
}

func openBenchDir(b *testing.B) *Dir {
	b.Helper()
	dir, err := OpenDir(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		closeErr := dir.Close()
		if closeErr != nil {
			b.Error(closeErr)
		}
	})
	return dir
}

// BenchmarkDocument writes and reads one small JSON document. The disk's sync
// is most of a write.
func BenchmarkDocument(b *testing.B) {
	document := newBenchState()
	b.Run("write", func(b *testing.B) {
		dir := openBenchDir(b)
		b.ReportAllocs()
		for b.Loop() {
			err := dir.WriteJSON(b.Context(), "state.json", document)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("read", func(b *testing.B) {
		dir := openBenchDir(b)
		err := dir.WriteJSON(b.Context(), "state.json", document)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		for b.Loop() {
			var target benchState
			err = dir.ReadJSON(b.Context(), "state.json", &target)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("digest", func(b *testing.B) {
		data, err := json.Marshal(document)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		for b.Loop() {
			_, err = JSONDigest(data)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkLock takes and releases a free lock, and one that other goroutines
// want as often.
func BenchmarkLock(b *testing.B) {
	hold := func(b *testing.B, dir *Dir) {
		lock, err := dir.LockWait(b.Context(), "state.lock")
		if err != nil {
			b.Error(err)
			return
		}
		err = lock.Close()
		if err != nil {
			b.Error(err)
		}
	}
	b.Run("free", func(b *testing.B) {
		dir := openBenchDir(b)
		b.ReportAllocs()
		for b.Loop() {
			hold(b, dir)
		}
	})
	b.Run("contended", func(b *testing.B) {
		dir := openBenchDir(b)
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				hold(b, dir)
			}
		})
	})
}
