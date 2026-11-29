//go:build unit || concurrency

package parse

import (
	"context"
	"errors"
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

// A read its caller's context ends answers no other caller waiting on it:
// the other reads again, and its own context's end reaches only its own
// caller.
func TestCheck_AnAbandonedReadAnswersNoOneElse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader := &scriptedReader{read: func(ctx context.Context, n int) (core.Catalog, error) {
			if n == 1 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return itemsCatalog(), nil
		}}
		items := checkedItems(t, reader)
		abandoning, abandon := context.WithCancel(t.Context())
		var first, second error
		var wg sync.WaitGroup
		wg.Go(func() { first = items.checked(abandoning) })
		synctest.Wait()
		wg.Go(func() { second = items.checked(t.Context()) })
		synctest.Wait()
		abandon()
		wg.Wait()
		require.ErrorIs(t, first, context.Canceled)
		require.NoError(t, second)
		assert.Equal(t, 2, reader.reads)
	})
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
