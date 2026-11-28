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

	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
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
// rows' values.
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
	return s.operand(f)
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
	return mustListQuery(t, schema, sorts, s.dialect)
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
		return strconv.FormatFloat(v, 'g', -1, 64)
	case string:
		return strconv.Quote(v)
	}
	switch reflect.ValueOf(v).Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return fmt.Sprint(v)
	}
	panic(fmt.Sprintf("corpus: no boundary text for a %T", v))
}
