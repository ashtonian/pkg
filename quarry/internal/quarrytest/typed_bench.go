//go:build unit || integration

package quarrytest

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
)

// TypedRow is a row of typed_rows: one column of each scalar type a
// parameter binds as its own type, so an update of every column measures
// what binding the batch's values costs.
type TypedRow struct {
	ID   int64           `json:"id"   db:"id"   quarry:"filter,sort"`
	I8   int64           `json:"i8"   db:"i8"   quarry:"patch"`
	F8   float64         `json:"f8"   db:"f8"   quarry:"patch"`
	Num  decimal.Decimal `json:"num"  db:"num"  quarry:"patch"`
	At   time.Time       `json:"at"   db:"at"   quarry:"patch"`
	Day  core.Date       `json:"day"  db:"day"  quarry:"patch"`
	U    uuid.UUID       `json:"u"    db:"u"    quarry:"patch"`
	Flag bool            `json:"flag" db:"flag" quarry:"patch"`
}

// TypedBenchRows is the number of typed_rows rows BenchTypedUpdates
// updates in each batch, ids 1 to TypedBenchRows.
const TypedBenchRows = 100

// TypedBenchValues are the column values of typed_rows row id, in
// TypedRow's column order after id, as a driver binds them.
func TypedBenchValues(id int64) []any {
	values := []any{
		id, int64(9007199254740993) + id, float64(id) / 3, decimal.New(id*1000+1, -3),
		time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC).Add(time.Duration(id) * time.Second),
		time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC).AddDate(0, 0, int(id)),
		uuid.NewSHA1(uuid.NameSpaceOID, fmt.Appendf(nil, "%d", id)), id%2 == 0,
	}
	return values
}

// BenchTypedUpdates benchmarks, on rows over typed_rows holding
// TypedBenchRows rows, an UpdateBatch that writes every typed column of
// each row, alternating between two sets of values so each batch changes
// what it writes: composing the batch, binding its values and the
// statements' round trips.
func BenchTypedUpdates(b *testing.B, rows *quarry.Resource[TypedRow]) {
	b.Helper()
	var batches [2][]quarry.RowUpdate
	for set := range batches {
		batches[set] = make([]quarry.RowUpdate, TypedBenchRows)
		for i := range TypedBenchRows {
			id := int64(i + 1)
			body := fmt.Appendf(nil,
				`{"i8":%d,"f8":%v,"num":"%d.%03d","at":"2026-0%d-02T03:04:05.123456Z","day":"2026-0%d-%02d","u":"%s","flag":%t}`,
				int64(9007199254740993)+id*int64(set+2), float64(id)/float64(set+7), id, set+2, set+2, set+2, i%28+1,
				uuid.NewSHA1(uuid.NameSpaceURL, fmt.Appendf(nil, "%d/%d", set, id)), set == 0)
			p, err := rows.ParseMergePatch(body)
			if err != nil {
				b.Fatal(err)
			}
			batches[set][i] = quarry.RowUpdate{Key: quarry.Key{id}, Patch: p}
		}
	}
	ctx := b.Context()
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		res, err := rows.UpdateBatch(ctx, batches[i%2], quarry.Scope{}, quarry.UpdateBatchLimits{})
		if err != nil {
			b.Fatal(err)
		}
		if len(res.Changed) != TypedBenchRows {
			b.Fatalf("the batch changed %d rows, not %d", len(res.Changed), TypedBenchRows)
		}
		i++
	}
}
