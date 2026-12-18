//go:build unit

package quarryopenapi

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
)

// bodyCorpus is one of quarry's body conformance corpora: a resource's
// schema document, and bodies with the verdict the parser gives each.
type bodyCorpus struct {
	Schema client.Schema `json:"schema"`
	Cases  []struct {
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		Valid     bool            `json:"valid"`
		ErrorCode string          `json:"errorCode"`
	} `json:"cases"`
}

// Every body of the create, replace and merge patch corpora the parser
// accepts validates against the body's schema, and every body it refuses
// for its shape fails to; beyondShape names those it refuses for what no
// JSON Schema states, each of the shape its member takes.
func TestBodySchemas_HoldTheConformanceCorpora(t *testing.T) {
	tests := []struct {
		name        string
		corpus      string
		body        func(b *builder, r *resource) (*Schema, error)
		beyondShape map[string]string
	}{
		{name: "create", corpus: "create_conformance.json", body: (*builder).createBody},
		{name: "replace", corpus: "replace_conformance.json", body: (*builder).replaceSchema},
		{
			name: "merge patch", corpus: "patch_conformance.json", body: (*builder).mergePatchSchema,
			beyondShape: map[string]string{
				"err_quoted_past_int64":      "an integer's text past int64",
				"err_quoted_bound_past_2_53": "an integer's text past its declared maximum",
				"err_decimal_beyond_digits":  "a decimal's text past 1000 digits",
				"err_decimal_max_exact":      "a decimal's text past its declared maximum",
				"err_decimal_min":            "a decimal's text under its declared minimum",
				"err_too_many_operations":    "more members than a patch's operations, counted through a document",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := os.ReadFile("../testdata/" + tt.corpus)
			require.NoError(t, err)
			var corpus bodyCorpus
			require.NoError(t, json.Unmarshal(data, &corpus))
			require.NotEmpty(t, corpus.Cases)

			b := newBuilder(Info{Title: "corpus", Version: "1"}, quarry.NewSchemaRegistry())
			r := &resource{table: corpus.Schema.Resource, name: "Conformance", doc: corpus.Schema}
			body, err := tt.body(b, r)
			require.NoError(t, err)
			b.doc.Components.Schemas["body"] = body
			schema := compileComponent(t, b.doc.Components.Schemas, "body")

			var refused int
			for _, c := range corpus.Cases {
				t.Run(c.Name, func(t *testing.T) {
					input, err := jsonschema.UnmarshalJSON(bytes.NewReader(c.Input))
					require.NoError(t, err)
					verdict := schema.Validate(input)
					if c.Valid {
						assert.NoError(t, verdict, "the parser accepts %s", c.Input)
						return
					}
					_, exempt := tt.beyondShape[c.Name]
					if exempt {
						return
					}
					refused++
					assert.Error(t, verdict, "the parser refuses %s with %s", c.Input, c.ErrorCode)
				})
			}
			assert.Positive(t, refused)
			for name := range tt.beyondShape {
				found := false
				for _, c := range corpus.Cases {
					found = found || c.Name == name && !c.Valid
				}
				assert.True(t, found, "%s is no refused case of %s", name, tt.corpus)
			}
		})
	}
}

// ruledProfile's members hold rules on the writes a create and a replace
// body make: a requirement, a constraint, a default, and rules below it in
// a list's elements.
type ruledProfile struct {
	Name  string       `json:"name" required:"create,replace" maxlen:"8"`
	Mode  string       `json:"mode,omitempty" enum:"auto,manual" default:"auto" default_on:"create"`
	Lines []ruledLine  `json:"lines"`
	Note  string       `json:"note"`
	Inner *ruledInside `json:"inner"`
}

type ruledLine struct {
	SKU string `json:"sku" required:"create,replace"`
	Qty int    `json:"qty,omitempty" max:"9"`
}

type ruledInside struct {
	Level int `json:"level,omitempty" max:"3"`
}

type ruledRow struct {
	ID      string        `json:"id"      db:"id"`
	Profile *ruledProfile `json:"profile" db:"profile" quarry:"patch"`
}

// A create and a replace body state the rules the schema document gives a
// typed document's members on their write, by the member's Go type where
// the row type is known and by the document alone where it is not: each
// member a whole write requires among its object's required, its
// constraints and its default, at any depth, through a list's items.
func TestBodySchemas_StateTheMemberRulesOfTheirWrite(t *testing.T) {
	res := quarry.MustNew[ruledRow](providertest.Compile(filter.SQLiteDialect{}), "ruled_rows", quarry.ClientKeys())
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, res))
	doc := reg.SchemaFor("ruled_rows")
	require.NotNil(t, doc)
	for _, row := range []struct {
		name string
		t    reflect.Type
	}{{"by the Go type", reflect.TypeFor[ruledRow]()}, {"by the document alone", nil}} {
		t.Run(row.name, func(t *testing.T) {
			b := newBuilder(Info{Title: "rules", Version: "1"}, reg)
			r := &resource{table: doc.Resource, name: "Ruled", doc: *doc, row: row.t}
			create, err := b.createSchema(r)
			require.NoError(t, err)
			replace, err := b.replaceSchema(r)
			require.NoError(t, err)
			b.doc.Components.Schemas["create"] = create
			b.doc.Components.Schemas["replace"] = replace

			profile := b.doc.Components.Schemas["RuledCreate"].Properties["profile"]
			require.NotNil(t, profile)
			assert.Equal(t, []string{"name"}, profile.Required)
			assert.JSONEq(t, `"auto"`, string(profile.Properties["mode"].Default), "a default on create")
			assert.Equal(t, 8, *profile.Properties["name"].MaxLength)
			replaced := b.doc.Components.Schemas["RuledReplace"].Properties["profile"]
			assert.Nil(t, replaced.Properties["mode"].Default, "is no replace's")

			for _, tc := range []struct {
				body          string
				create, valid bool
			}{
				{`{"id":"a","profile":{"name":"p","lines":[{"sku":"s","qty":2}],"inner":{"level":1}}}`, true, true},
				{`{"id":"a","profile":null}`, true, true},
				{`{"id":"a","profile":{}}`, true, false},
				{`{"id":"a","profile":{"name":"abcdefghi"}}`, true, false},
				{`{"id":"a","profile":{"name":"p","mode":"busy"}}`, true, false},
				{`{"id":"a","profile":{"name":"p","lines":[{"qty":2}]}}`, true, false},
				{`{"id":"a","profile":{"name":"p","lines":[{"sku":"s","qty":10}]}}`, true, false},
				{`{"id":"a","profile":{"name":"p","inner":{"level":4}}}`, true, false},
				{`{"profile":{"name":"p"}}`, false, true},
				{`{"profile":{"mode":"auto"}}`, false, false},
			} {
				component := "create"
				if !tc.create {
					component = "replace"
				}
				schema := compileComponent(t, b.doc.Components.Schemas, component)
				input, err := jsonschema.UnmarshalJSON(strings.NewReader(tc.body))
				require.NoError(t, err)
				verdict := schema.Validate(input)
				if tc.valid {
					require.NoError(t, verdict, "%s %s", component, tc.body)
					continue
				}
				assert.Error(t, verdict, "%s %s", component, tc.body)
			}
		})
	}
}

// countedRow's lines are a list of structs that holds one or two.
type countedRow struct {
	ID    string      `json:"id"    db:"id"`
	Lines []ruledLine `json:"lines" db:"lines" quarry:"patch" minitems:"1" maxitems:"2"`
}

// A create body, a replace body and a merge patch hold a column that is a
// list of structs to its element counts, as the schema document states
// them, by the column's Go type where the row type is known and by the
// document alone where it is not.
func TestBodySchemas_CountAListOfStructs(t *testing.T) {
	res := quarry.MustNew[countedRow](providertest.Compile(filter.SQLiteDialect{}), "counted_rows", quarry.ClientKeys())
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, res))
	doc := reg.SchemaFor("counted_rows")
	require.NotNil(t, doc)
	const one, two, three = `[{"sku":"s"}]`, `[{"sku":"s"},{"sku":"t"}]`, `[{"sku":"s"},{"sku":"t"},{"sku":"u"}]`
	for _, row := range []struct {
		name string
		t    reflect.Type
	}{{"by the Go type", reflect.TypeFor[countedRow]()}, {"by the document alone", nil}} {
		t.Run(row.name, func(t *testing.T) {
			b := newBuilder(Info{Title: "counts", Version: "1"}, reg)
			r := &resource{table: doc.Resource, name: "Counted", doc: *doc, row: row.t}
			bodies := map[string]func(*resource) (*Schema, error){"create": b.createSchema, "replace": b.replaceSchema, "merge": b.mergePatchSchema}
			for name, body := range bodies {
				schema, err := body(r)
				require.NoError(t, err)
				b.doc.Components.Schemas[name] = schema
			}
			for _, tc := range []struct {
				component, body string
				valid           bool
			}{
				{"create", `{"id":"a","lines":` + one + `}`, true},
				{"create", `{"id":"a","lines":` + two + `}`, true},
				{"create", `{"id":"a","lines":[]}`, false},
				{"create", `{"id":"a","lines":` + three + `}`, false},
				{"replace", `{"lines":` + one + `}`, true},
				{"replace", `{"lines":[]}`, false},
				{"replace", `{"lines":` + three + `}`, false},
				{"merge", `{"lines":` + two + `}`, true},
				{"merge", `{"lines":[]}`, false},
				{"merge", `{"lines":` + three + `}`, false},
				{"merge", `{"lines":null}`, false},
			} {
				schema := compileComponent(t, b.doc.Components.Schemas, tc.component)
				input, err := jsonschema.UnmarshalJSON(strings.NewReader(tc.body))
				require.NoError(t, err)
				verdict := schema.Validate(input)
				if tc.valid {
					require.NoError(t, verdict, "%s %s", tc.component, tc.body)
					continue
				}
				assert.Error(t, verdict, "%s %s", tc.component, tc.body)
			}
		})
	}
}
