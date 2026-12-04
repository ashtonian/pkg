//go:build unit

package quarryopenapi

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/client"
)

// filterCorpus is quarry's filter conformance corpus: the schema
// documents of its resources, and filters with the verdict the parser
// gives each.
type filterCorpus struct {
	Schemas map[string]client.Schema `json:"schemas"`
	Cases   []filterCase             `json:"cases"`
}

// filterCase is one filter of the corpus and the parser's verdict on it.
type filterCase struct {
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	Valid     bool            `json:"valid"`
	ErrorCode string          `json:"errorCode"`
}

// beyondShape are the filters of the corpus the parser refuses for what
// no JSON Schema states: a number's magnitude past what its type holds,
// and a network's host bits. Each is of the shape its field takes.
var beyondShape = map[string]string{ //nolint:gochecknoglobals // read-only test table
	"err_quoted_past_int64":             "an integer's text past int64, as long as its largest",
	"err_decimal_beyond_digits":         "a decimal's text past 1000 digits once its exponent is applied",
	"err_decimal_exponent_beyond_int32": "a decimal's exponent past int32",
	"err_json_integer_beyond_int64":     "a document's integer past int64",
	"err_cidr_host_bits":                "a network whose address sets host bits",
}

// Every filter of the corpus the parser accepts validates against its
// resource's filter schema, and every filter it refuses for its shape
// fails to: the schema states the grammar the parser reads.
func TestFilterSchema_HoldsTheConformanceCorpus(t *testing.T) {
	data, err := os.ReadFile("../testdata/filter_conformance.json")
	require.NoError(t, err)
	var corpus filterCorpus
	require.NoError(t, json.Unmarshal(data, &corpus))
	require.NotEmpty(t, corpus.Cases)

	components := map[string]*Schema{}
	filters := newFilterSchemas(components, func(resource string) (string, error) {
		name := resource + "Filter"
		return name, nil
	}, nil)
	for _, name := range slices.Sorted(maps.Keys(corpus.Schemas)) {
		doc := corpus.Schemas[name]
		require.NoError(t, filters.add(&doc, name+"Filter"))
	}
	schema := compileComponent(t, components, "conf_entitiesFilter")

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
			_, exempt := beyondShape[c.Name]
			if exempt {
				return
			}
			refused++
			assert.Error(t, verdict, "the parser refuses %s with %s", c.Input, c.ErrorCode)
		})
	}
	assert.Positive(t, refused)
	for name := range beyondShape {
		at := slices.IndexFunc(corpus.Cases, func(c filterCase) bool {
			refusedCase := c.Name == name && !c.Valid
			return refusedCase
		})
		assert.GreaterOrEqual(t, at, 0, "%s is no refused case of the corpus", name)
	}
}

// compileComponent compiles the component schema name of components, the
// references between them resolved as a document's are.
func compileComponent(t *testing.T, components map[string]*Schema, name string) *jsonschema.Schema {
	t.Helper()
	doc := map[string]any{"components": map[string]any{"schemas": components}}
	data, err := json.Marshal(doc)
	require.NoError(t, err)
	parsed, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	require.NoError(t, err)
	const location = "https://quarry.invalid/components.json"
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	require.NoError(t, c.AddResource(location, parsed))
	schema, err := c.Compile(location + "#/components/schemas/" + name)
	require.NoError(t, err)
	return schema
}
