//go:build unit

package cache_test

import (
	"testing"

	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/cache/cachetest"
)

// Memory passes the suite a custom store is held to, so the suite asks for
// nothing the transport's own store does not give.
func TestMemoryConforms(t *testing.T) {
	newMemory := func(t *testing.T) *cache.Memory {
		t.Helper()
		memory, err := cache.NewMemory(cache.WithMaxBytes(1 << 16))
		if err != nil {
			t.Fatal(err)
		}
		return memory
	}
	t.Run("Store", func(t *testing.T) {
		cachetest.TestStore(t, func(t *testing.T) cache.Store {
			store := newMemory(t)
			return store
		}, cachetest.WithSynctest(), cachetest.WithOversizedBody(1<<17))
	})
	t.Run("QueryStore", func(t *testing.T) {
		cachetest.TestQueryStore(t, func(t *testing.T) cache.QueryStore {
			store := newMemory(t)
			return store
		}, cachetest.WithSynctest(), cachetest.WithOversizedBody(1<<17))
	})
}
