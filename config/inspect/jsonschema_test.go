package inspect

import (
	"encoding/json"
	"maps"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

type schemaTree struct {
	Name     string        `config:"name"`
	Children []*schemaTree `config:"children"`
}

type schemaLimits struct {
	Rate  int    `config:"rate" default:"10" validate:"min=1,max=100" desc:"Requests per second"`
	Label string `config:"label" default:"std"`
}

type SchemaBase struct {
	Region string `config:"region" default:"eu" validate:"oneof=eu us"`
}

type schemaExtra struct {
	Keep  string         `config:"keep"`
	Other map[string]any `config:",remain"`
}

type schemaCfg struct {
	SchemaBase `config:",squash"`

	Port    int                     `config:"port" default:"8080" validate:"required,min=1,max=65535" desc:"HTTP port"`
	Timeout time.Duration           `config:"timeout" default:"30s"`
	Debug   bool                    `config:"debug" default:"true"`
	Ratio   float64                 `config:"ratio" validate:"gt=0,lte=1"`
	Mode    string                  `config:"mode" validate:"omitempty,min=3"`
	Level   int                     `config:"level" validate:"oneof=1 2 3"`
	Tags    []string                `config:"tags" validate:"min=1,max=5"`
	Pair    [2]int                  `config:"pair"`
	Limits  map[string]schemaLimits `config:"limits" validate:"max=10"`
	Opt     *schemaLimits           `config:"opt"`
	Nested  *struct {
		Inner *schemaLimits `config:"inner"`
	} `config:"nested"`
	Started  time.Time         `config:"started"`
	Plugin   any               `config:"plugin"`
	Tree     schemaTree        `config:"tree"`
	Extra    schemaExtra       `config:"extra"`
	Password string            `config:"password" default:"hunter2" validate:"min=8,oneof=hunter2 secret12"`
	Token    string            `config:"token" sensitive:"true" validate:"eq=abcdef"`
	Secrets  map[string]string `config:"secrets"`
}

func jsonSchemaOf[T any](t *testing.T) map[string]any {
	t.Helper()
	raw, err := JSONSchema[T]()
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	return doc
}

func TestJSONSchema_Structure(t *testing.T) {
	doc := jsonSchemaOf[schemaCfg](t)
	assert.Equal(t, JSONSchemaDraft, doc["$schema"])
	assert.Equal(t, "object", doc["type"])
	assert.Equal(t, false, doc["additionalProperties"], "a key no field takes fails the load")
	assert.Equal(t, "string", configtest.SchemaProperty(t, doc, "region")["type"], "a squashed struct's keys sit in place")

	limits := configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "limits"))
	assert.Equal(t, "object", limits["type"])
	elem := limits["additionalProperties"].(map[string]any)
	assert.Equal(t, map[string]any{"type": "integer", "default": 10.0, "minimum": 1.0, "maximum": 100.0,
		"description": "Requests per second", "x-config-validation": []any{"min", "max"}, "x-reload": config.ReloadRestart}, configtest.SchemaProperty(t, elem, "rate"),
		"an element struct's defaults and rules")

	tags := configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "tags"))
	assert.Equal(t, map[string]any{"type": "string"}, tags["items"])
	pair := configtest.SchemaProperty(t, doc, "pair")
	assert.InDelta(t, 2, pair["minItems"], 0)
	assert.InDelta(t, 2, pair["maxItems"], 0)

	opt := configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "opt"))
	assert.Equal(t, "object", opt["type"])

	tree := configtest.SchemaProperty(t, doc, "tree")
	assert.Equal(t, "#/$defs/inspect.schemaTree", tree["$ref"], "a recursive struct is referenced")
	defs := doc["$defs"].(map[string]any)
	def := defs["inspect.schemaTree"].(map[string]any)
	children := configtest.SchemaNonNull(t, configtest.SchemaProperty(t, def, "children"))
	assert.Equal(t, map[string]any{"anyOf": []any{map[string]any{"$ref": "#/$defs/inspect.schemaTree"}, map[string]any{"type": "null"}}}, children["items"])

	assert.Equal(t, true, configtest.SchemaProperty(t, doc, "extra")["additionalProperties"], "a remain field takes every other key")
}

func TestJSONSchema_TypedDefaultsAndOpaqueTypes(t *testing.T) {
	doc := jsonSchemaOf[schemaCfg](t)
	assert.InDelta(t, 8080, configtest.SchemaProperty(t, doc, "port")["default"], 0)
	assert.Equal(t, "HTTP port", configtest.SchemaProperty(t, doc, "port")["description"])
	timeout := configtest.SchemaProperty(t, doc, "timeout")
	assert.Equal(t, "string", timeout["type"])
	assert.Equal(t, "30s", timeout["default"], "a duration as the text it decodes from")
	assert.Equal(t, "time.Duration", timeout["x-config-type"])
	assert.Equal(t, true, configtest.SchemaProperty(t, doc, "debug")["default"])
	started := configtest.SchemaProperty(t, doc, "started")
	assert.Equal(t, "string", started["type"], "a type that decodes from text")
	assert.Equal(t, "time.Time", started["x-config-type"])
	plugin := configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "plugin"))
	assert.Equal(t, "interface {}", plugin["x-config-type"])
	assert.NotContains(t, plugin, "type", "an interface is unconstrained")
}

func TestJSONSchema_Rules(t *testing.T) {
	doc := jsonSchemaOf[schemaCfg](t)
	port := configtest.SchemaProperty(t, doc, "port")
	assert.InDelta(t, 1, port["minimum"], 0)
	assert.InDelta(t, 65535, port["maximum"], 0)
	assert.Equal(t, []any{"required", "min", "max"}, port["x-config-validation"])
	assert.NotContains(t, doc, "required", "a file need not set a required key: another source may")

	ratio := configtest.SchemaProperty(t, doc, "ratio")
	assert.InDelta(t, 0, ratio["exclusiveMinimum"], 0)
	assert.InDelta(t, 1, ratio["maximum"], 0)
	assert.Equal(t, []any{1.0, 2.0, 3.0}, configtest.SchemaProperty(t, doc, "level")["enum"])
	assert.Equal(t, []any{"eu", "us"}, configtest.SchemaProperty(t, doc, "region")["enum"])

	mode := configtest.SchemaProperty(t, doc, "mode")
	assert.NotContains(t, mode, "minLength", "the bound applies only to nonempty strings")
	assert.Contains(t, mode, "allOf")
	assert.Equal(t, []any{"omitempty", "min"}, mode["x-config-validation"])

	tags := configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "tags"))
	assert.InDelta(t, 1, tags["minItems"], 0)
	assert.InDelta(t, 5, tags["maxItems"], 0)
	assert.InDelta(t, 10, configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "limits"))["maxProperties"], 0)
}

// A sensitive key is writeOnly, with no default, enum or const: an operand
// can be a credential. Its size bounds stay.
func TestJSONSchema_SensitiveKeysCarryNoValues(t *testing.T) {
	raw, err := JSONSchema[schemaCfg]()
	require.NoError(t, err)
	for _, secret := range []string{"hunter2", "secret12", "abcdef"} {
		assert.NotContains(t, string(raw), secret)
	}
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	password := configtest.SchemaProperty(t, doc, "password")
	assert.Equal(t, map[string]any{"type": "string", "writeOnly": true, "minLength": 8.0, "x-config-validation": []any{"min", "oneof"}, "x-reload": config.ReloadRestart}, password)
	token := configtest.SchemaProperty(t, doc, "token")
	assert.Equal(t, true, token["writeOnly"])
	assert.NotContains(t, token, "const")
	secrets := configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "secrets"))
	assert.NotContains(t, secrets, "additionalProperties", "a sensitive map's entries are not described")
}

func TestJSONSchema_DeterministicAndRefusesNonStructs(t *testing.T) {
	a, err := JSONSchema[schemaCfg]()
	require.NoError(t, err)
	b, err := JSONSchema[schemaCfg]()
	require.NoError(t, err)
	assert.Equal(t, string(a), string(b))

	_, err = JSONSchema[int]()
	require.ErrorIs(t, err, config.ErrSchema)
}

type schemaGenericTree[T any] struct {
	Next  *schemaGenericTree[T] `config:"next"`
	Value T                     `config:"value"`
}

type schemaGenericCfg struct {
	Tree schemaGenericTree[url.URL] `config:"tree"`
}

// A definition's name is one JSON Pointer token and a URI fragment as
// written, whatever its Go type's name holds.
func TestJSONSchema_DefinitionNamesResolve(t *testing.T) {
	doc := jsonSchemaOf[schemaGenericCfg](t)
	defs, ok := doc["$defs"].(map[string]any)
	require.True(t, ok)
	require.Len(t, defs, 1)
	for name := range defs {
		assert.Regexp(t, `^[A-Za-z0-9._-]+$`, name)
	}
	ref, ok := configtest.SchemaProperty(t, doc, "tree")["$ref"].(string)
	require.True(t, ok)
	assert.Contains(t, defs, strings.TrimPrefix(ref, "#/$defs/"))
}

type SchemaRemain struct {
	Other map[string]any `config:",remain"`
}

type schemaSquashedRemain struct {
	SchemaRemain `config:",squash"`
}

type schemaQuotedOneOf struct {
	Mode  string  `config:"mode" validate:"oneof='hello world' goodbye"`
	Count int     `config:"count" validate:"oneof=1 05 +7 8"`
	Ratio float64 `config:"ratio" validate:"oneof=0.5 1"`
}

// Rules are read as the validator reads them: quoted values keep their
// spaces, an integer matches only its decimal text, and a remain field a
// squashed struct holds opens the object.
func TestJSONSchema_RulesAsTheValidatorReadsThem(t *testing.T) {
	doc := jsonSchemaOf[schemaQuotedOneOf](t)
	assert.Equal(t, []any{"hello world", "goodbye"}, configtest.SchemaProperty(t, doc, "mode")["enum"])
	assert.Equal(t, []any{1.0, 8.0}, configtest.SchemaProperty(t, doc, "count")["enum"])
	assert.NotContains(t, configtest.SchemaProperty(t, doc, "ratio"), "enum", "the validator does not compare floats")

	doc = jsonSchemaOf[schemaSquashedRemain](t)
	assert.Equal(t, true, doc["additionalProperties"])
}

// schemaRecNode is a recursive section whose annotations come from where it
// is held: a reload class and sensitivity it inherits.
type schemaRecNode struct {
	Value    int             `config:"value"`
	Label    string          `config:"label" example:"SYNTHETIC-EXAMPLE" validate:"omitempty,oneof=SYNTHETIC-ENUM other"`
	Children []schemaRecNode `config:"children"`
}

type schemaLiveFirst struct {
	Live    schemaRecNode `config:"live" reload:"live"`
	Restart schemaRecNode `config:"restart" reload:"restart"`
	Hidden  schemaRecNode `config:"hidden" sensitive:"true"`
	Again   schemaRecNode `config:"again" reload:"live"`
}

type schemaRestartFirst struct {
	Restart schemaRecNode `config:"restart" reload:"restart"`
	Hidden  schemaRecNode `config:"hidden" sensitive:"true"`
	Live    schemaRecNode `config:"live" reload:"live"`
	Again   schemaRecNode `config:"again" reload:"live"`
}

// resolved is s, or the $defs entry s refers to.
func resolved(t *testing.T, doc, s map[string]any) map[string]any {
	t.Helper()
	ref, ok := s["$ref"].(string)
	if !ok {
		return s
	}
	name, found := strings.CutPrefix(ref, "#/$defs/")
	require.True(t, found, "a local reference: %s", ref)
	def, ok := doc["$defs"].(map[string]any)[name].(map[string]any)
	require.True(t, ok, "%s resolves", ref)
	return def
}

// assertRefsResolve checks that every $ref in v names a $defs entry.
func assertRefsResolve(t *testing.T, doc map[string]any, v any) {
	t.Helper()
	switch v := v.(type) {
	case map[string]any:
		_, isRef := v["$ref"]
		if isRef {
			resolved(t, doc, v)
		}
		for _, e := range v {
			assertRefsResolve(t, doc, e)
		}
	case []any:
		for _, e := range v {
			assertRefsResolve(t, doc, e)
		}
	}
}

// A recursive section held by keys of different reload classes or
// sensitivity has a $defs entry per policy, so following any key's
// references reaches the annotations FieldFor gives it, in either
// declaration order; keys with one policy share an entry.
func TestJSONSchema_RecursiveDefinitionsKeepInheritedPolicy(t *testing.T) {
	for name, doc := range map[string]func(*testing.T) map[string]any{
		"live first":    jsonSchemaOf[schemaLiveFirst],
		"restart first": jsonSchemaOf[schemaRestartFirst],
	} {
		t.Run(name, func(t *testing.T) {
			doc := doc(t)
			assertRefsResolve(t, doc, doc)
			assert.Len(t, doc["$defs"], 3, "live, restart and sensitive: again shares live's")
			assert.Equal(t, configtest.SchemaProperty(t, doc, "live")["$ref"], configtest.SchemaProperty(t, doc, "again")["$ref"])
			hidden := resolved(t, doc, configtest.SchemaProperty(t, doc, "hidden"))
			assert.Equal(t, map[string]any{"type": "array"}, configtest.SchemaNonNull(t, configtest.SchemaProperty(t, hidden, "children")), "a sensitive list describes nothing inside")
			for _, owner := range []string{"live", "restart", "hidden"} {
				node := resolved(t, doc, configtest.SchemaProperty(t, doc, owner))
				child, grandchild := node, node
				if owner != "hidden" {
					child = resolved(t, doc, configtest.SchemaNonNull(t, configtest.SchemaProperty(t, node, "children"))["items"].(map[string]any))
					grandchild = resolved(t, doc, configtest.SchemaNonNull(t, configtest.SchemaProperty(t, child, "children"))["items"].(map[string]any))
				}
				for key, s := range map[string]map[string]any{
					owner + ".value":                         configtest.SchemaProperty(t, node, "value"),
					owner + ".children[0].label":             configtest.SchemaProperty(t, child, "label"),
					owner + ".children[0].children[1].value": configtest.SchemaProperty(t, grandchild, "value"),
				} {
					var f config.Field
					switch name {
					case "live first":
						f = mustFieldFor[schemaLiveFirst](t, key)
					default:
						f = mustFieldFor[schemaRestartFirst](t, key)
					}
					assert.Equal(t, f.Reload, s["x-reload"], key)
					assert.Equal(t, f.Sensitive, s["writeOnly"] == true, key)
				}
				label := configtest.SchemaProperty(t, child, "label")
				text, err := json.Marshal(node)
				require.NoError(t, err)
				if owner == "hidden" {
					assert.NotContains(t, string(text), "SYNTHETIC-", "a sensitive owner's entry shows no example or enum")
				} else {
					assert.Equal(t, []any{"SYNTHETIC-EXAMPLE"}, label["examples"])
					assert.Contains(t, string(text), "SYNTHETIC-ENUM")
				}
			}
		})
	}
	// Entries are named in declaration order, whatever order a map holds
	// them in: the first policy met takes the type's name.
	for name, tc := range map[string]struct {
		doc  map[string]any
		refs map[string]string
	}{
		"live first": {jsonSchemaOf[schemaLiveFirst](t), map[string]string{
			"live": "inspect.schemaRecNode", "restart": "inspect.schemaRecNode_2", "hidden": "inspect.schemaRecNode_3", "again": "inspect.schemaRecNode",
		}},
		"restart first": {jsonSchemaOf[schemaRestartFirst](t), map[string]string{
			"restart": "inspect.schemaRecNode", "hidden": "inspect.schemaRecNode_2", "live": "inspect.schemaRecNode_3", "again": "inspect.schemaRecNode_3",
		}},
	} {
		for key, def := range tc.refs {
			assert.Equal(t, "#/$defs/"+def, configtest.SchemaProperty(t, tc.doc, key)["$ref"], name+": "+key)
		}
	}
}

func mustFieldFor[T any](t *testing.T, key string) config.Field {
	t.Helper()
	f, err := config.FieldFor[T](key)
	require.NoError(t, err)
	return f
}

type (
	schemaRecList []schemaRecList
	schemaRecMap  map[string]schemaRecMap
	schemaRing    [2]*schemaRing
	schemaKids    []schemaKid
	schemaKid     struct {
		Name string     `config:"name"`
		Kids schemaKids `config:"kids"`
	}
)

type schemaRecCollections struct {
	List     schemaRecList  `config:"list" validate:"max=3"`
	Map      schemaRecMap   `config:"map" validate:"min=1"`
	Ring     schemaRing     `config:"ring"`
	Kids     schemaKids     `config:"kids"`
	Plain    []int          `config:"plain" validate:"max=2"`
	PlainMap map[string]int `config:"plain_map"`
	Secret   schemaRecList  `config:"secret" sensitive:"true"`
}

// A named list or map holding itself, directly or through a struct, is a
// $defs entry like a recursive struct: the schema is finite and every
// reference resolves. A key's own rules still bound it, a fixed array keeps
// its length and a sensitive one describes nothing inside.
func TestJSONSchema_RecursiveCollectionsAreReferenced(t *testing.T) {
	// A renderer that recursed without end would overflow this stack at
	// once rather than run until the test times out.
	defer debug.SetMaxStack(debug.SetMaxStack(32 << 20))
	doc := jsonSchemaOf[schemaRecCollections](t)
	assertRefsResolve(t, doc, doc)

	list := configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "list"))
	assert.Equal(t, map[string]any{"$ref": "#/$defs/inspect.schemaRecList", "type": "array", "maxItems": 3.0}, list)
	assert.Equal(t, map[string]any{"type": "array", "items": map[string]any{"anyOf": []any{
		map[string]any{"$ref": "#/$defs/inspect.schemaRecList", "type": "array"}, map[string]any{"type": "null"}}}}, resolved(t, doc, list))

	m := configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "map"))
	assert.Equal(t, map[string]any{"$ref": "#/$defs/inspect.schemaRecMap", "type": "object", "minProperties": 1.0}, m)
	assert.Equal(t, map[string]any{"type": "object", "additionalProperties": map[string]any{"anyOf": []any{
		map[string]any{"$ref": "#/$defs/inspect.schemaRecMap", "type": "object"}, map[string]any{"type": "null"}}}}, resolved(t, doc, m))

	ring := resolved(t, doc, configtest.SchemaProperty(t, doc, "ring"))
	assert.InDelta(t, 2.0, ring["minItems"], 0)
	assert.InDelta(t, 2.0, ring["maxItems"], 0)
	assert.Equal(t, "#/$defs/inspect.schemaRing", configtest.SchemaNonNull(t, ring["items"].(map[string]any))["$ref"])

	kids := resolved(t, doc, configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "kids")))
	kid := kids["items"].(map[string]any)
	assert.Equal(t, "object", kid["type"], "the struct inside the cycle is written in place")
	assert.Equal(t, "#/$defs/inspect.schemaKids", configtest.SchemaNonNull(t, configtest.SchemaProperty(t, kid, "kids"))["$ref"])

	assert.Equal(t, map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "maxItems": 2.0}, configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "plain")))
	assert.Equal(t, map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "integer"}}, configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "plain_map")))
	assert.Equal(t, map[string]any{"type": "array"}, configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "secret")))
	assert.Equal(t, true, configtest.SchemaProperty(t, doc, "secret")["writeOnly"])
	assert.ElementsMatch(t, []string{"inspect.schemaRecList", "inspect.schemaRecMap", "inspect.schemaRing", "inspect.schemaKids"}, slices.Collect(maps.Keys(doc["$defs"].(map[string]any))))
}

type ownExtensionSchema struct {
	Tenant string `config:"x-tenant"`
}

// The schema allows the top-level x- keys a load accepts, and no others.
func TestJSONSchema_ExtensionKeys(t *testing.T) {
	doc := jsonSchemaOf[schemaCfg](t)
	assert.Equal(t, map[string]any{"^x-": true}, doc["patternProperties"])
	tree := doc["$defs"].(map[string]any)["inspect.schemaTree"].(map[string]any)
	assert.NotContains(t, tree, "patternProperties", "a section allows none")
	own := jsonSchemaOf[ownExtensionSchema](t)
	assert.NotContains(t, own, "patternProperties", "beside an x- setting they are unknown keys")
}
