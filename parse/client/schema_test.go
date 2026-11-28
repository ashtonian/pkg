//go:build unit

package client

import (
	"encoding/json"
	"errors"
	"testing"
)

// Every schema document parse records reads into Schema and encodes back
// to itself: the registry's full document, and the schemas its filter and
// patch corpora are judged against. The wire fixture's are its schema
// answers (TestWire_AnswersRoundTrip).
func TestSchema_DocumentsRoundTrip(t *testing.T) {
	roundTrip[Schema](t, schemaDocumentPath, readCorpus(t, schemaDocumentPath))

	var filters struct {
		Schemas map[string]json.RawMessage `json:"schemas"`
	}
	decodeCorpus(t, filterConformancePath, &filters)
	if len(filters.Schemas) == 0 {
		t.Fatalf("%s holds no schemas", filterConformancePath)
	}
	for name, doc := range filters.Schemas {
		roundTrip[Schema](t, filterConformancePath+" "+name, doc)
	}

	var patches struct {
		Schema json.RawMessage `json:"schema"`
	}
	decodeCorpus(t, patchConformancePath, &patches)
	roundTrip[Schema](t, patchConformancePath, patches.Schema)
}

// An item carries at most its relation's limit, or its share of the
// page's expanded rows where that is smaller, the page's size read as the
// server reads it; a page too large to carry one row of each expansion
// per item is the server's E2067 on page_size.
func TestSchema_ExpandPerItem(t *testing.T) {
	schema := &Schema{
		List: &ListSchema{DefaultPageSize: 50, MaxPageSize: 200, MaxExpandRows: 500},
		Filter: &FilterSchema{Fields: map[string]FilterFieldSchema{
			"children": {Name: "children", Expandable: true, ExpandLimit: 20},
			"parent":   {Name: "parent", Expandable: true, ExpandLimit: 1},
			"tags":     {Name: "tags", Expandable: true, ExpandLimit: 20},
		}},
	}
	tests := []struct {
		name     string
		relation string
		params   ListParams
		want     int
	}{
		{"the default page's share", "children", ListParams{Expand: []string{"children"}}, 10},
		{"the relation's limit", "children", ListParams{Expand: []string{"children"}, PageSize: 10}, 20},
		{"a share of two", "children", ListParams{Expand: []string{" children ", "tags", "tags"}, PageSize: 50}, 5},
		{"a limit below the share", "parent", ListParams{Expand: []string{"children", "parent"}, PageSize: 10}, 1},
		{"a page clamped to the maximum", "children", ListParams{Expand: []string{"children", "parent"}, PageSize: 1000}, 1},
		{"a relation not expanded", "tags", ListParams{Expand: []string{"children"}}, 0},
		{"a negative page, the server's to refuse", "children", ListParams{Expand: []string{"children"}, PageSize: -1}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := schema.ExpandPerItem(tt.relation, tt.params)
			if err != nil {
				t.Fatal(err)
			}
			check(t, tt.want, got)
		})
	}

	_, err := schema.ExpandPerItem("children", ListParams{Expand: []string{"children", "parent", "tags"}, PageSize: 1000})
	refused, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("got %v, want an *Error", err)
	}
	check(t, CodeInvalidListParam, refused.Code)
	check(t, "a page expanding 3 relations holds at most 166 rows, its share of the 500 related rows a page expands; got page_size 200", refused.Message)
	check(t, any("page_size"), refused.Details["parameter"])

	unbounded := &Schema{Filter: schema.Filter}
	got, err := unbounded.ExpandPerItem("children", ListParams{Expand: []string{"children"}, PageSize: 100000})
	if err != nil {
		t.Fatal(err)
	}
	check(t, 0, got, "a schema without list bounds bounds no page")
}

func TestSchema_RefusesAnotherVersion(t *testing.T) {
	schema := func(doc []byte) error {
		var s Schema
		return json.Unmarshal(doc, &s)
	}
	list := func(doc []byte) error {
		var l SchemaList
		return json.Unmarshal(doc, &l)
	}
	tests := []struct {
		name   string
		decode func([]byte) error
		doc    string
		want   SchemaVersionError
	}{
		{"a later version", schema, `{"version":2,"resource":"devices"}`, SchemaVersionError{Resource: "devices", Version: 2}},
		{"no version", schema, `{"resource":"devices"}`, SchemaVersionError{Resource: "devices"}},
		{"in a list", list, `{"schemas":[{"version":1,"resource":"a"},{"version":3,"resource":"b"}]}`, SchemaVersionError{Resource: "b", Version: 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.decode([]byte(tt.doc))
			version, ok := errors.AsType[*SchemaVersionError](err)
			if !ok {
				t.Fatalf("got %v, want a *SchemaVersionError", err)
			}
			check(t, tt.want, *version)
		})
	}
}
