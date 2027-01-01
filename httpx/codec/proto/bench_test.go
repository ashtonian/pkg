//go:build unit

package proto

import (
	"testing"

	"google.golang.org/protobuf/types/known/structpb"
)

func newBenchList(tb testing.TB, n int) *structpb.ListValue {
	tb.Helper()
	rows := make([]any, n)
	for i := range rows {
		rows[i] = map[string]any{"id": i, "name": "Ada Lovelace", "email": "ada@example.com", "active": true}
	}
	list, err := structpb.NewList(rows)
	if err != nil {
		tb.Fatal(err)
	}
	return list
}

// BenchmarkCodec encodes and decodes one row and a page of 100.
func BenchmarkCodec(b *testing.B) {
	for _, size := range []struct {
		name string
		list *structpb.ListValue
	}{{"row", newBenchList(b, 1)}, {"page", newBenchList(b, 100)}} {
		data, err := Codec.Encode(size.list)
		if err != nil {
			b.Fatal(err)
		}
		b.Run("encode/"+size.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, encodeErr := Codec.Encode(size.list)
				if encodeErr != nil {
					b.Fatal(encodeErr)
				}
			}
		})
		b.Run("decode/"+size.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var list *structpb.ListValue
				decodeErr := Codec.Decode(data, &list)
				if decodeErr != nil {
					b.Fatal(decodeErr)
				}
			}
		})
	}
}
