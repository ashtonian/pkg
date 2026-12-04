//go:build integration

package corpus_test

import (
	"flag"
	"os"
	"testing"

	"github.com/ashtonian/pkg/quarry/internal/corpus"
)

// TestMain registers -update, with which TestCapabilityMatrix rewrites the
// capability matrix in docs/capabilities.md instead of comparing it.
func TestMain(m *testing.M) {
	flag.Bool("update", false, "rewrite the capability matrix in docs/capabilities.md from the code")
	flag.Parse()
	os.Exit(m.Run())
}

func TestCapabilityMatrix(t *testing.T) {
	corpus.CheckCapabilityMatrix(t)
}
