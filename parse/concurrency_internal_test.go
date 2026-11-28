//go:build unit || concurrency

package parse

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse/filter"
)

type cachedItem struct {
	ID   string `json:"id"   db:"id"`
	Name string `json:"name" db:"name" parse:"filter,sort"`
}

type cachedView struct{}

// Concurrent first requests for a resource's document, and for a view's,
// build each once: every request is answered the encoding its cache keeps,
// and the two agree on the revision.
func TestEncodedSchema_ConcurrentFirstRequestsBuildOnce(t *testing.T) {
	items, err := NewResource[cachedItem](compiling(filter.SQLiteDialect{}), "items")
	require.NoError(t, err)
	view, err := items.WithPaths()
	require.NoError(t, err)
	reg := NewSchemaRegistry()
	require.NoError(t, RegisterResourceViews(reg, items, func(ctx context.Context) (*Resource[cachedItem], error) {
		if ctx.Value(cachedView{}) == nil {
			return items, nil
		}
		return view, nil
	}))
	viewed := context.WithValue(t.Context(), cachedView{}, true)
	const requests = 16
	docs := make([]EncodedSchema, 2*requests)
	errs := make([]error, 2*requests)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 2 * requests {
		ctx := t.Context()
		if i%2 == 1 {
			ctx = viewed
		}
		wg.Go(func() {
			<-start
			docs[i], errs[i] = reg.EncodedSchemaForContext(ctx, "items")
		})
	}
	close(start)
	wg.Wait()
	require.NoError(t, errors.Join(errs...))

	// Each build encodes the document anew, so a request answered by a
	// build other than the one its cache kept holds other JSON.
	kept := map[bool]*builtDocument{false: items.resourceCore.doc.built.Load(), true: view.resourceCore.doc.built.Load()}
	require.NotNil(t, kept[false])
	require.NotNil(t, kept[true])
	require.NotSame(t, kept[false], kept[true], "a WithPaths view has a cache of its own")
	for i, doc := range docs {
		want := kept[i%2 == 1]
		assert.Same(t, &want.json[0], &doc.json[0], "request %d", i)
	}
	assert.Equal(t, kept[false].revision, kept[true].revision, "a view of no paths has its base's document")
}
