package inspect

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/knadh/koanf/providers/confmap"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// SetDefaults can turn a tagged section off and set a whole section or a
// list; the elements of a list it sets take their element defaults.
type defaultsBlock struct {
	Count int    `koanf:"count" default:"2"`
	Label string `koanf:"label"`
}

type defaultsBranches struct {
	Off     *defaultsBlock  `koanf:"off"`
	On      defaultsBlock   `koanf:"on"`
	Entries []defaultsBlock `koanf:"entries"`
}

func (d *defaultsBranches) SetDefaults() {
	d.Off = nil
	d.On = defaultsBlock{Count: 9, Label: "declared"}
	d.Entries = []defaultsBlock{{Label: "first"}}
}

func TestSetDefaults_NullStructsAndLists(t *testing.T) {
	want, err := config.Load[defaultsBranches](t.Context())
	require.NoError(t, err)
	assert.Nil(t, want.Off)
	assert.Equal(t, defaultsBlock{Count: 9, Label: "declared"}, want.On)
	assert.Equal(t, []defaultsBlock{{Count: 2, Label: "first"}}, want.Entries)

	rows, err := Usage[defaultsBranches]("")
	require.NoError(t, err)
	byKey := map[string]UsageEntry{}
	for _, r := range rows {
		byKey[r.Key] = r
	}
	assert.False(t, byKey["off.count"].hasDefault, "the section SetDefaults turned off has no defaults")
	assert.Equal(t, "declared", byKey["on.label"].Default)
	assert.JSONEq(t, `[{"count":2,"label":"first"}]`, byKey["entries"].Default)

	var buf bytes.Buffer
	require.NoError(t, PrintTemplate[defaultsBranches]("", WithWriter(&buf), WithFormat(FormatJSON)))
	var tree map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &tree))
	got, err := config.Decode[defaultsBranches](t.Context(), tree)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	doc := jsonSchemaOf[defaultsBranches](t)
	assert.Contains(t, configtest.SchemaProperty(t, doc, "off"), "default")
	assert.Equal(t, "declared", configtest.SchemaProperty(t, configtest.SchemaProperty(t, doc, "on"), "label")["default"])

	got, err = config.Load[defaultsBranches](t.Context(),
		config.WithBaseProvider(confmap.Provider(map[string]any{"on.count": 1}, "."), nil))
	require.NoError(t, err)
	assert.Equal(t, defaultsBlock{Count: 1, Label: "declared"}, got.On)
}
