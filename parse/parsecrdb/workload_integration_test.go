//go:build integration

package parsecrdb_test

import (
	"testing"

	"github.com/ashtonian/pkg/parse/internal/corpus"
)

// TestWorkload judges the corpus's workload on a schema of the CockroachDB test server: each request's
// answer, and on a SQL engine the hand-written statements' answer and every
// statement's plan against its budget.
func TestWorkload(t *testing.T) { corpus.RunWorkload(t, corpusEngine()) }

// BenchmarkWorkload times each request of the workload through parse and,
// on a SQL engine, through the hand-written statements.
func BenchmarkWorkload(b *testing.B) { corpus.BenchWorkload(b, corpusEngine()) }
