//go:build unit

package quarryopenapi

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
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
