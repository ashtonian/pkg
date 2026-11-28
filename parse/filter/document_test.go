//go:build unit

package filter_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/filter/filtertest"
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
			wantKey, wantErr := filter.KeyValue(key, r.Attrs)
			gotKey, gotErr := filter.KeyValue(key, &doc)
			assert.Equal(t, wantErr, gotErr, "%s key %s", r.ID, name)
			assert.Equal(t, wantKey, gotKey, "%s key %s", r.ID, name)

			order := filter.NewKeyValueOrder(key)
			wantSort, wantErr := order.Read(r.Attrs)
			gotSort, gotErr := order.Read(&doc)
			assert.Equal(t, wantErr, gotErr, "%s sort key %s", r.ID, name)
			assert.Equal(t, wantSort.Value(), gotSort.Value(), "%s sort key %s", r.ID, name)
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
	for _, r := range filtertest.ArrayRecords() {
		doc, err := filter.DecodeDocument(r.Lines)
		require.NoError(t, err, r.ID)
		want, err := filter.DocumentElements(r.Lines)
		require.NoError(t, err, r.ID)
		got, err := filter.DocumentElements(doc)
		require.NoError(t, err, r.ID)
		assert.Equal(t, want, got, r.ID)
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

// A facet counts Documents' members as it counts their text's, in the
// buckets every backend counts.
func TestFacetCount_DocumentsAsText(t *testing.T) {
	schema, err := filtertest.PathSchema()
	require.NoError(t, err)
	for name, f := range schema.Fields {
		if f.Path == nil || !f.Facetable {
			continue
		}
		t.Run(name, func(t *testing.T) {
			counts, err := filter.NewFacetCounts(schema, []filter.FacetRequest{{Field: name}, {Field: name}})
			require.NoError(t, err)
			text, docs := counts[0], counts[1]
			for _, r := range filtertest.PathRecords() {
				raw := r.Attrs
				if f.Path.Column == "settings" {
					raw = nil
					if r.Settings != nil {
						raw, err = json.Marshal(r.Settings)
						require.NoError(t, err)
					}
				}
				var doc *filter.Document
				if raw != nil {
					d, err := filter.DecodeDocument(raw)
					require.NoError(t, err, r.ID)
					doc = &d
				}
				require.NoError(t, text.Add(raw), r.ID)
				require.NoError(t, docs.Add(doc), r.ID)
			}
			want := filtertest.PathFacets[name]
			assert.Equal(t, want, bucketCounts(text.Result()))
			assert.Equal(t, want, bucketCounts(docs.Result()))
		})
	}
}

func bucketCounts(r filter.FacetResult) map[string]int64 {
	out := make(map[string]int64, len(r.Buckets))
	for _, b := range r.Buckets {
		out[b.Key] = b.Count
	}
	return out
}

func TestDecodeDocument(t *testing.T) {
	doc, err := filter.DecodeDocument([]byte(`[{"n": 1.50}, "a", 1e2]`))
	require.NoError(t, err)
	elems, err := filter.DocumentElements(doc)
	require.NoError(t, err)
	assert.Equal(t, []any{map[string]any{"n": json.Number("1.50")}, "a", json.Number("1e2")}, elems,
		"a Document decodes on demand as its text does")

	for _, text := range []string{"", " ", "null"} {
		doc, err := filter.DecodeDocument([]byte(text))
		require.NoError(t, err, text)
		elems, err := filter.DocumentElements(doc)
		require.NoError(t, err)
		assert.Nil(t, elems, "%q is the JSON null document", text)
	}

	_, err = filter.DecodeDocument([]byte(`{"n":`))
	require.ErrorContains(t, err, "decode document")

	elems, err = filter.DocumentElements((*filter.Document)(nil))
	require.NoError(t, err)
	assert.Nil(t, elems, "a nil *Document is NULL")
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
			return &d
		}),
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				for _, row := range rs {
					if _, err := filter.Evaluate(parsed.Root, row); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
