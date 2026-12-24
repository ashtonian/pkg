package inspect

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/reload"
)

type ambiguousSensitivity struct {
	Note string `config:"note" sensitve:"true"`
}

type misspeltDefault struct {
	Port int `config:"port" defualt:"80"`
}

type foreignDefault struct {
	Port int `config:"port" defualt:"80"`
}

func (foreignDefault) ForeignTagKeys() []string {
	keys := []string{"defualt"}
	return keys
}

type plainSensitivity struct {
	Note string `config:"note" sensitive:"true"`
	Port int    `config:"port" default:"80"`
}

const harmlessMarker = "HARMLESS-MARKER"

// Checked redaction holds a type's declarations to the policy a load does:
// a value whose sensitivity declaration is misspelt is never printed, by
// the checked helpers, their compatibility wrappers or any print format,
// whoever populated it.
func TestDeclarationPolicy_AmbiguousSensitivityNeverPrints(t *testing.T) {
	live := ambiguousSensitivity{Note: harmlessMarker}
	_, err := config.Load[ambiguousSensitivity](t.Context(), config.WithDefaults(map[string]any{"note": harmlessMarker}))
	require.ErrorIs(t, err, config.ErrSchema)
	want := err.Error()

	m, err := RedactedMapChecked(live)
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Equal(t, want, "loading config: "+err.Error())
	assert.Nil(t, m)
	assert.Nil(t, RedactedMap(live))
	assert.Nil(t, RedactedMap(&live))
	tree, err := RedactedTreeChecked(live)
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Nil(t, tree)
	assert.Nil(t, RedactedTree(live))
	for _, format := range []string{FormatTable, FormatJSON, FormatYAML} {
		var out bytes.Buffer
		require.ErrorIs(t, PrintRedacted(live, WithWriter(&out), WithFormat(format)), config.ErrSchema, format)
		assert.Empty(t, out.String(), format)
	}
	var out bytes.Buffer
	require.ErrorIs(t, PrintEnv(live, "APP", WithWriter(&out)), config.ErrSchema)
	assert.Empty(t, out.String())

	type holder struct {
		Plugin any `config:"plugin"`
	}
	m, err = RedactedMapChecked(holder{Plugin: live})
	require.ErrorIs(t, err, config.ErrSchema, "a struct held in an interface is checked as it is reached")
	assert.Nil(t, m)

	// Raw inspection still reads the type, to diagnose it.
	fields, err := config.FieldsChecked[ambiguousSensitivity]()
	require.NoError(t, err)
	assert.Equal(t, "note", fields[0].Path)
	raw, err := Tree(live)
	require.NoError(t, err)
	assert.Equal(t, harmlessMarker, raw["note"])
}

// Every generator an operator reads agrees with a load on a misspelt tag
// key, and on a key the declaring type lists as another library's.
func TestDeclarationPolicy_GeneratorsAgreeWithLoad(t *testing.T) {
	_, loadErr := config.Load[misspeltDefault](t.Context(), config.WithSkipValidation())
	require.ErrorIs(t, loadErr, config.ErrSchema)
	assert.Contains(t, loadErr.Error(), `field Port of inspect.misspeltDefault has tag key "defualt"; did you mean "default"?`)
	var out bytes.Buffer
	for name, generate := range map[string]func() error{
		"Usage": func() error { _, err := Usage[misspeltDefault]("APP"); return err },
		"PrintUsage": func() error {
			err := PrintUsage[misspeltDefault]("APP", WithWriter(&out))
			return err
		},
		"JSONSchema": func() error { _, err := JSONSchema[misspeltDefault](); return err },
		"PrintTemplate": func() error {
			err := PrintTemplate[misspeltDefault]("APP", WithWriter(&out))
			return err
		},
		"PrintEnv": func() error {
			err := PrintEnv(misspeltDefault{}, "APP", WithWriter(&out))
			return err
		},
		"Diff":         func() error { _, err := config.Diff(&misspeltDefault{}, &misspeltDefault{Port: 1}); return err },
		"CanonicalKey": func() error { _, err := config.CanonicalKey[misspeltDefault]("port"); return err },
		"DecodeEdits": func() error {
			_, err := config.DecodeEdits[misspeltDefault](t.Context(), nil, map[string]any{"port": 1})
			return err
		},
		"reload.New": func() error {
			loader := config.NewLoader[misspeltDefault](config.WithSkipValidation())
			_, err := reload.New(t.Context(), loader, configtest.DiscardLogger())
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			out.Reset()
			err := generate()
			require.ErrorIs(t, err, config.ErrSchema)
			assert.Contains(t, err.Error(), `field Port of inspect.misspeltDefault has tag key "defualt"`)
			assert.Empty(t, out.String())
		})
	}

	got, err := config.Load[foreignDefault](t.Context(), config.WithSkipValidation())
	require.NoError(t, err)
	assert.Zero(t, got.Port, "the foreign key is not config's default")
	rows, err := Usage[foreignDefault]("APP")
	require.NoError(t, err)
	assert.Empty(t, rows[0].Default)
	doc := jsonSchemaOf[foreignDefault](t)
	assert.NotContains(t, configtest.SchemaProperty(t, doc, "port"), "default")
	m, err := RedactedMapChecked(foreignDefault{Port: 8})
	require.NoError(t, err)
	assert.Equal(t, "8", m["port"])
	require.NoError(t, PrintTemplate[foreignDefault]("APP", WithWriter(&out)))
}

// A valid schema keeps its redaction and its metadata, and a live value
// still prints without its tags decoding.
func TestDeclarationPolicy_ValidSchemasUnchanged(t *testing.T) {
	m, err := RedactedMapChecked(plainSensitivity{Note: harmlessMarker, Port: 1})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"note": "[REDACTED]", "port": "1"}, m)
	rows, err := Usage[plainSensitivity]("APP")
	require.NoError(t, err)
	assert.Equal(t, "80", rows[1].Default)
	got, err := config.Load[plainSensitivity](t.Context(), config.WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 80, got.Port)

	type badDefault struct {
		Labels map[string]string `config:"labels" default:"not-entries"`
	}
	m, err = RedactedMapChecked(badDefault{Labels: map[string]string{"k": "v"}})
	require.NoError(t, err, "printing a live value does not decode its defaults")
	assert.Equal(t, "v", m[`labels["k"]`])
	_, loadErr := config.Load[badDefault](t.Context(), config.WithSkipValidation())
	require.ErrorIs(t, loadErr, config.ErrSchema)
	_, err = Usage[badDefault]("APP")
	require.ErrorIs(t, err, config.ErrSchema, "usage shows the default a load refuses")
	assert.Equal(t, loadErr.Error(), "loading config: "+err.Error())
	_, err = JSONSchema[badDefault]()
	require.ErrorIs(t, err, config.ErrSchema)
}

// A TreeFunc callback judges each leaf by its Field, so a misspelt
// sensitivity tag would hand the documented redaction recipe a value it
// takes for ordinary. With a callback, TreeFunc refuses the type as checked
// redaction does, wherever the type is reached; Tree, which withholds
// nothing, still exports it.
func TestTreeFunc_CallbackRefusesMisspeltTagKeys(t *testing.T) {
	live := ambiguousSensitivity{Note: harmlessMarker}
	redact := func(_ string, f config.Field, v any) any {
		if f.Sensitive && v != nil {
			return redact.Placeholder
		}
		return v
	}
	type sensitiveHolder struct {
		Notes map[string]ambiguousSensitivity `config:"notes" sensitive:"true"`
	}
	type dynamicHolder struct {
		Plugin any `config:"plugin"`
	}
	for name, cfg := range map[string]any{
		"root":              live,
		"sensitive map":     sensitiveHolder{Notes: map[string]ambiguousSensitivity{"a": live}},
		"interface's value": dynamicHolder{Plugin: live},
	} {
		tree, err := TreeFunc(cfg, redact)
		require.ErrorIs(t, err, config.ErrSchema, name)
		assert.Nil(t, tree, name)
	}

	raw, err := TreeFunc(live, nil)
	require.NoError(t, err)
	assert.Equal(t, harmlessMarker, raw["note"])
}
