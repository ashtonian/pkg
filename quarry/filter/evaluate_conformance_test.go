//go:build unit

package filter_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/filter/filtertest"
)

// The reference evaluator answers every conformance case the SQL dialects
// answer: over rows held as Go values, and over paths whose documents are
// held as JSON text, Go structs or decoded JSON. A compiled filter
// (CompileFilter) gives its truth, or its failure, on every row.

func TestEvaluateConformance(t *testing.T) {
	filtertest.Run(t, evaluateOver(filtertest.Records(), func(r filtertest.Record) (string, filter.Row) {
		row := structRow(r)
		return r.ID, row
	}))
}

func TestEvaluateSetConformance(t *testing.T) {
	filtertest.RunSets(t, evaluateOver(filtertest.Records(), func(r filtertest.Record) (string, filter.Row) {
		row := structRow(r)
		return r.ID, row
	}))
	schema, err := filtertest.PathSchema()
	if err != nil {
		t.Fatalf("path schema: %v", err)
	}
	t.Run("paths", func(t *testing.T) {
		filtertest.RunPathSets(t, schema, evaluateOver(filtertest.PathRecords(), func(r filtertest.PathRecord) (string, filter.Row) {
			row := structRow(r)
			return r.ID, row
		}))
	})
	t.Run("paths of parsed documents", func(t *testing.T) {
		filtertest.RunPathSets(t, schema, evaluateOver(filtertest.PathRecords(), func(r filtertest.PathRecord) (string, filter.Row) {
			row := parsedRow(t, r)
			return r.ID, row
		}))
	})
}

func TestEvaluateQuotedConformance(t *testing.T) {
	filtertest.RunQuoted(t, evaluateOver(filtertest.QuotedRecords(), func(r filtertest.QuotedRecord) (string, filter.Row) {
		row := structRow(r)
		return r.ID, row
	}))
}

func TestEvaluateFoldConformance(t *testing.T) {
	filtertest.RunFold(t, true, evaluateOver(filtertest.FoldRecords(), func(r filtertest.FoldRecord) (string, filter.Row) {
		row := structRow(r)
		return r.ID, row
	}))
}

func TestEvaluateGeoConformance(t *testing.T) {
	t.Run("stored", func(t *testing.T) {
		filtertest.RunGeo(t, evaluateOver(filtertest.GeoRecords(), func(r filtertest.GeoRecord) (string, filter.Row) {
			row := structRow(r)
			return r.ID, row
		}))
	})
	t.Run("parsed", func(t *testing.T) {
		filtertest.RunGeo(t, evaluateOver(filtertest.GeoRecords(), func(r filtertest.GeoRecord) (string, filter.Row) {
			columnRow := byColumn(map[string]any{"id": r.ID, "loc": parsedDocument(t, r.Loc), "pos": parsedDocument(t, r.Pos)})
			return r.ID, columnRow
		}))
	})
}

func TestEvaluateDecimalConformance(t *testing.T) {
	schema, err := filtertest.DecimalSchema()
	if err != nil {
		t.Fatalf("decimal schema: %v", err)
	}
	t.Run("stored", func(t *testing.T) {
		filtertest.RunDecimals(t, schema, evaluateOver(filtertest.DecimalRecords(), func(r filtertest.DecimalRecord) (string, filter.Row) {
			row := structRow(r)
			return r.ID, row
		}))
	})
	t.Run("parsed", func(t *testing.T) {
		filtertest.RunDecimals(t, schema, evaluateOver(filtertest.DecimalRecords(), func(r filtertest.DecimalRecord) (string, filter.Row) {
			columnRow := byColumn(map[string]any{"id": r.ID, "amount": r.Amount, "doc": parsedDocument(t, r.Doc)})
			return r.ID, columnRow
		}))
	})
}

func TestEvaluateArrayConformance(t *testing.T) {
	schema, err := filtertest.ArraySchema()
	if err != nil {
		t.Fatalf("array schema: %v", err)
	}
	t.Run("stored", func(t *testing.T) {
		filtertest.RunArrays(t, schema, evaluateOver(filtertest.ArrayRecords(), func(r filtertest.ArrayRecord) (string, filter.Row) {
			row := structRow(r)
			return r.ID, row
		}))
	})
	t.Run("decoded", func(t *testing.T) {
		filtertest.RunArrays(t, schema, evaluateOver(filtertest.ArrayRecords(), func(r filtertest.ArrayRecord) (string, filter.Row) {
			columnRow := byColumn(map[string]any{"id": r.ID, "doc": decodedJSON(t, r.Doc),
				"labels": decodedJSON(t, r.Labels), "scores": decodedJSON(t, r.Scores), "weights": decodedJSON(t, r.Weights), "lines": decodedJSON(t, r.Lines)})
			return r.ID, columnRow
		}))
	})
	t.Run("parsed", func(t *testing.T) {
		filtertest.RunArrays(t, schema, evaluateOver(filtertest.ArrayRecords(), func(r filtertest.ArrayRecord) (string, filter.Row) {
			columnRow := byColumn(map[string]any{"id": r.ID, "doc": parsedDocument(t, r.Doc),
				"labels": r.Labels, "scores": r.Scores, "weights": r.Weights, "lines": parsedDocument(t, r.Lines)})
			return r.ID, columnRow
		}))
	})
	// An array column held as its JSON text, as SQLite holds one, and as
	// the Document a store that evaluates in Go reads the text into
	// (DecodeArray).
	t.Run("JSON text", func(t *testing.T) {
		filtertest.RunArrays(t, schema, evaluateOver(filtertest.ArrayRecords(), func(r filtertest.ArrayRecord) (string, filter.Row) {
			columnRow := byColumn(map[string]any{"id": r.ID, "doc": r.Doc,
				"labels": storedText(t, schema, "labels", r.Labels), "scores": storedText(t, schema, "scores", r.Scores),
				"weights": storedText(t, schema, "weights", r.Weights), "lines": r.Lines})
			return r.ID, columnRow
		}))
	})
	t.Run("decoded arrays", func(t *testing.T) {
		filtertest.RunArrays(t, schema, evaluateOver(filtertest.ArrayRecords(), func(r filtertest.ArrayRecord) (string, filter.Row) {
			columnRow := byColumn(map[string]any{"id": r.ID, "doc": parsedDocument(t, r.Doc),
				"labels": decodedArray(t, schema, "labels", r.Labels), "scores": decodedArray(t, schema, "scores", r.Scores),
				"weights": decodedArray(t, schema, "weights", r.Weights), "lines": parsedDocument(t, r.Lines)})
			return r.ID, columnRow
		}))
	})
}

// A backend with its own evaluator of `$some` / `$none`, following
// DocumentElements' contract, selects the rows Evaluate and the SQL
// dialects select: a scalar element, even a string holding an object's
// JSON text, has no members.
func TestDocumentElementsConformance(t *testing.T) {
	schema, err := filtertest.ArraySchema()
	require.NoError(t, err)
	records := filtertest.ArrayRecords()
	filtertest.RunArrays(t, schema, func(t *testing.T, f *filter.ParsedFilter) ([]string, error) {
		var ids []string
		for _, r := range records {
			row := structRow(r)
			truth, err := ownElements{stored: row}.eval(f.AST().Root, row)
			if err != nil {
				return nil, err
			}
			if truth == filter.True {
				ids = append(ids, r.ID)
			}
		}
		return ids, nil
	})
}

// ownElements evaluates `$some` / `$none` and the logic above them itself,
// as DocumentElements documents for a backend with its own evaluator, and
// hands every other condition to filter.Evaluate, as it does a malformed
// logical node, which Evaluate refuses. stored reads a column as the store
// holds it.
type ownElements struct{ stored filter.ColumnRow }

func (o ownElements) eval(n *filter.FilterNode, row filter.Row) (filter.Truth, error) {
	switch {
	case n.Op == filter.OpNot && len(n.Children) != 1,
		(n.Op == filter.OpAnd || n.Op == filter.OpOr) && len(n.Children) == 0:
		truth, err := filter.Evaluate(n, row)
		return truth, err
	}
	switch n.Op {
	case filter.OpSome, filter.OpNone:
		elems, err := o.elements(n.Field, row)
		if err != nil {
			return filter.False, err
		}
		found := false
		for _, e := range elems {
			t := filter.True
			if len(n.Children) > 0 {
				t, err = o.eval(n.Children[0], filter.ElementRow{Element: e})
				if err != nil {
					return filter.False, err
				}
			}
			if t == filter.True {
				found = true
				break
			}
		}
		truth := truthOf(found == (n.Op == filter.OpSome))
		return truth, nil
	case filter.OpNot:
		t, err := o.eval(n.Children[0], row)
		if err != nil || t == filter.Unknown {
			return t, err
		}
		truth := truthOf(t == filter.False)
		return truth, nil
	case filter.OpAnd, filter.OpOr:
		decides, out := truthOf(n.Op == filter.OpOr), truthOf(n.Op == filter.OpAnd)
		for _, c := range n.Children {
			t, err := o.eval(c, row)
			if err != nil {
				return filter.False, err
			}
			if t == decides {
				return t, nil
			}
			if t == filter.Unknown {
				out = filter.Unknown
			}
		}
		return out, nil
	}
	truth, err := filter.Evaluate(n, row)
	return truth, err
}

// elements are the elements a `$some` / `$none` on f tests: a JSON array
// document's decoded from its stored column by DocumentElements, a scalar
// array's as row reads them.
func (o ownElements) elements(f *filter.FieldSchema, row filter.Row) ([]any, error) {
	if f.Elements != nil {
		column := f.ColumnRef()
		doc, ok := o.stored(column)
		if !ok {
			err := fmt.Errorf("field %s: no column %s", f.ExternalName, column)
			return nil, err
		}
		elements, err := filter.DocumentElements(doc)
		return elements, err
	}
	v, present, err := row.Value(f)
	if err != nil || !present {
		return nil, err
	}
	elems, ok := v.([]any)
	if !ok {
		err = fmt.Errorf("field %s: elements are %T", f.ExternalName, v)
		return nil, err
	}
	return elems, nil
}

func truthOf(b bool) filter.Truth {
	if b {
		return filter.True
	}
	return filter.False
}

func TestEvaluateMembershipConformance(t *testing.T) {
	eval := evaluateOver(filtertest.Records(), func(r filtertest.Record) (string, filter.Row) {
		row := structRow(r)
		return r.ID, row
	})
	filtertest.RunMembership(t, func(t *testing.T, f *filter.ParsedFilter) ([]string, error) {
		resolved, err := filter.ResolveMemberships(context.Background(), f, filtertest.Lookups())
		if err != nil {
			return nil, err
		}
		backend, err := eval(t, resolved)
		return backend, err
	})
}

func TestEvaluatePolicyConformance(t *testing.T) {
	schema, err := filtertest.Schema()
	if err != nil {
		t.Fatalf("schema: %v", err)
	}
	eval := evaluateOver(filtertest.Records(), func(r filtertest.Record) (string, filter.Row) {
		row := structRow(r)
		return r.ID, row
	})
	filtertest.RunPolicy(t, false, func(t *testing.T, q filtertest.PolicyQuery) ([]string, error) {
		ast, err := filter.ApplyPolicyConstraints(schema, q.Filter, q.Policy)
		if err != nil {
			return nil, err
		}
		if ast == nil {
			ast = &filter.FilterAST{}
		}
		resolved, err := filter.ResolveMemberships(context.Background(), filter.NewParsedFilter(ast), filtertest.Lookups())
		if err != nil {
			return nil, err
		}
		backend, err := eval(t, resolved)
		return backend, err
	})
}

func TestEvaluatePathConformance(t *testing.T) {
	schema, err := filtertest.PathSchema()
	if err != nil {
		t.Fatalf("path schema: %v", err)
	}
	t.Run("stored documents", func(t *testing.T) {
		filtertest.RunPaths(t, schema, evaluateOver(filtertest.PathRecords(), func(r filtertest.PathRecord) (string, filter.Row) {
			row := structRow(r)
			return r.ID, row
		}))
	})
	t.Run("decoded documents", func(t *testing.T) {
		filtertest.RunPaths(t, schema, evaluateOver(filtertest.PathRecords(), func(r filtertest.PathRecord) (string, filter.Row) {
			row := decodedRow(t, r)
			return r.ID, row
		}))
	})
	t.Run("parsed documents", func(t *testing.T) {
		filtertest.RunPaths(t, schema, evaluateOver(filtertest.PathRecords(), func(r filtertest.PathRecord) (string, filter.Row) {
			row := parsedRow(t, r)
			return r.ID, row
		}))
	})
}

// evaluateOver is a filtertest.Backend selecting the rows whose compiled
// filter holds True. A row stored by column is read as its columns hold
// their values and, again, as a Row of the domain values ColumnRow.Value
// reads, which must agree.
func evaluateOver[R any](records []R, row func(R) (string, filter.Row)) filtertest.Backend {
	over := func(t *testing.T, f *filter.ParsedFilter) ([]string, error) {
		compiled, err := filter.CompileFilter(f.AST().Root)
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, r := range records {
			id, rw := row(r)
			truth, err := compiled.Evaluate(rw)
			cols, stored := rw.(filter.ColumnRow)
			if stored {
				domainTruth, domainErr := compiled.Evaluate(filter.RowFunc(cols.Value))
				require.Equal(t, err != nil, domainErr != nil, "row %s: the stored row's error %v, the domain row's %v", id, err, domainErr)
				require.Equal(t, truth, domainTruth, "row %s: the domain row's truth", id)
			}
			if err != nil {
				return nil, err
			}
			if truth == filter.True {
				ids = append(ids, id)
			}
		}
		return ids, nil
	}
	return over
}

// structRow reads a fixture record's columns from its fields, by db tag.
func structRow(record any) filter.ColumnRow {
	rv := reflect.ValueOf(record)
	columns := make(map[string]any, rv.NumField())
	for i := range rv.NumField() {
		c := rv.Type().Field(i).Tag.Get("db")
		if c != "" {
			columns[c] = rv.Field(i).Interface()
		}
	}
	row := byColumn(columns)
	return row
}

// byColumn reads columns by name, whatever table qualifies them.
func byColumn(columns map[string]any) filter.ColumnRow {
	columnRow := func(column filter.ColumnRef) (any, bool) {
		v, ok := columns[column.Column]
		return v, ok
	}
	return columnRow
}

// decodedRow is structRow with every document column decoded to generic
// JSON, as a store holding decoded documents keeps them.
func decodedRow(t *testing.T, r filtertest.PathRecord) filter.ColumnRow {
	row := byColumn(map[string]any{"id": r.ID, "attrs": decodedJSON(t, r.Attrs), "settings": decodedJSON(t, r.Settings)})
	return row
}

// parsedRow is structRow with every document column a filter.Document, as
// a store that decodes each document once keeps them.
func parsedRow(t *testing.T, r filtertest.PathRecord) filter.ColumnRow {
	row := byColumn(map[string]any{"id": r.ID, "attrs": parsedDocument(t, r.Attrs), "settings": parsedDocument(t, r.Settings)})
	return row
}

// parsedDocument is v's JSON as a filter.Document, nil (SQL NULL) for null.
func parsedDocument(t *testing.T, v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode %T: %v", v, err)
	}
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	doc, err := filter.DecodeDocument(b)
	if err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return doc
}

// decodedJSON is v as generic JSON (numbers as json.Number), nil for null.
// storedText is v, a value of schema's field, in the form a row stores it
// (core.StorageValue): an array as its JSON text.
func storedText(t *testing.T, schema *filter.ResourceSchema, field string, v any) any {
	t.Helper()
	f := schema.Fields[field]
	stored, err := core.StorageValue(core.TypeInfo{Type: f.DataType, Elem: f.Elem, NumberKind: f.NumberKind}, v)
	if err != nil {
		t.Fatalf("store %s %v: %v", field, v, err)
	}
	return stored
}

// decodedArray is v, a value of schema's array field, as a store that
// evaluates in Go holds it: its stored text read once
// (filter.DecodeArray). NULL is nil.
func decodedArray(t *testing.T, schema *filter.ResourceSchema, field string, v any) any {
	t.Helper()
	text, isText := storedText(t, schema, field, v).(string)
	if !isText {
		return nil
	}
	doc, err := filter.DecodeArray(schema.Fields[field], text)
	if err != nil {
		t.Fatalf("decode %s %s: %v", field, text, err)
	}
	array := &doc
	return array
}

func decodedJSON(t *testing.T, v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode %T: %v", v, err)
	}
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var doc any
	err = dec.Decode(&doc)
	if err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return doc
}
