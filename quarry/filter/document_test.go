//go:build unit

package filter_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/filter/filtertest"
)

// Every reader of a document reads a Document as it reads the document's
// JSON text.
func TestDocument_ReadsAsItsJSON(t *testing.T) {
	schema, err := filtertest.PathSchema()
	require.NoError(t, err)
	for _, r := range filtertest.PathRecords() {
		doc, err := filter.DecodeDocument(r.Attrs)
		require.NoError(t, err, r.ID)
		for name, f := range schema.Fields {
			if f.Path == nil || f.Path.Column != "attrs" {
				continue
			}
			want, wantPresent, wantErr := filter.PathValue(r.Attrs, f)
			got, gotPresent, gotErr := filter.PathValue(doc, f)
			assert.Equal(t, wantErr, gotErr, "%s %s", r.ID, name)
			assert.Equal(t, want, got, "%s %s", r.ID, name)
			assert.Equal(t, wantPresent, gotPresent, "%s %s", r.ID, name)

			key := filter.CursorKey{Name: name, DataType: f.DataType, NumberKind: f.NumberKind, Path: f.Path}
			order, err := filter.NewKeyValueOrder(key)
			require.NoError(t, err)
			wantSort, wantErr := order.Read(r.Attrs)
			gotSort, gotErr := order.Read(&doc)
			assert.Equal(t, wantErr, gotErr, "%s sort key %s", r.ID, name)
			assert.Equal(t, order.Value(wantSort), order.Value(gotSort), "%s sort key %s", r.ID, name)
			assert.Equal(t, wantSort.Null(), gotSort.Null(), "%s sort key %s", r.ID, name)
			if wantErr == nil {
				c, err := order.Compare(wantSort, gotSort)
				require.NoError(t, err)
				assert.Zero(t, c, "%s sort key %s", r.ID, name)
			}

			if f.Facetable {
				wantKeys, wantErr := filter.FacetKeys(r.Attrs, f)
				gotKeys, gotErr := filter.FacetKeys(&doc, f)
				assert.Equal(t, wantErr, gotErr, "%s facet %s", r.ID, name)
				assert.Equal(t, wantKeys, gotKeys, "%s facet %s", r.ID, name)
			}
		}
	}
}

// A path's member read from a Document is the member read from the
// document encoding/json decodes.
func TestDocument_PathsReadAsDecodedJSON(t *testing.T) {
	schema, err := filtertest.PathSchema()
	require.NoError(t, err)
	for _, r := range filtertest.PathRecords() {
		var tree any
		if r.Attrs != nil {
			dec := json.NewDecoder(bytes.NewReader(r.Attrs))
			dec.UseNumber()
			require.NoError(t, dec.Decode(&tree), r.ID)
		}
		doc, err := filter.DecodeDocument(r.Attrs)
		require.NoError(t, err, r.ID)
		for name, f := range schema.Fields {
			if f.Path == nil || f.Path.Column != "attrs" {
				continue
			}
			want, wantPresent, wantErr := filter.DecodedPathValue(tree, f)
			got, gotPresent, gotErr := filter.PathValue(&doc, f)
			assert.Equal(t, wantErr, gotErr, "%s %s", r.ID, name)
			assert.Equal(t, wantPresent, gotPresent, "%s %s", r.ID, name)
			assert.Equal(t, want, got, "%s %s", r.ID, name)
		}
	}
}

// DecodeDocument names its operation in the error refusing text that is
// no JSON.
func TestDecodeDocument_RefusesMalformedText(t *testing.T) {
	_, err := filter.DecodeDocument([]byte(`{"n":`))
	require.ErrorContains(t, err, "decode document")
}

// Evaluating a filter over documents held as JSON text decodes each one per
// path condition; a Document is decoded once.
func BenchmarkEvaluate_PathDocuments(b *testing.B) {
	schema, err := filtertest.PathSchema()
	require.NoError(b, err)
	parsed, err := filter.NewFilterParser(schema, nil).Parse(`{"attrs.color":{"$in":["red","blue"]},"attrs.size":{"$gte":2},"attrs.price":{"$lt":"100"}}`)
	require.NoError(b, err)
	records := filtertest.PathRecords()
	rows := func(doc func(json.RawMessage) any) []filter.Row {
		out := make([]filter.Row, len(records))
		for i, r := range records {
			attrs := doc(r.Attrs)
			out[i] = filter.ColumnRow(func(filter.ColumnRef) (any, bool) { return attrs, true })
		}
		return out
	}
	for name, rs := range map[string][]filter.Row{
		"json text": rows(func(raw json.RawMessage) any { return raw }),
		"document": rows(func(raw json.RawMessage) any {
			d, err := filter.DecodeDocument(raw)
			require.NoError(b, err)
			doc := &d
			return doc
		}),
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				for _, row := range rs {
					_, evaluateErr := filter.Evaluate(parsed.Root, row)
					if evaluateErr != nil {
						b.Fatal(evaluateErr)
					}
				}
			}
		})
	}
}
