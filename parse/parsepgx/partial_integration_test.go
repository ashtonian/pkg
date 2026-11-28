//go:build integration

package parsepgx_test

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse/filter"
)

// statements is a pgx tracer that keeps the text of each statement its
// pool sends, alone or queued in a batch.
type statements struct {
	mu  sync.Mutex
	sql []string
}

func (s *statements) add(sql string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sql = append(s.sql, sql)
}

// taken returns the statements kept so far and forgets them.
func (s *statements) taken() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.sql
	s.sql = nil
	return out
}

func (s *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.add(data.SQL)
	return ctx
}

func (s *statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *statements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, q := range data.Batch.QueuedQueries {
		s.add(q.SQL)
	}
	return ctx
}

func (s *statements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *statements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// A list under a field mask (ListPartial) selects the columns of the
// fields the mask names and the ones the page needs, its key and its
// sort's, and nothing else; its items carry the masked fields alone, and
// the rest of the page is the List page's. Without a mask it selects every
// column the resource reads, as List does.
func TestListPartial_SelectsTheMasksColumns(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	traced := &statements{}
	products := newProducts(provider(t, ctx, c.open(t, ctx, pgx.QueryExecModeCacheStatement, func(cfg *pgxpool.Config) {
		cfg.ConnConfig.Tracer = traced
	})))
	for _, tc := range []struct {
		name, fields, columns string
	}{
		{"a field the sort does not read", "name", `"products"."id", "products"."name", "products"."price"`},
		{"a relation field, which has no column", "labels,category", `"products"."id", "products"."category", "products"."price"`},
		{"the sort's column", "price", `"products"."id", "products"."price"`},
		{"no mask", "", `"products"."id", "products"."tenant_id", "products"."name", "products"."category", "products"."price", "products"."sizes", "products"."deleted_at"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := url.Values{filter.ParamSort: {"-price"}, filter.ParamInclude: {"labels"}, filter.ParamIncludeTotal: {"true"}}
			if tc.fields != "" {
				q.Set(filter.ParamFields, tc.fields)
			}
			req := listRequest(t, products, q.Encode())
			plain, err := products.List(ctx, req, c.scopeA)
			require.NoError(t, err)
			traced.taken()
			page, err := products.ListPartial(ctx, req, c.scopeA)
			require.NoError(t, err)

			sent := traced.taken()
			require.NotEmpty(t, sent)
			assert.True(t, strings.HasPrefix(sent[0], "SELECT "+tc.columns+` FROM "products" WHERE `), sent[0])
			assert.Equal(t, plain.PageInfo, page.PageInfo)
			assert.Equal(t, plain.Relations, page.Relations)
			require.Len(t, page.Items, len(plain.Items))
			for i, item := range page.Items {
				assert.Equal(t, plain.Items[i].ID, item.Item.ID)
				assert.Equal(t, tc.fields == "", item.Has("sizes"))
				if tc.fields != "" {
					assert.Nil(t, item.Item.Sizes, "sizes is not read")
				}
			}
		})
	}
}

// A masked page scans the columns it selected, whatever their order and
// type, in every exec mode, and walks as the whole one does: name orders
// it and is read but not carried, and sizes, an array the mask leaves
// out, is not read.
func TestListPartial_WalksInEveryExecMode(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	for name, mode := range jsonExecModes() {
		t.Run(name, func(t *testing.T) {
			products := newProducts(provider(t, ctx, c.open(t, ctx, mode)))
			query := "sort=name&fields=category"
			var walked []string
			for {
				page, err := products.ListPartial(ctx, listRequest(t, products, query), c.scopeA)
				require.NoError(t, err)
				for _, item := range page.Items {
					assert.NotEmpty(t, item.Item.Name, "name orders the page, so it is read")
					assert.False(t, item.Has("name"), "and not carried")
					assert.Nil(t, item.Item.Sizes, "sizes is not read")
					walked = append(walked, c.names(item.Item.ID)...)
				}
				if !page.PageInfo.HasNextPage {
					break
				}
				query = "sort=name&fields=category&cursor=" + url.QueryEscape(string(page.PageInfo.EndCursor))
			}
			assert.Equal(t, []string{"a", "b", "c", "e", "f"}, walked)
		})
	}
}
