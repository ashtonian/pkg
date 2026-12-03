//go:build integration

package quarrymem_test

import (
	"context"
	"maps"
	"reflect"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/corpus"
	"github.com/ashtonian/pkg/quarry/quarrymem"
)

// corpusMaxRows bounds each corpus table far above any fixture's rows.
const corpusMaxRows = 100000

func TestCorpus(t *testing.T) {
	corpus.Run(t, corpusEngine())
}

// corpusEngine is this provider as the corpus and its workload run it.
func corpusEngine() corpus.Engine {
	engine := corpus.Engine{Kind: corpus.Memory, OpenStore: openCorpusStore}
	return engine
}

// openCorpusStore opens a fresh database, closed when the case ends, and
// the backend of the provider on it, reporting its stages to v's observer.
func openCorpusStore(t testing.TB, v corpus.Variant) (backend.Provider, corpus.Store) {
	t.Helper()
	opts := []quarrymem.Option{quarrymem.Observer(v.Observer)}
	if v.RequireTenancy {
		opts = append(opts, quarrymem.RequireTenancy())
	}
	db, err := quarrymem.Open(t.Context(), quarrymem.Config{MaxRows: corpusMaxRows}, opts...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	store := &corpusStore{db: db, rowKeyed: map[string]int64{}}
	p := db.Backend()
	return p, store
}

// corpusRow is the key column of a fixture table that declares no key, as
// a SQL table without a primary key holds duplicate rows and NULLs: each
// row written to it is numbered.
const corpusRow = "corpus_row"

// corpusStore is a database as the corpus writes its fixtures to it.
// rowKeyed holds each keyless fixture table's last row number.
type corpusStore struct {
	db       *quarrymem.Database
	mu       sync.Mutex
	rowKeyed map[string]int64
}

func (s *corpusStore) Declare(table string, columns []corpus.StoreColumn, key []string) error {
	declared := make([]backend.Column, 0, len(columns)+1)
	for _, c := range columns {
		declared = append(declared, backend.Column{Name: c.Name, Type: c.Type})
	}
	keyless := len(key) == 0
	if keyless {
		declared = append(declared, backend.Column{Name: corpusRow, Type: core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int64}})
		key = []string{corpusRow}
	}
	created, err := s.db.DeclareTable(table, declared, key)
	if err != nil || !created || !keyless {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rowKeyed[table] = 0
	return nil
}

func (s *corpusStore) Put(ctx context.Context, table string, rows ...map[string]any) error {
	err := s.db.Put(ctx, table, s.numbered(table, rows)...)
	return err
}

// numbered are rows as table holds them: numbered when it is keyless.
func (s *corpusStore) numbered(table string, rows []map[string]any) []quarrymem.Row {
	s.mu.Lock()
	defer s.mu.Unlock()
	last, keyless := s.rowKeyed[table]
	out := make([]quarrymem.Row, len(rows))
	for i, r := range rows {
		out[i] = r
		if keyless {
			last++
			out[i] = maps.Clone(r)
			out[i][corpusRow] = last
		}
	}
	if keyless {
		s.rowKeyed[table] = last
	}
	return out
}

func (s *corpusStore) Select(ctx context.Context, schema *filter.ResourceSchema, f *filter.ParsedFilter, scope filter.RelationScope, column string) ([]string, error) {
	db, err := s.db.Select(ctx, schema, f, scope, column)
	return db, err
}

func (s *corpusStore) Facets(ctx context.Context, schema *filter.ResourceSchema, f *filter.ParsedFilter, reqs []filter.FacetRequest, scope filter.RelationScope) ([]filter.FacetResult, error) {
	facets, err := s.db.FacetsOf(ctx, schema, f, reqs, scope)
	return facets, err
}

func (s *corpusStore) Walk(ctx context.Context, schema *filter.ResourceSchema, f *filter.ParsedFilter, keys []filter.CursorKey, token *filter.PageToken) ([]string, error) {
	walk, err := s.db.Walk(ctx, schema, f, keys, token)
	return walk, err
}

func (s *corpusStore) Rows(_ context.Context, table string) ([]map[string]any, error) {
	rows, err := s.db.RowsOf(table)
	return rows, err
}

func (s *corpusStore) Include(ctx context.Context, field *filter.FieldSchema, owners []core.Key, opts ...filter.IncludeQueryOption) (filter.IncludeRows, error) {
	include, err := s.db.IncludeOf(ctx, field, owners, opts...)
	return include, err
}

func (s *corpusStore) Begin(ctx context.Context) (corpus.StoreTx, error) {
	txn, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	tx := corpusTx{store: s, txn: txn}
	return tx, nil
}

// corpusTx is a transaction of the application's own as the corpus runs
// resources in it and writes beside them.
type corpusTx struct {
	store *corpusStore
	txn   *quarrymem.Txn
}

func (c corpusTx) Tx() *quarry.Tx {
	tx := quarrymem.Tx(c.txn)
	return tx
}

func (c corpusTx) Put(ctx context.Context, table string, rows ...map[string]any) error {
	err := c.txn.Put(ctx, table, c.store.numbered(table, rows)...)
	return err
}

func (c corpusTx) Rows(_ context.Context, table string) ([]map[string]any, error) {
	rows, err := c.txn.RowsOf(table)
	return rows, err
}
