//go:build integration

package corpus

import (
	"database/sql"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// segmentedRow is a row of a table sorted by a nullable number holding NaN
// and the infinities, then a nullable string. Score is the number as the
// driver scans it.
type segmentedRow struct {
	ID    int64   `db:"id"`
	Score any     `db:"score"`
	Label *string `db:"label"`
}

// segmentedSeed is a row to store: its score, nil for NULL, a float64 the
// column holds as its type does (segmentedDB.stored), and its label, nil
// for NULL.
type segmentedSeed struct {
	id    int64
	score any
	label any
}

// The seeds tie on every score and label, NULL and NaN included, and hold
// each pairing of a score's class (a number, NaN, NULL) with a label's (a
// string, NULL).
func segmentedSeeds() []segmentedSeed {
	nan, inf := math.NaN(), math.Inf(1)
	seeds := []segmentedSeed{
		{1, 1.5, "b"}, {2, nan, "a"}, {3, nil, "b"}, {4, -inf, nil}, {5, 1.5, "a"},
		{6, inf, "b"}, {7, nan, nil}, {8, nil, "a"}, {9, 0.0, "b"}, {10, 1.5, nil},
		{11, nan, "a"}, {12, nil, nil}, {13, -inf, "a"}, {14, inf, nil},
	}
	return seeds
}

// A list sorted by keys no CockroachDB index orders as the walk does, a
// float's or decimal's NaN after +Infinity and NULL greatest, reads its
// page there as the segments an index does order, a page of each
// (filter's sort segments), and on PostgreSQL by one index order. Both
// walk the same pages, in both directions, at every page size, so past a
// cursor in each segment, and every page's cursors hold its boundary
// rows' values; a table keyed by two columns does too under a filter
// (tenantedWalks).
func segmentedWalks(t *testing.T, engine Engine) {
	b := sqlBackendOf(engine)
	for _, field := range []core.FieldType{core.FieldTypeFloat, core.FieldTypeDecimal} {
		t.Run(string(field), func(t *testing.T) {
			s := segmentedOn(t, b, field)
			w := queryWalk(s.list(t), s.query, func(r segmentedRow) int64 { return r.ID })
			for _, tc := range []struct {
				sort string
				want []int64
			}{
				{"score,label", []int64{13, 4, 9, 5, 1, 10, 6, 14, 2, 11, 7, 8, 3, 12}},
				{"-score,label", []int64{8, 3, 12, 11, 2, 7, 6, 14, 5, 1, 10, 9, 13, 4}},
				{"score,-label", []int64{4, 13, 9, 10, 1, 5, 14, 6, 7, 2, 11, 12, 3, 8}},
				{"label,-score", []int64{8, 2, 11, 5, 13, 3, 6, 1, 9, 12, 7, 14, 10, 4}},
				{"-label,-score", []int64{12, 7, 14, 10, 4, 3, 6, 1, 9, 8, 11, 2, 5, 13}},
				{"label", []int64{2, 5, 8, 11, 13, 1, 3, 6, 9, 4, 7, 10, 12, 14}},
			} {
				t.Run(tc.sort, func(t *testing.T) {
					w.check(t, tc.sort, tc.want)
					for limit := 1; limit < len(tc.want); limit++ {
						w.boundaries(t, tc.sort, limit, len(tc.want), s.holdsBoundary)
					}
				})
			}
		})
	}
	t.Run("composite key under a filter", func(t *testing.T) {
		tenantedWalks(t, b)
	})
}

// tenantedRow is a row of a table keyed by (tenant_id, id), sorted by a
// nullable float. Score is the number as the driver scans it.
type tenantedRow struct {
	TenantID int64 `db:"tenant_id"`
	ID       int64 `db:"id"`
	Score    any   `db:"score"`
}

// tenantedSeed is a row to store: its key, its score, nil for NULL, and
// whether the filter keeps it.
type tenantedSeed struct {
	tenant, id int64
	score      any
	kept       bool
}

// The seeds repeat each id in two tenants, tie on every score, NaN and
// NULL included, and hold the rows the filter drops between the ones it
// keeps in every class, so a segment that read past the filter would
// fill its page with rows the list drops and skip the rows it keeps.
func tenantedSeeds() []tenantedSeed {
	nan, inf := math.NaN(), math.Inf(1)
	seeds := []tenantedSeed{
		{1, 1, 1.5, true}, {1, 2, nan, true}, {1, 3, nil, false}, {1, 4, -inf, true}, {1, 5, 1.5, false},
		{1, 6, nil, true}, {1, 7, nan, false}, {1, 8, 0.0, true}, {1, 9, inf, false},
		{2, 1, 1.5, false}, {2, 2, nan, true}, {2, 3, nil, true}, {2, 4, -inf, false}, {2, 5, 1.5, true},
		{2, 6, nil, false}, {2, 7, nan, true}, {2, 8, 0.0, false}, {2, 9, inf, true},
	}
	return seeds
}

// tenantedID names a tenanted row: its tenant, then its id.
func tenantedID(tenant, id int64) int64 {
	n := tenant*10 + id
	return n
}

// A list of a table keyed by two columns reads its CockroachDB segments'
// rows by both, a row value IN its segments' keys, and keeps a filter
// inside every segment past a cursor (filter's sort segments): each walk
// of the rows the filter keeps, at every page size and in both directions,
// is the one PostgreSQL's index order gives.
func tenantedWalks(t *testing.T, b sqlBackend) {
	s := scoresOn(t, b, core.FieldTypeFloat)
	status := b.columnType(core.TypeInfo{Type: core.FieldTypeString})
	_, err := s.db.ExecContext(t.Context(), "CREATE TABLE tenanted (tenant_id INTEGER NOT NULL, id INTEGER NOT NULL, score "+s.column+", status "+status+" NOT NULL, PRIMARY KEY (tenant_id, id))")
	require.NoError(t, err)
	insert := "INSERT INTO tenanted (tenant_id, id, score, status) VALUES (" +
		s.dialect.Placeholder(1) + ", " + s.dialect.Placeholder(2) + ", " + s.dialect.Placeholder(3) + ", " + s.dialect.Placeholder(4) + ")"
	seeds := map[int64]tenantedSeed{}
	for _, seed := range tenantedSeeds() {
		state := "dropped"
		if seed.kept {
			state = "kept"
		}
		_, err = s.db.ExecContext(t.Context(), insert, seed.tenant, seed.id, seed.score, state)
		require.NoError(t, err, "storing %d/%d", seed.tenant, seed.id)
		seeds[tenantedID(seed.tenant, seed.id)] = seed
	}

	key := func(name string) *filter.FieldSchema {
		field := &filter.FieldSchema{ExternalName: name, Table: "tenanted", Column: name, DataType: core.FieldTypeInt, NumberKind: reflect.Int64}
		return field
	}
	score := s.scoreField()
	score.Table = "tenanted"
	schema := &filter.ResourceSchema{
		Name: "tenanted", PrimaryKey: []string{"tenant_id", "id"},
		SystemFields: map[string]*filter.FieldSchema{"tenant_id": key("tenant_id"), "id": key("id")},
		Fields: map[string]*filter.FieldSchema{
			"score":  score,
			"status": {ExternalName: "status", Table: "tenanted", Column: "status", DataType: core.FieldTypeString, AllowedOperators: []filter.FilterOperator{filter.OpEq}},
		},
	}
	sorts := &filter.SortSchema{Fields: map[string]*filter.SortFieldSchema{
		"score": {Table: "tenanted", Column: "score", DataType: core.FieldTypeFloat, NumberKind: reflect.Float64, Nullable: true},
	}}
	query := func(t *testing.T, res *filter.ListResult) []tenantedRow {
		t.Helper()
		rows, err := s.db.QueryContext(t.Context(), "SELECT tenanted.tenant_id, tenanted.id, tenanted.score FROM tenanted "+res.Fragment, res.Args...)
		require.NoError(t, err, res.Fragment)
		defer func() { require.NoError(t, rows.Close()) }()
		var items []tenantedRow
		for rows.Next() {
			var r tenantedRow
			require.NoError(t, rows.Scan(&r.TenantID, &r.ID, &r.Score))
			items = append(items, r)
		}
		require.NoError(t, rows.Err())
		return items
	}
	holds := func(t *testing.T, row tenantedRow, token *filter.PageToken) {
		t.Helper()
		seed := seeds[tenantedID(row.TenantID, row.ID)]
		values := map[string]any{"tenant_id": seed.tenant, "id": seed.id, "score": seed.score}
		for _, f := range token.Fields {
			want, ok := values[f.Name]
			require.True(t, ok, "the cursor names %q", f.Name)
			assert.Equal(t, boundaryText(want), boundaryText(f.Value), "row %d/%d's %s", row.TenantID, row.ID, f.Name)
		}
	}
	w := queryWalk(mustListQuery(t, schema, sorts, s.dialect), query, func(r tenantedRow) int64 {
		id := tenantedID(r.TenantID, r.ID)
		return id
	},
		filter.ListFilter(`{"status":"kept"}`))
	for _, tc := range []struct {
		sort string
		want []int64
	}{
		// -Infinity, 0, the 1.5s, +Infinity, the NaNs and the NULLs, each
		// tie by (tenant_id, id) in the sort's direction.
		{"score", []int64{14, 18, 11, 25, 29, 12, 22, 27, 16, 23}},
		{"-score", []int64{23, 16, 27, 22, 12, 29, 25, 11, 18, 14}},
	} {
		t.Run(tc.sort, func(t *testing.T) {
			w.check(t, tc.sort, tc.want)
			for limit := 1; limit < len(tc.want); limit++ {
				w.boundaries(t, tc.sort, limit, len(tc.want), holds)
			}
		})
	}
}

// segmentedDB is a database whose segmented table's score column is a
// float or a decimal one.
type segmentedDB struct {
	scoreDB
	label string
	seeds map[int64]segmentedSeed
}

// segmentedOn stores the seeds in a fresh database of b, its score column
// of field's type.
func segmentedOn(t *testing.T, b sqlBackend, field core.FieldType) segmentedDB {
	t.Helper()
	s := segmentedDB{scoreDB: scoresOn(t, b, field), label: b.columnType(core.TypeInfo{Type: core.FieldTypeString}), seeds: map[int64]segmentedSeed{}}
	_, err := s.db.ExecContext(t.Context(), "CREATE TABLE segmented (id INTEGER PRIMARY KEY, score "+s.column+", label "+s.label+")")
	require.NoError(t, err)
	insert := "INSERT INTO segmented (id, score, label) VALUES (" + s.dialect.Placeholder(1) + ", " + s.dialect.Placeholder(2) + ", " + s.dialect.Placeholder(3) + ")"
	for _, seed := range segmentedSeeds() {
		_, err = s.db.ExecContext(t.Context(), insert, seed.id, s.stored(seed.score), seed.label)
		require.NoError(t, err, "storing %d", seed.id)
		s.seeds[seed.id] = seed
	}
	return s
}

// stored is a seed's score as the column holds it, and as a cursor carries
// it: a float64, or a decimal's text, NaN's and the infinities' as
// PostgreSQL's numeric writes them.
func (s segmentedDB) stored(score any) any {
	f, ok := score.(float64)
	if !ok || s.field != core.FieldTypeDecimal {
		return score
	}
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	stored := s.operand(f)
	return stored
}

// list lists the segmented table, sortable by its nullable score and
// label.
func (s segmentedDB) list(t *testing.T) *filter.ListQuery {
	t.Helper()
	label := &filter.FieldSchema{ExternalName: "label", Table: "segmented", Column: "label", DataType: core.FieldTypeString}
	score := s.scoreField()
	score.Table = "segmented"
	schema := &filter.ResourceSchema{
		Name: "segmented", PrimaryKey: []string{"id"},
		SystemFields: map[string]*filter.FieldSchema{
			"id": {ExternalName: "id", Table: "segmented", Column: "id", DataType: core.FieldTypeInt, NumberKind: reflect.Int64},
		},
		Fields: map[string]*filter.FieldSchema{"score": score, "label": label},
	}
	sorts := &filter.SortSchema{Fields: map[string]*filter.SortFieldSchema{
		"score": {Table: "segmented", Column: "score", DataType: s.field, NumberKind: s.kind(), Nullable: true},
		"label": {Table: "segmented", Column: "label", DataType: core.FieldTypeString, Nullable: true},
	}}
	listQuery := mustListQuery(t, schema, sorts, s.dialect)
	return listQuery
}

func (s segmentedDB) query(t *testing.T, res *filter.ListResult) []segmentedRow {
	t.Helper()
	rows, err := s.db.QueryContext(t.Context(), "SELECT segmented.id, segmented.score, segmented.label FROM segmented "+res.Fragment, res.Args...)
	require.NoError(t, err, res.Fragment)
	defer func() { require.NoError(t, rows.Close()) }()
	var items []segmentedRow
	for rows.Next() {
		var r segmentedRow
		var label sql.NullString
		require.NoError(t, rows.Scan(&r.ID, &r.Score, &label))
		if label.Valid {
			r.Label = &label.String
		}
		items = append(items, r)
	}
	require.NoError(t, rows.Err())
	return items
}

// holdsBoundary holds token, a page's cursor at row, to the row's seed:
// each key's value as the column holds it, NaN and the infinities
// included, nil for NULL.
func (s segmentedDB) holdsBoundary(t *testing.T, row segmentedRow, token *filter.PageToken) {
	t.Helper()
	seed := s.seeds[row.ID]
	values := map[string]any{"id": seed.id, "score": s.stored(seed.score), "label": seed.label}
	for _, f := range token.Fields {
		want, ok := values[f.Name]
		require.True(t, ok, "the cursor names %q", f.Name)
		assert.Equal(t, boundaryText(want), boundaryText(f.Value), "row %d's %s", row.ID, f.Name)
	}
}

// boundaryText is a cursor value as text, NaN equal to NaN: "NULL", a
// float's shortest text, a string quoted, an integer of any width in
// decimal.
func boundaryText(v any) string {
	switch v := v.(type) {
	case nil:
		return "NULL"
	case float64:
		text := strconv.FormatFloat(v, 'g', -1, 64)
		return text
	case string:
		text := strconv.Quote(v)
		return text
	}
	kind := reflect.ValueOf(v).Kind()
	switch kind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		text := fmt.Sprint(v)
		return text
	}
	panic(fmt.Sprintf("corpus: no boundary text for a %T", v))
}
