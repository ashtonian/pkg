package inspect

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

func TestDurationBoundsPreserveRuntimeConstraints(t *testing.T) {
	type settings struct {
		Window    time.Duration  `koanf:"window" default:"30s" validate:"min=1s,min=100ms"`
		Quorum    time.Duration  `koanf:"quorum" default:"5s" validate:"min=100ms"`
		Exclusive time.Duration  `koanf:"exclusive" default:"1s" validate:"gte=100ms,gt=100ms,lt=2s,lte=3s"`
		Optional  time.Duration  `koanf:"optional" validate:"omitempty,min=1s,max=5s"`
		Pointer   *time.Duration `koanf:"pointer" validate:"omitempty,min=1s"`
		Before    time.Duration  `koanf:"before" default:"2s" validate:"min=1s,omitempty,max=5s"`
		Exact     time.Duration  `koanf:"exact" default:"9007199254740993ns" validate:"eq=9007199254740993ns"`
		Literal   time.Duration  `koanf:"literal" default:"1s" validate:"min=0x3b9aca00"`
		Secret    time.Duration  `koanf:"secret" default:"1s" sensitive:"true" validate:"min=1s"`
	}
	rows, err := Usage[settings]("")
	require.NoError(t, err)
	byKey := map[string]UsageEntry{}
	for _, row := range rows {
		byKey[row.Key] = row
	}
	assert.Equal(t, []UsageBounds{{Target: "duration", Minimum: "1000000000"}}, byKey["window"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "duration", Minimum: "100000000"}}, byKey["quorum"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "duration", Minimum: "100000000", Maximum: "2000000000", ExclusiveMinimum: true, ExclusiveMaximum: true}}, byKey["exclusive"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "duration", Minimum: "1000000000", Maximum: "5000000000", ZeroAllowed: true}}, byKey["optional"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "duration", Minimum: "1000000000", ZeroAllowed: true}}, byKey["pointer"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "duration", Minimum: "1000000000"}, {Target: "duration", Maximum: "5000000000", ZeroAllowed: true}}, byKey["before"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "duration", Minimum: "9007199254740993", Maximum: "9007199254740993"}}, byKey["exact"].Bounds)
	assert.Equal(t, byKey["window"].Bounds, byKey["literal"].Bounds)
	assert.Empty(t, byKey["secret"].Bounds)
	for _, tt := range []struct {
		key, value string
		valid      bool
	}{
		{"window", "1s", true}, {"window", "999ms", false},
		{"quorum", "100ms", true}, {"quorum", "99ms", false},
		{"exclusive", "100ms", false}, {"exclusive", "101ms", true}, {"exclusive", "2s", false},
		{"optional", "0s", true}, {"optional", "500ms", false}, {"optional", "5s", true},
		{"before", "0s", false}, {"before", "1s", true}, {"before", "6s", false},
	} {
		t.Run(tt.key+"/"+tt.value, func(t *testing.T) {
			checkErr := config.CheckKey[settings](t.Context(), tt.key, tt.value)
			if tt.valid {
				assert.NoError(t, checkErr)
			} else {
				assert.Error(t, checkErr)
			}
		})
	}
	raw, err := JSONSchema[settings]()
	require.NoError(t, err)
	var root map[string]any
	require.NoError(t, json.Unmarshal(raw, &root))
	properties := root["properties"].(map[string]any)
	window := properties["window"].(map[string]any)
	assert.Equal(t, "string", window["type"])
	assert.NotContains(t, window, "minimum")
	assert.Contains(t, window, "x-config-duration-bounds")
	assert.NotContains(t, properties["secret"], "x-config-duration-bounds")
	assert.Contains(t, string(raw), `"const": 9007199254740993`)
	var markdown bytes.Buffer
	require.NoError(t, PrintUsage[settings]("", WithFormat(FormatMarkdown), WithWriter(&markdown)))
	assert.Contains(t, markdown.String(), "duration &gt;= 1s")
	assert.Contains(t, markdown.String(), "duration &gt; 100ms, duration &lt; 2s")
}

type omissionConfig struct {
	Mode     string   `koanf:"mode" validate:"omitempty,oneof=a b"`
	Limit    int      `koanf:"limit" validate:"omitempty,min=1,max=64"`
	Pointer  *int     `koanf:"pointer" validate:"omitempty,min=1"`
	List     []string `koanf:"list" validate:"omitempty,min=1"`
	Before   string   `koanf:"before" default:"abc" validate:"min=2,omitempty,max=4"`
	Required *int     `koanf:"required" default:"1" validate:"required,omitempty,min=1"`
	After    string   `koanf:"after" validate:"omitempty,required,min=2"`
	Password string   `koanf:"password" validate:"omitempty,min=8,oneof=secret-example"`
	PIN      int      `koanf:"pin" sensitive:"true" validate:"min=123,max=456"`
}

func TestUsageBoundsAxesAndIntegerPrecision(t *testing.T) {
	type settings struct {
		Count int            `koanf:"count" validate:"min=10,min=1,gt=2,lte=20,lt=30"`
		Ratio float64        `koanf:"ratio" validate:"gt=0.1,lt=0.9"`
		Text  string         `koanf:"text" validate:"len=3"`
		Items []int          `koanf:"items" validate:"min=1,max=3"`
		Named map[string]int `koanf:"named" validate:"min=2,max=4"`
		Equal int64          `koanf:"equal" validate:"eq=9007199254740993"`
		Large uint64         `koanf:"large" validate:"omitempty,oneof=18446744073709551614 18446744073709551615,max=18446744073709551615"`
	}
	rows, err := Usage[settings]("")
	require.NoError(t, err)
	byKey := map[string]UsageEntry{}
	for _, r := range rows {
		byKey[r.Key] = r
	}
	assert.Equal(t, []UsageBounds{{Target: "value", Minimum: "10", Maximum: "20"}}, byKey["count"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "value", Minimum: "0.1", Maximum: "0.9", ExclusiveMinimum: true, ExclusiveMaximum: true}}, byKey["ratio"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "length", Minimum: "3", Maximum: "3"}}, byKey["text"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "items", Minimum: "1", Maximum: "3"}}, byKey["items"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "properties", Minimum: "2", Maximum: "4"}}, byKey["named"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "value", Minimum: "9007199254740993", Maximum: "9007199254740993"}}, byKey["equal"].Bounds)
	assert.Equal(t, []string{"0", "18446744073709551614", "18446744073709551615"}, byKey["large"].Allowed)
	raw, err := JSONSchema[settings]()
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"const": 9007199254740993`)
	assert.Contains(t, string(raw), `"maximum": 18446744073709551615`)
	encoded, err := json.Marshal(rows)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"minimum":9007199254740993`)
}

func TestCollectionBoundsRejectUnconditionallyInvalidNull(t *testing.T) {
	type settings struct {
		Items   []string       `koanf:"items" validate:"min=1"`
		Named   map[string]int `koanf:"named" validate:"min=1"`
		Pointer *int           `koanf:"pointer" validate:"min=1"`
	}
	doc := jsonSchemaOf[settings](t)
	for _, key := range []string{"items", "named", "pointer"} {
		assert.False(t, matchesConstraint(configtest.SchemaProperty(t, doc, key), nil), key)
	}
	_, err := config.Load[settings](t.Context())
	require.ErrorIs(t, err, config.ErrValidation)
}

func TestConditionalConstraintsMatchLoading(t *testing.T) {
	doc := jsonSchemaOf[omissionConfig](t)
	for _, tc := range []struct {
		key   string
		value any
		valid bool
	}{
		{"mode", "", true}, {"mode", "a", true}, {"mode", "wrong", false},
		{"limit", int64(0), true}, {"limit", int64(64), true}, {"limit", int64(65), false},
		{"pointer", nil, true}, {"pointer", int64(0), false}, {"pointer", int64(1), true},
		{"list", nil, true}, {"list", []any{}, false}, {"list", []any{"a"}, true},
		{"before", "", false}, {"before", "abc", true}, {"before", "abcde", false},
		{"required", nil, false}, {"required", int64(1), true},
		{"after", "", true}, {"after", "a", false}, {"after", "ab", true},
	} {
		t.Run(fmt.Sprintf("%s/%v", tc.key, tc.value), func(t *testing.T) {
			_, err := config.Decode[omissionConfig](t.Context(), map[string]any{tc.key: tc.value, "pin": 123})
			assert.Equal(t, tc.valid, err == nil, "Load: %v", err)
			assert.Equal(t, tc.valid, matchesConstraint(configtest.SchemaProperty(t, doc, tc.key), tc.value), "schema: %v", configtest.SchemaProperty(t, doc, tc.key))
		})
	}
	mode := configtest.SchemaProperty(t, doc, "mode")
	require.Equal(t, []any{map[string]any{"anyOf": []any{map[string]any{"const": ""}, map[string]any{"type": "string", "enum": []any{"a", "b"}}}}}, mode["allOf"])
}

func TestUsageBoundsShareSchemaRules(t *testing.T) {
	rows, err := Usage[omissionConfig]("")
	require.NoError(t, err)
	byKey := map[string]UsageEntry{}
	for _, r := range rows {
		byKey[r.Key] = r
	}
	assert.Equal(t, []string{"", "a", "b"}, byKey["mode"].Allowed)
	assert.Equal(t, []UsageBounds{{Target: "value", Minimum: "1", Maximum: "64", ZeroAllowed: true}}, byKey["limit"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "value", Minimum: "1", ZeroAllowed: true}}, byKey["pointer"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "items", Minimum: "1", ZeroAllowed: true}}, byKey["list"].Bounds)
	assert.Equal(t, []UsageBounds{{Target: "length", Minimum: "2"}, {Target: "length", Maximum: "4", ZeroAllowed: true}}, byKey["before"].Bounds)
	assert.Empty(t, byKey["password"].Allowed)
	assert.Equal(t, []UsageBounds{{Target: "length", Minimum: "8", ZeroAllowed: true}}, byKey["password"].Bounds)
	assert.Empty(t, byKey["pin"].Bounds)
	assert.False(t, byKey["after"].Required)
	var buf bytes.Buffer
	require.NoError(t, PrintUsage[omissionConfig]("", WithFormat(FormatMarkdown), WithWriter(&buf)))
	assert.Contains(t, buf.String(), "| Bounds |")
	assert.Contains(t, buf.String(), "zero or (value &gt;= 1, value &lt;= 64)")
	assert.NotContains(t, buf.String(), "secret-example")
}
