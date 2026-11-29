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
	assert.Contains(t, string(out), "reading the catalog: panicked: an observer that panics", "it ends with the read's *CatalogPanicError")
}

// observerThatPanics panics with value as an observer's StageEnd that
// panics does, in a frame the read's stack names.
func observerThatPanics(value error) {
	panic(value)
}

// A read that panics, as an observer's panic in it does, panics the caller
// that started it and fails every other caller waiting on it as soon as it
// ends, all with one *CatalogPanicError holding the panic's value and the
// read's stack. It answers no check and types no statement, so the next
// caller reads again.
func TestCheck_APanickingReadReachesEveryWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		errObserverPanicked := errors.New("an observer that panics")
		release := make(chan struct{})
		reader := &scriptedReader{read: func(_ context.Context, n int) (core.Catalog, error) {
			if n == 1 {
				<-release
				observerThatPanics(errObserverPanicked)
			}
			return itemsCatalog(), nil
		}}
		items := checkedItems(t, reader)
		var raised any
		var starter sync.WaitGroup
		starter.Go(func() {
			defer func() { raised = recover() }()
			_ = items.checked(t.Context())
		})
		synctest.Wait()
		waited := make([]error, 2)
		var waiters sync.WaitGroup
		for i := range waited {
			waiters.Go(func() { waited[i] = items.checked(t.Context()) })
		}
		synctest.Wait()
		close(release)
		// In the bubble a caller left waiting on a read that never ends is
		// a deadlock synctest reports, so both Waits returning is every
		// caller returning.
		starter.Wait()
		waiters.Wait()

		panicked, ok := raised.(*CatalogPanicError)
		require.True(t, ok, "the starter panics with the read's *CatalogPanicError, got %#v", raised)
		assert.Equal(t, errObserverPanicked, panicked.Value)
		assert.Contains(t, string(panicked.Stack), "observerThatPanics", "the stack is the read's, where it panicked")
		assert.Contains(t, panicked.Error(), "parse: postgres: reading the catalog: panicked: an observer that panics")
		for _, err := range waited {
			var got *CatalogPanicError
			require.ErrorAs(t, err, &got)
			assert.Same(t, panicked, got, "every waiter returns the read's one error")
			require.ErrorIs(t, err, ErrStagePanicked)
			require.ErrorIs(t, err, errObserverPanicked)
		}
		assert.Equal(t, 1, reader.reads, "the waiters start no read of their own")
		assert.Nil(t, items.check.verdict.Load(), "the panicked read answers no check")
		assert.Empty(t, items.provider.typing(), "the panicked read types no statement")

		require.NoError(t, items.checked(t.Context()))
		assert.Equal(t, 2, reader.reads, "nothing was cached: the next caller reads again")
		assert.Equal(t, itemsCatalog(), items.provider.typing())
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
