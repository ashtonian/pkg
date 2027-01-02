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
	"github.com/stretchr/testify/require"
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

// serialRow adds an integer that JSON has in quotes.
type serialRow struct {
	pageRow
	Serial int64 `json:"serial,string"`
}

func newSerialPage() []serialRow {
	var rows []serialRow
	for i, row := range newPage() {
		rows = append(rows, serialRow{pageRow: row, Serial: 1<<60 + int64(i)})
	}
	return rows
}

// rawRow adds a short JSON document, which the codec converts on its own.
type rawRow struct {
	pageRow
	Extra json.RawMessage `json:"extra"`
}

func newRawPage() []rawRow {
	var rows []rawRow
	for _, row := range newPage() {
		rows = append(rows, rawRow{pageRow: row, Extra: json.RawMessage(`{"n":1,"note":"kept"}`)})
	}
	return rows
}

// numberedRow adds a number whose digits are kept.
type numberedRow struct {
	pageRow
	Amount json.Number `json:"amount"`
}

func newNumberedPage() []numberedRow {
	var rows []numberedRow
	for i, row := range newPage() {
		rows = append(rows, numberedRow{pageRow: row, Amount: json.Number(fmt.Sprintf("%d.25", i))})
	}
	return rows
}

func newDocument() map[string]any {
	rows := []any{}
	for _, row := range newPage() {
		rows = append(rows, map[string]any{"id": row.ID, "created_at": row.Created, "name": row.Name, "count": row.Count, "score": row.Score, "active": row.Active, "tags": []any{"alpha", "beta"}})
	}
	document := map[string]any{"rows": rows}
	return document
}

// newIndex is the page as a map of its rows by ID.
func newIndex() map[string]pageRow {
	index := map[string]pageRow{}
	for _, row := range newPage() {
		index[row.ID.String()] = row
	}
	return index
}

type pageCodec interface {
	Encode(v any) ([]byte, error)
	Decode(data []byte, v any) error
}

type jsonCodec struct{}

func (jsonCodec) Encode(v any) ([]byte, error) {
	data, err := json.Marshal(v)
	return data, err
}

func (jsonCodec) Decode(data []byte, v any) error {
	err := json.Unmarshal(data, v)
	return err
}

// BenchmarkPage encodes and decodes a page of 100 rows, and reports its size.
func BenchmarkPage(b *testing.B) {
	native, err := New()
	require.NoError(b, err)
	text, err := New(WithTextForms())
	require.NoError(b, err)
	peers, err := New(WithGoPeers())
	require.NoError(b, err)
	page := newPage()
	priced, mixed := newMixedPage()
	serial := newSerialPage()
	newHeld := func() any {
		target := &loosePage{Next: new([]pageRow)}
		return target
	}
	for _, bm := range []struct {
		name   string
		codec  pageCodec
		value  any
		target func() any
	}{
		{"rows/json", jsonCodec{}, page, newTarget[[]pageRow]},
		{"rows/cbor", native, page, newTarget[[]pageRow]},
		{"rows/cbor-text", text, page, newTarget[[]pageRow]},
		{"any/json", jsonCodec{}, loosePage{Rows: page, Next: "cursor"}, newTarget[loosePage]},
		{"any/cbor", native, loosePage{Rows: page, Next: "cursor"}, newTarget[loosePage]},
		{"decimal/json", jsonCodec{}, priced, newTarget[[]pricedRow]},
		{"decimal/cbor", native, priced, newTarget[[]pricedRow]},
		{"mixed/json", jsonCodec{}, mixed, newTarget[[]mixedRow]},
		{"mixed/cbor", native, mixed, newTarget[[]mixedRow]},
		{"serial/json", jsonCodec{}, serial, newTarget[[]serialRow]},
		{"serial/cbor", native, serial, newTarget[[]serialRow]},
		{"raw/json", jsonCodec{}, newRawPage(), newTarget[[]rawRow]},
		{"raw/cbor", native, newRawPage(), newTarget[[]rawRow]},
		{"raw/cbor-go-peers", peers, newRawPage(), newTarget[[]rawRow]},
		{"number/json", jsonCodec{}, newNumberedPage(), newTarget[[]numberedRow]},
		{"number/cbor", native, newNumberedPage(), newTarget[[]numberedRow]},
		{"map/json", jsonCodec{}, newDocument(), newTarget[map[string]any]},
		{"map/cbor", native, newDocument(), newTarget[map[string]any]},
		{"map/cbor-go-peers", peers, newDocument(), newTarget[map[string]any]},
		{"index/json", jsonCodec{}, newIndex(), newTarget[map[string]pageRow]},
		{"index/cbor", native, newIndex(), newTarget[map[string]pageRow]},
		{"held/json", jsonCodec{}, loosePage{Next: &page}, newHeld},
		{"held/cbor", native, loosePage{Next: &page}, newHeld},
	} {
		data, err := bm.codec.Encode(bm.value)
		require.NoError(b, err)
		var compressed bytes.Buffer
		zip := gzip.NewWriter(&compressed)
		_, err = zip.Write(data)
		require.NoError(b, err)
		err = zip.Close()
		require.NoError(b, err)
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
