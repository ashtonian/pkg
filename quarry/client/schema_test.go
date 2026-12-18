//go:build unit

package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

// Every schema document quarry records reads into Schema and encodes back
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

	for _, path := range []string{patchConformancePath, createConformancePath, replaceConformancePath} {
		var corpus struct {
			Schema json.RawMessage `json:"schema"`
		}
		decodeCorpus(t, path, &corpus)
		roundTrip[Schema](t, path, corpus.Schema)
	}
}

// A section's members carry the rules a whole write of the section holds a
// typed document's members to, at any depth: each member's value, its
// requirement and its default as its type writes it, a list's element's
// and a map's value's, and a path a patch may not clear.
func TestSchema_ReadsMemberRules(t *testing.T) {
	body := json.RawMessage(`{"version":2,"resource":"orders","revision":"r",` +
		`"patch":{"paths":{"/ref":{"allowed_ops":["replace"],"required":true,"data_type":"string","nullable":true}},"max_operations":50,"max_relation_values":1000},` +
		`"create":{"fields":{"profile":{"data_type":"object","nullable":true,"members":{` +
		`"name":{"data_type":"string","required":true},` +
		`"mode":{"data_type":"string","enum_values":["auto","manual"],"default":"auto"},` +
		`"home":{"data_type":"object","members":{"city":{"data_type":"string","max_length":8}}},` +
		`"lines":{"data_type":"array","elem":"object","element":{"data_type":"object","members":{"qty":{"data_type":"int","number_kind":"int","default":1}}}},` +
		`"by_key":{"data_type":"object","values":{"data_type":"object","members":{"sku":{"data_type":"string","required":true}}}}` +
		`}}},"max_relation_values":1000}}`)
	doc := roundTrip[Schema](t, "a document with member rules", body)
	if !doc.Patch.Paths["/ref"].Required {
		t.Error("the patch section's path required on patch")
	}
	profile := doc.Create.Fields["profile"]
	if !profile.Members["name"].Required {
		t.Error("a member required on create")
	}
	def := string(profile.Members["mode"].Default)
	if def != `"auto"` {
		t.Errorf("the member's default is %s, want \"auto\"", def)
	}
	enum := profile.Members["mode"].EnumValues
	if len(enum) != 2 {
		t.Errorf("the member's enum is %v", enum)
	}
	maxLength := profile.Members["home"].Members["city"].MaxLength
	if maxLength == nil || *maxLength != 8 {
		t.Errorf("a nested member's bound is %v", maxLength)
	}
	lines := profile.Members["lines"].Element
	if lines == nil || string(lines.Members["qty"].Default) != "1" {
		t.Errorf("a list's element's member: %+v", lines)
	}
	values := profile.Members["by_key"].Values
	if values == nil || !values.Members["sku"].Required {
		t.Errorf("a map's value's member: %+v", values)
	}
}

// expandCase is one case of quarry's expansion table
// (testdata/expand_conformance.json), which the server's list parsing reads
// too: a resource's list bounds and expandable relations, each by its
// limit, beside a field "id" that is no relation; a list's expansions and
// page size; whether the endpoint has page bounds of its own, which the
// document does not state, and the rows of the page it reads; the rows each
// expanded relation's items carry, or the server's refusal.
type expandCase struct {
	Name       string          `json:"name"`
	List       ListSchema      `json:"list"`
	PageBounds json.RawMessage `json:"page_bounds"`
	Relations  map[string]int  `json:"relations"`
	Expand     []string        `json:"expand"`
	PageSize   int             `json:"page_size"`
	PageRows   int             `json:"page_rows"`
	PerItem    map[string]int  `json:"per_item"`
	Error      *struct {
		Code      Code   `json:"code"`
		Message   string `json:"message"`
		Field     string `json:"field"`
		Parameter string `json:"parameter"`
	} `json:"error"`
}

// schema is the document of tc's resource.
func (tc expandCase) schema() *Schema {
	fields := map[string]FilterFieldSchema{"id": {Name: "id", DataType: "string"}}
	for name, limit := range tc.Relations {
		fields[name] = FilterFieldSchema{Name: name, Expandable: true, ExpandLimit: limit}
	}
	list := tc.List
	schema := &Schema{Version: SchemaVersion, Resource: "owners", List: &list, Filter: &FilterSchema{Fields: fields}}
	return schema
}

// An item carries at most its relation's limit, or its share of the
// page's expanded rows where that is smaller, and a request the server
// refuses for its expansions is refused as the server refuses it, in its
// order: a name of no expandable relation, then a page too large to carry
// one row of each expansion per item, E2067 on page_size. The answer is the
// server's for the rows of the page it reads, and for the request's own page
// size where the endpoint keeps the resource's. The cases are the server's.
func TestSchema_ExpandPerItem(t *testing.T) {
	var corpus struct {
		Cases []expandCase `json:"cases"`
	}
	decodeCorpus(t, expandConformancePath, &corpus)
	if len(corpus.Cases) == 0 {
		t.Fatalf("%s holds no cases", expandConformancePath)
	}
	for _, tc := range corpus.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			tc.checkExpandPerItem(t, tc.PageRows)
			if tc.PageBounds == nil {
				tc.checkExpandPerItem(t, tc.PageSize)
			}
		})
	}

	bounded := corpus.Cases[0].schema()
	got, err := bounded.ExpandPerItem("a", ListParams[item]{Expand: []string{"a"}, PageSize: -1})
	must(t, err)
	check(t, 0, got, "a negative page is the server's to refuse")
	unbounded := &Schema{Filter: bounded.Filter}
	got, err = unbounded.ExpandPerItem("a", ListParams[item]{Expand: []string{"a", "nope"}, PageSize: 100000})
	must(t, err)
	check(t, 0, got, "a schema without list bounds bounds no page")
}

// checkExpandPerItem holds ExpandPerItem to the server's answer for each of
// tc's relations in a list of pageSize.
func (tc expandCase) checkExpandPerItem(t *testing.T, pageSize int) {
	t.Helper()
	schema := tc.schema()
	params := ListParams[item]{Expand: tc.Expand, PageSize: pageSize}
	for relation := range tc.Relations {
		got, err := schema.ExpandPerItem(relation, params)
		if tc.Error == nil {
			must(t, err, relation)
			check(t, tc.PerItem[relation], got, relation)
			continue
		}
		refused, ok := errors.AsType[*Error](err)
		if !ok {
			t.Fatalf("%s: got %v, want an *Error", relation, err)
		}
		check(t, tc.Error.Code, refused.Code, relation)
		check(t, tc.Error.Message, refused.Message, relation)
		check(t, 0, refused.Status, relation)
		if tc.Error.Field != "" {
			check(t, any(tc.Error.Field), refused.Details["field"], relation)
		}
		if tc.Error.Parameter != "" {
			check(t, any(tc.Error.Parameter), refused.Details["parameter"], relation)
		}
	}
}

// A document's list says whether a list may ask for deleted rows, and a
// document of a server that predates deleted_rows says neither.
func TestSchema_ReadsWhetherAListMayAskForDeletedRows(t *testing.T) {
	yes, no := true, false
	for _, tt := range []struct {
		name string
		list string
		want *bool
	}{
		{"deleted rows", `,"deleted_rows":true`, &yes},
		{"no deleted rows", `,"deleted_rows":false`, &no},
		{"a server that predates the member", ``, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			doc := `{"version":2,"resource":"owners","list":{"default_page_size":50,"max_page_size":200,"max_expand_rows":500` + tt.list + `}}`
			var decoded Schema
			must(t, json.Unmarshal([]byte(doc), &decoded), "decoding", doc)
			checkDeep(t, tt.want, decoded.List.DeletedRows, doc)
		})
	}
}

// A schema document whose list bounds no quarry server sends, a page size
// that is not positive, a default past the maximum or no expanded rows, is
// refused as it is decoded, and a Schema built with them refuses to bound
// a page rather than divide by zero.
func TestSchema_RefusesListBoundsNoServerSends(t *testing.T) {
	for _, tt := range []struct {
		name string
		list ListSchema
	}{
		{"no default page size", ListSchema{MaxPageSize: 200, MaxExpandRows: 500}},
		{"no largest page size", ListSchema{DefaultPageSize: 50, MaxExpandRows: 500}},
		{"a default past the maximum", ListSchema{DefaultPageSize: 50, MaxPageSize: 10, MaxExpandRows: 500}},
		{"no expanded rows", ListSchema{DefaultPageSize: 50, MaxPageSize: 200}},
		{"a negative page size", ListSchema{DefaultPageSize: -1, MaxPageSize: 200, MaxExpandRows: 500}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			doc := `{"version":2,"resource":"owners","list":` + encode(t, tt.list) + `}`
			want := fmt.Sprintf("client: the schema document of \"owners\" bounds its lists with default_page_size %d, max_page_size %d and max_expand_rows %d; "+
				"a quarry server's are positive, the default at most the maximum", tt.list.DefaultPageSize, tt.list.MaxPageSize, tt.list.MaxExpandRows)
			var decoded Schema
			err := json.Unmarshal([]byte(doc), &decoded)
			unexpected := err == nil || err.Error() != want
			if unexpected {
				t.Fatalf("decoding %s: got %v, want %s", doc, err, want)
			}
			list := tt.list
			built := &Schema{Resource: "owners", List: &list, Filter: &FilterSchema{Fields: map[string]FilterFieldSchema{"a": {Name: "a", Expandable: true, ExpandLimit: 20}}}}
			_, err = built.ExpandPerItem("a", ListParams[item]{Expand: []string{"a"}, PageSize: 10})
			unexpected = err == nil || err.Error() != want
			if unexpected {
				t.Fatalf("a Schema built with %+v: got %v, want %s", tt.list, err, want)
			}
		})
	}
}

func TestSchema_RefusesAnotherVersion(t *testing.T) {
	schema := func(doc []byte) error {
		var s Schema
		err := json.Unmarshal(doc, &s)
		return err
	}
	list := func(doc []byte) error {
		var l SchemaList
		err := json.Unmarshal(doc, &l)
		return err
	}
	tests := []struct {
		name   string
		decode func([]byte) error
		doc    string
		want   SchemaVersionError
	}{
		{"a later version", schema, `{"version":3,"resource":"devices"}`, SchemaVersionError{Resource: "devices", Version: 3}},
		{"no version", schema, `{"resource":"devices"}`, SchemaVersionError{Resource: "devices"}},
		{"in a list", list, `{"schemas":[{"version":2,"resource":"a"},{"version":3,"resource":"b"}]}`, SchemaVersionError{Resource: "b", Version: 3}},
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
