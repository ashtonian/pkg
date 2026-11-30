//go:build unit

package quarry_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// envelopeBaseline is the file that records the wire envelopes: by envelope,
// each member's path and the JSON types it takes. The release-notes
// workflow's api job holds it to quarry's latest release (docs/stability.md,
// Tier 1).
const envelopeBaseline = "testdata/wire_envelopes.json"

// recordedExchange is one request of testdata/sdk_wire.json and the answer a
// handler gave it.
type recordedExchange struct {
	Request struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	} `json:"request"`
	Response struct {
		Status int             `json:"status"`
		Body   json.RawMessage `json:"body"`
	} `json:"response"`
}

// envelopeLayout says where an envelope holds data rather than members.
// Below a keyed path an object's member names are the application's, such
// as field names, relation names or row keys, and are recorded as one member
// "*". At an opaque path the value is a row the application defines, and
// only its JSON type is recorded.
type envelopeLayout struct {
	keyed  []string
	opaque []string
}

// envelopeLayouts are the layouts of the envelopes the recorded exchanges
// answer with, by envelope.
func envelopeLayouts() map[string]envelopeLayout {
	layouts := map[string]envelopeLayout{
		"error": {},
		"facets": {
			keyed: []string{"$.facets"},
		},
		"page": {
			keyed:  []string{"$.facets", "$._relations", "$._relations.*", "$._truncated", "$._expanded", "$._expanded.*"},
			opaque: []string{"$.items[]", "$._expanded.*.*"},
		},
		"schema": {
			keyed: []string{"$.filter.fields", "$.sort.fields", "$.patch.paths"},
		},
		// Each document of the list is recorded as a schema document as well.
		"schema_list": {
			opaque: []string{"$.schemas[]"},
		},
		"update": {
			opaque: []string{"$.updated[]"},
		},
	}
	return layouts
}

// envelopeOf names the envelope the recording server's routes answered e
// with; a 304 carries none.
func envelopeOf(e recordedExchange) string {
	switch {
	case e.Response.Status == http.StatusNotModified:
		return ""
	case e.Response.Status >= http.StatusBadRequest:
		return "error"
	case e.Request.Path == "/schemas":
		return "schema_list"
	case strings.HasSuffix(e.Request.Path, "/schema"):
		return "schema"
	case e.Request.Method == http.MethodOptions:
		return "facets"
	case e.Request.Method == http.MethodPatch:
		return "update"
	}
	return "page"
}

// envelopeShape is one envelope's members: each path's JSON types.
type envelopeShape map[string]map[string]bool

func (s envelopeShape) record(layout envelopeLayout, path string, value any) {
	types := s[path]
	if types == nil {
		types = make(map[string]bool)
		s[path] = types
	}
	types[jsonType(value)] = true
	if slices.Contains(layout.opaque, path) {
		return
	}
	switch v := value.(type) {
	case map[string]any:
		keyed := slices.Contains(layout.keyed, path)
		for name, member := range v {
			child := path + "." + name
			if keyed {
				child = path + ".*"
			}
			s.record(layout, child, member)
		}
	case []any:
		for _, element := range v {
			s.record(layout, path+"[]", element)
		}
	}
}

func jsonType(value any) string {
	switch value.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	}
	return "null"
}

// recordedEnvelopes reads the envelopes of every exchange
// testdata/sdk_wire.json records, by envelope, each path's JSON types
// sorted.
func recordedEnvelopes(t *testing.T) map[string]map[string][]string {
	t.Helper()
	data, err := os.ReadFile("testdata/sdk_wire.json")
	require.NoError(t, err)
	var recording struct {
		List      []recordedExchange          `json:"list"`
		Exchanges map[string]recordedExchange `json:"exchanges"`
	}
	err = json.Unmarshal(data, &recording)
	require.NoError(t, err)
	exchanges := slices.Concat(recording.List, slices.Collect(maps.Values(recording.Exchanges)))
	layouts := envelopeLayouts()

	shapes := make(map[string]envelopeShape)
	shapeOf := func(envelope string) envelopeShape {
		shape := shapes[envelope]
		if shape == nil {
			shape = make(envelopeShape)
			shapes[envelope] = shape
		}
		return shape
	}
	for _, exchange := range exchanges {
		envelope := envelopeOf(exchange)
		if envelope == "" {
			continue
		}
		var body any
		err = json.Unmarshal(exchange.Response.Body, &body)
		require.NoError(t, err, "%s %s", exchange.Request.Method, exchange.Request.Path)
		shapeOf(envelope).record(layouts[envelope], "$", body)
		if envelope != "schema_list" {
			continue
		}
		var list struct {
			Schemas []any `json:"schemas"`
		}
		err = json.Unmarshal(exchange.Response.Body, &list)
		require.NoError(t, err)
		for _, document := range list.Schemas {
			shapeOf("schema").record(layouts["schema"], "$", document)
		}
	}

	envelopes := make(map[string]map[string][]string, len(shapes))
	for envelope, shape := range shapes {
		paths := make(map[string][]string, len(shape))
		for path, types := range shape {
			sorted := slices.Sorted(maps.Keys(types))
			paths[path] = sorted
		}
		envelopes[envelope] = paths
	}
	return envelopes
}

// The recorded exchanges' envelopes are the baseline's, so a change to one
// changes the baseline in the same change, where review sees it. The api job
// refuses a change that drops a member a release recorded or changes its
// JSON types.
func TestWireEnvelopes_MatchTheirBaseline(t *testing.T) {
	got := recordedEnvelopes(t)
	for envelope := range envelopeLayouts() {
		assert.Contains(t, got, envelope, "testdata/sdk_wire.json records no %s envelope", envelope)
	}
	if *updateRendered {
		encoded, err := json.MarshalIndent(got, "", "  ")
		require.NoError(t, err)
		encoded = append(encoded, '\n')
		err = os.WriteFile(envelopeBaseline, encoded, 0o644)
		require.NoError(t, err)
		return
	}
	data, err := os.ReadFile(envelopeBaseline)
	require.NoError(t, err)
	var want map[string]map[string][]string
	err = json.Unmarshal(data, &want)
	require.NoError(t, err)

	var dropped, retyped, added []string
	for envelope, paths := range want {
		for path, types := range paths {
			recorded, ok := got[envelope][path]
			if !ok {
				dropped = append(dropped, envelope+" "+path)
				continue
			}
			if !slices.Equal(recorded, types) {
				retyped = append(retyped, envelope+" "+path+": "+strings.Join(types, "|")+" is now "+strings.Join(recorded, "|"))
			}
		}
	}
	for envelope, paths := range got {
		for path := range paths {
			_, ok := want[envelope][path]
			if !ok {
				added = append(added, envelope+" "+path)
			}
		}
	}
	slices.Sort(dropped)
	slices.Sort(retyped)
	slices.Sort(added)
	assert.Empty(t, dropped, "%s records these members and no exchange shows them: record an exchange that does; the api job refuses dropping a member a release recorded", envelopeBaseline)
	assert.Empty(t, retyped, "these members' JSON types differ from %s's: record them with -update; the api job refuses changing a member a release recorded", envelopeBaseline)
	assert.Empty(t, added, "%s lacks these members: record them with go test -tags=unit -run TestWireEnvelopes -update", envelopeBaseline)
}
