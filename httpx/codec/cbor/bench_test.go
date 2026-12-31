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

// loosePage is the same page through the JSON route.
type loosePage struct {
	Rows []pageRow `json:"rows"`
	Next any       `json:"next"`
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
	for _, bm := range []struct {
		name  string
		codec interface {
			Encode(v any) ([]byte, error)
			Decode(data []byte, v any) error
		}
		value  any
		target func() any
	}{
		{"json", jsonCodec{}, page, func() any { return new([]pageRow) }},
		{"native", native, page, func() any { return new([]pageRow) }},
		{"text", text, page, func() any { return new([]pageRow) }},
		{"json-route", native, loosePage{Rows: page}, func() any { return new(loosePage) }},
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
