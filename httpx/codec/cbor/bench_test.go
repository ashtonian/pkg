//go:build unit

package cbor

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

type pageRow struct {
	ID      uuid.UUID `json:"id"`
	Owner   uuid.UUID `json:"owner_id"`
	Created time.Time `json:"created_at"`
	Updated time.Time `json:"updated_at"`
	Name    string    `json:"name"`
	Status  string    `json:"status"`
	Note    *string   `json:"note,omitempty"`
	Count   int       `json:"count"`
	Score   float64   `json:"score"`
	Active  bool      `json:"active"`
	Tags    []string  `json:"tags"`
}

func newPage() []pageRow {
	random := rand.New(rand.NewPCG(1, 2))
	newID := func() uuid.UUID {
		var id uuid.UUID
		for i := range id {
			id[i] = byte(random.UintN(256))
		}
		return id
	}
	start := time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC)
	note := "a short note"
	page := make([]pageRow, 100)
	for i := range page {
		created := start.Add(time.Duration(random.Int64N(86_400_000_000)) * time.Microsecond)
		page[i] = pageRow{ID: newID(), Owner: newID(), Created: created, Updated: created.Add(1500 * time.Microsecond), Name: fmt.Sprintf("item %d", i), Status: "active", Count: random.IntN(5000), Score: float64(random.IntN(10000)) / 100, Active: i%2 == 0, Tags: []string{"alpha", "beta"}}
		if i%2 == 0 {
			page[i].Note = &note
		}
	}
	return page
}

// loosePage is the same page beside an interface.
type loosePage struct {
	Rows []pageRow `json:"rows"`
	Next any       `json:"next"`
}

// pricedRow adds a type with JSON and text methods, and mixedRow a type with
// a text method only beside it, which no setting of the library suits.
type pricedRow struct {
	pageRow
	Price decimal `json:"price"`
}

type mixedRow struct {
	pricedRow
	State status `json:"state"`
}

func newMixedPage() ([]pricedRow, []mixedRow) {
	page := newPage()
	priced := make([]pricedRow, len(page))
	mixed := make([]mixedRow, len(page))
	for i := range page {
		priced[i] = pricedRow{pageRow: page[i], Price: decimal{fmt.Sprintf("%d.%02d", i, i)}}
		mixed[i] = mixedRow{pricedRow: priced[i], State: 1}
	}
	return priced, mixed
}

func newDocument() map[string]any {
	rows := []any{}
	for _, row := range newPage() {
		rows = append(rows, map[string]any{"id": row.ID, "created_at": row.Created, "name": row.Name, "count": row.Count, "score": row.Score, "active": row.Active, "tags": []any{"alpha", "beta"}})
	}
	return map[string]any{"rows": rows}
}

type pageCodec interface {
	Encode(v any) ([]byte, error)
	Decode(data []byte, v any) error
}

type jsonCodec struct{}

func (jsonCodec) Encode(v any) ([]byte, error)    { return json.Marshal(v) }
func (jsonCodec) Decode(data []byte, v any) error { return json.Unmarshal(data, v) }

// BenchmarkPage encodes and decodes a page of 100 rows, and reports its size.
func BenchmarkPage(b *testing.B) {
	native, err := New()
	assert.NoError(b, err)
	text, err := New(WithTextForms())
	assert.NoError(b, err)
	page := newPage()
	priced, mixed := newMixedPage()
	newRows := func() any { return new([]pageRow) }
	newLoose := func() any { return new(loosePage) }
	newPriced := func() any { return new([]pricedRow) }
	newMixed := func() any { return new([]mixedRow) }
	newMap := func() any { return new(map[string]any) }
	newHeld := func() any { return &loosePage{Next: new([]pageRow)} }
	for _, bm := range []struct {
		name   string
		codec  pageCodec
		value  any
		target func() any
	}{
		{"rows/json", jsonCodec{}, page, newRows},
		{"rows/cbor", native, page, newRows},
		{"rows/cbor-text", text, page, newRows},
		{"any/json", jsonCodec{}, loosePage{Rows: page, Next: "cursor"}, newLoose},
		{"any/cbor", native, loosePage{Rows: page, Next: "cursor"}, newLoose},
		{"decimal/json", jsonCodec{}, priced, newPriced},
		{"decimal/cbor", native, priced, newPriced},
		{"mixed/json", jsonCodec{}, mixed, newMixed},
		{"mixed/cbor", native, mixed, newMixed},
		{"map/json", jsonCodec{}, newDocument(), newMap},
		{"map/cbor", native, newDocument(), newMap},
		{"held/json", jsonCodec{}, loosePage{Next: &page}, newHeld},
		{"held/cbor", native, loosePage{Next: &page}, newHeld},
	} {
		data, err := bm.codec.Encode(bm.value)
		assert.NoError(b, err)
		var compressed bytes.Buffer
		zip := gzip.NewWriter(&compressed)
		_, err = zip.Write(data)
		assert.NoError(b, err)
		err = zip.Close()
		assert.NoError(b, err)
		b.Run("encode/"+bm.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, err := bm.codec.Encode(bm.value)
				if err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(data)), "body-bytes")
			b.ReportMetric(float64(compressed.Len()), "gzip-bytes")
		})
		b.Run("decode/"+bm.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				err := bm.codec.Decode(data, bm.target())
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
