//go:build unit || concurrency

package parse

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/backend"
)

// checkedItem is a row of the items table checkingProvider's reads find.
type checkedItem struct {
	ID string `json:"id" db:"id"`
}

// itemsCatalog is the catalog of the items table.
func itemsCatalog() core.Catalog {
	read := core.Catalog{"items": {"id": {Type: "text", Base: "text"}}}
	return read
}

// scriptedReader is a catalog reader whose read is the test's: read is
// given the read's number, from 1.
type scriptedReader struct {
	mu    sync.Mutex
	reads int
	read  func(ctx context.Context, n int) (core.Catalog, error)
}

func (s *scriptedReader) ReadCatalog(ctx context.Context, _ string, _ []string) (core.Catalog, error) {
	s.mu.Lock()
	s.reads++
	n := s.reads
	s.mu.Unlock()
	return s.read(ctx, n)
}

// checkedItems is the items resource on a provider whose catalog reader
// is reader.
func checkedItems(t *testing.T, reader backend.CatalogReader) *Resource[checkedItem] {
	t.Helper()
	p := NewProvider(backend.Provider{Name: "postgres", Dialect: filter.PostgresDialect{}, Capabilities: backend.AllCapabilities, Catalog: reader})
	items, err := NewResource[checkedItem](p, "items")
	require.NoError(t, err)
	return items
}

// traceKey holds a value of the context of the caller that starts a read.
type traceKey struct{}

// A read outlives the caller that started it: that caller's context ending
// returns its error to that caller alone, while the read, under the
// caller's values but not its cancellation, answers the callers still
// waiting on it, which start no read of their own, and caches the facts.
func TestCheck_AReadOutlivesTheCallerThatStartedIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var trace any
		reader := &scriptedReader{read: func(ctx context.Context, _ int) (core.Catalog, error) {
			trace = ctx.Value(traceKey{})
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return itemsCatalog(), nil
		}}
		items := checkedItems(t, reader)
		starting, cancel := context.WithCancel(context.WithValue(t.Context(), traceKey{}, "trace-1"))
		var started error
		var starter sync.WaitGroup
		starter.Go(func() { started = items.checked(starting) })
		synctest.Wait()
		waited := make([]error, 2)
		var waiters sync.WaitGroup
		for i := range waited {
			waiters.Go(func() { waited[i] = items.checked(t.Context()) })
		}
		synctest.Wait()
		cancel()
		starter.Wait()
		require.ErrorIs(t, started, context.Canceled, "the starter returns as its context ends, before the read does")
		close(release)
		waiters.Wait()
		for _, err := range waited {
			require.NoError(t, err)
		}
		assert.Equal(t, 1, reader.reads, "one query answers every waiter")
		assert.Equal(t, "trace-1", trace, "the read keeps the starter's values")
		require.NoError(t, items.checked(t.Context()))
		assert.Equal(t, 1, reader.reads, "the verdict is cached")
		assert.Equal(t, itemsCatalog(), items.provider.typing(), "the facts type the statements")
	})
}

// crashEnv names the environment variable under which
// TestCheck_APanicNoCallerTakesEndsTheProcess runs its read in a process
// of its own.
const crashEnv = "PARSE_CHECK_PANIC_IN_A_PROCESS_OF_ITS_OWN"

// A read that panics once the caller that started it has stopped waiting
// has no caller to raise the panic in, so its own goroutine raises it and
// the process ends, as any goroutine's unrecovered panic ends it, rather
// than the panic being swallowed.
func TestCheck_APanicNoCallerTakesEndsTheProcess(t *testing.T) {
	mode := os.Getenv(crashEnv)
	if mode == "1" {
		release := make(chan struct{})
		reader := &scriptedReader{read: func(context.Context, int) (core.Catalog, error) {
			<-release
			panic("an observer that panics")
		}}
		items := checkedItems(t, reader)
		gone, leave := context.WithCancel(t.Context())
		leave()
		err := items.checked(gone)
		require.ErrorIs(t, err, context.Canceled)
		close(release)
		<-t.Context().Done()
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCheck_APanicNoCallerTakesEndsTheProcess$", "-test.timeout=60s")
	cmd.Env = append(os.Environ(), crashEnv+"=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit, "the process ends: %s", out)
	assert.Contains(t, string(out), "panic: an observer that panics")
}

// A read that panics, as an observer's panic in it does, ends the read for
// the callers waiting on it with ErrStagePanicked and caches nothing, so
// the next caller reads again.
func TestCheck_APanickingReadLeavesTheCheckPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		reader := &scriptedReader{read: func(_ context.Context, n int) (core.Catalog, error) {
			if n == 1 {
				<-release
				panic("an observer that panics")
			}
			return itemsCatalog(), nil
		}}
		items := checkedItems(t, reader)
		var panicked any
		var waited error
		var wg sync.WaitGroup
		wg.Go(func() {
			defer func() { panicked = recover() }()
			_ = items.checked(t.Context())
		})
		synctest.Wait()
		wg.Go(func() { waited = items.checked(t.Context()) })
		synctest.Wait()
		close(release)
		wg.Wait()
		assert.Equal(t, "an observer that panics", panicked)
		require.ErrorIs(t, waited, ErrStagePanicked)
		require.NoError(t, items.checked(t.Context()))
		assert.Equal(t, 2, reader.reads)
	})
}

// A resource declared again while a read covers it, as Relate declares it,
// is not answered by that read, which read its tables as they were: the
// caller reads again.
func TestCheck_ADeclarationDuringAReadIsReadAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		reader := &scriptedReader{read: func(_ context.Context, n int) (core.Catalog, error) {
			if n == 1 {
				<-release
			}
			return itemsCatalog(), nil
		}}
		items := checkedItems(t, reader)
		var err error
		var wg sync.WaitGroup
		wg.Go(func() { err = items.checked(t.Context()) })
		synctest.Wait()
		require.NoError(t, items.declare(items.desc))
		close(release)
		wg.Wait()
		require.NoError(t, err)
		assert.Equal(t, 2, reader.reads)
	})
}

// A read that fails reaches every caller waiting on it, once each, and
// caches nothing.
func TestCheck_AFailedReadReachesEveryWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lost := errors.New("connection lost")
		release := make(chan struct{})
		reader := &scriptedReader{read: func(_ context.Context, n int) (core.Catalog, error) {
			if n == 1 {
				<-release
				return nil, lost
			}
			return itemsCatalog(), nil
		}}
		items := checkedItems(t, reader)
		errs := make([]error, 3)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { errs[i] = items.checked(t.Context()) })
			synctest.Wait()
		}
		close(release)
		wg.Wait()
		for _, err := range errs {
			require.ErrorIs(t, err, lost)
		}
		assert.Equal(t, 1, reader.reads, "one read for every waiter")
		require.NoError(t, items.checked(t.Context()))
		assert.Equal(t, 2, reader.reads)
	})
}
