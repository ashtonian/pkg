//go:build unit

package msgpack

import (
	"testing"

	"github.com/ashtonian/pkg/httpx"
)

type benchRow struct {
	ID      int      `json:"id" msgpack:"id"`
	Name    string   `json:"name" msgpack:"name"`
	Email   string   `json:"email" msgpack:"email"`
	Active  bool     `json:"active" msgpack:"active"`
	Score   float64  `json:"score" msgpack:"score"`
	Created string   `json:"created" msgpack:"created"`
	Tags    []string `json:"tags" msgpack:"tags"`
}

func newBenchRows(n int) []benchRow {
	rows := make([]benchRow, n)
	for i := range rows {
		rows[i] = benchRow{ID: i, Name: "Ada Lovelace", Email: "ada@example.com", Active: true, Score: float64(i) + 0.5, Created: "2026-01-02T15:04:05Z", Tags: []string{"alpha", "beta"}}
	}
	return rows
}

// BenchmarkCodec encodes and decodes one row and a page of 100.
func BenchmarkCodec(b *testing.B) {
	for _, codec := range []struct {
		name  string
		codec httpx.Codec
	}{{"json", Codec}, {"native", NativeCodec}} {
		for _, size := range []struct {
			name string
			rows []benchRow
		}{{"row", newBenchRows(1)}, {"page", newBenchRows(100)}} {
			data, err := codec.codec.Encode(size.rows)
			if err != nil {
				b.Fatal(err)
			}
			b.Run(codec.name+"/encode/"+size.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					_, encodeErr := codec.codec.Encode(size.rows)
					if encodeErr != nil {
						b.Fatal(encodeErr)
					}
				}
			})
			b.Run(codec.name+"/decode/"+size.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					var rows []benchRow
					decodeErr := codec.codec.Decode(data, &rows)
					if decodeErr != nil {
						b.Fatal(decodeErr)
					}
				}
			})
		}
	}
}
