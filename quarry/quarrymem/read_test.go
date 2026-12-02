//go:build unit

package quarrymem_test

import (
	"context"
	"fmt"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/quarrymem"
)

// countingContext counts the checks of its cancellation a read makes. A
// scan of a table checks once every 1024 rows it reads, so the checks a
// read makes grow with the rows it reads.
type countingContext struct {
	context.Context
	checks atomic.Int64
}

func (c *countingContext) Err() error {
	c.checks.Add(1)
	err := c.Context.Err()
	return err
}

// A get reads the rows of its keys by their keys, not the table: the rows
// it reads, and so the checks it makes, do not grow with the rows the table
// holds, and it finds what a scan would, a missing key missing.
func TestGet_ReadsItsRowsByKey(t *testing.T) {
	checks := func(t *testing.T, n int) int64 {
		t.Helper()
		db := open(t, 100_000)
		crates, err := quarry.New[crate](db.Provider(), "crates")
		require.NoError(t, err)
		rows := make([]quarrymem.Row, n)
		for i := range rows {
			rows[i] = quarrymem.Row{"id": fmt.Sprintf("c%05d", i)}
		}
		require.NoError(t, db.Put(t.Context(), "crates", rows...))

		ctx := &countingContext{Context: t.Context()}
		row, err := crates.Get(ctx, nil, quarry.Key{"c00005"}, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, "c00005", row.Item.ID)
		many, err := crates.GetMany(ctx, nil, []quarry.Key{{"c00007"}, {"missing"}, {"c00001"}}, quarry.Scope{})
		require.NoError(t, err)
		require.Len(t, many.Found, 2)
		assert.Equal(t, "c00007", many.Found[0].ID)
		assert.Equal(t, "c00001", many.Found[1].ID)
		assert.Equal(t, []quarry.Key{{"missing"}}, many.Missing)
		checked := ctx.checks.Load()
		return checked
	}
	few := checks(t, 10)
	many := checks(t, 10_000)
	assert.Equal(t, few, many, "the checks of a get over 10 rows and over 10,000")
}

// A count reads no more rows than it must: one of no filter or search is
// the table's size, read without a row, and one bounded by UpTo stops at
// its bound, so the checks either makes do not grow with the rows the
// table holds. A filter's unbounded count reads every row.
func TestCount_ReadsNoMoreRowsThanItCounts(t *testing.T) {
	checks := func(t *testing.T, n int) int64 {
		t.Helper()
		db := open(t, 100_000)
		crates, err := quarry.New[crate](db.Provider(), "crates")
		require.NoError(t, err)
		rows := make([]quarrymem.Row, n)
		for i := range rows {
			rows[i] = quarrymem.Row{"id": fmt.Sprintf("c%05d", i)}
		}
		require.NoError(t, db.Put(t.Context(), "crates", rows...))
		filtered, err := crates.ParseList(url.Values{filter.ParamFilter: {`{"id":{"$ne":"none"}}`}})
		require.NoError(t, err)
		whole, err := crates.Count(t.Context(), filtered, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, quarry.RowCount{N: int64(n)}, whole)

		ctx := &countingContext{Context: t.Context()}
		all, err := crates.Count(ctx, nil, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, quarry.RowCount{N: int64(n)}, all)
		bounded, err := crates.Count(ctx, filtered, quarry.Scope{}, quarry.UpTo(5))
		require.NoError(t, err)
		assert.Equal(t, quarry.RowCount{N: 5}, bounded)
		checked := ctx.checks.Load()
		return checked
	}
	few := checks(t, 10)
	many := checks(t, 10_000)
	assert.Equal(t, few, many, "the checks of the counts over 10 rows and over 10,000")
}
