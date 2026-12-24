package inspect

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/redact"
)

func TestPrintEnv_UsesFieldSeparator(t *testing.T) {
	type inner struct {
		Hosts []string `config:"hosts" sep:";"`
	}
	type cfg struct {
		Inner inner            `config:"inner"`
		Whole []string         `config:"whole" sep:"none"`
		Named map[string]inner `config:"named"`
	}
	want := cfg{Inner: inner{Hosts: []string{"a,b", "c"}}, Whole: []string{"a,b;c"}, Named: map[string]inner{"x": {Hosts: []string{"d", "e"}}}}
	var out bytes.Buffer
	require.NoError(t, PrintEnv(&want, "APP", WithWriter(&out)))
	assert.Contains(t, out.String(), "export APP_INNER_HOSTS='a,b;c'")
	assert.Contains(t, out.String(), "export APP_WHOLE='a,b;c'")
	assert.Contains(t, out.String(), "export APP_NAMED_X_HOSTS='d;e'")
	got, err := config.Load[cfg](t.Context(), config.WithEnvPrefix("APP"), config.WithEnviron(func() []string {
		values := []string{"APP_INNER_HOSTS=a,b;c", "APP_WHOLE=a,b;c", "APP_NAMED_X_HOSTS=d;e"}
		return values
	}))
	require.NoError(t, err)
	assert.Equal(t, want, *got)
	for _, hosts := range [][]string{{""}, {"a;b"}} {
		out.Reset()
		require.NoError(t, PrintEnv(&cfg{Inner: inner{Hosts: hosts}}, "APP", WithWriter(&out)))
		assert.NotContains(t, "\n"+out.String(), "\nexport APP_INNER_HOSTS=")
	}
	out.Reset()
	require.NoError(t, PrintEnv(&cfg{Whole: []string{"a", "b"}}, "APP", WithWriter(&out)))
	assert.NotContains(t, "\n"+out.String(), "\nexport APP_WHOLE=")
}

func TestUsage_ListsWholeCollectionsAndCommentsExamples(t *testing.T) {
	type cfg struct {
		Labels map[string]string `config:"labels" env:"LABELS"`
		Note   string            `config:"note" example:"one\ntwo"`
	}
	var out bytes.Buffer
	require.NoError(t, PrintUsage[cfg]("APP", WithWriter(&out), WithFormat(FormatJSON)))
	var rows []usageRow
	require.NoError(t, json.Unmarshal(out.Bytes(), &rows))
	assert.Equal(t, "labels", rows[0].Key)
	assert.Equal(t, "APP_LABELS", rows[0].Env)
	assert.Equal(t, []string{"LABELS"}, rows[0].AlsoEnv)
	out.Reset()
	require.NoError(t, PrintTemplate[cfg]("APP", WithWriter(&out)))
	assert.Contains(t, out.String(), "env APP_LABELS, LABELS")
	out.Reset()
	require.NoError(t, PrintUsage[cfg]("APP", WithWriter(&out), WithFormat(FormatEnv)))
	for line := range strings.SplitSeq(out.String(), "\n") {
		assert.True(t, line == "" || strings.HasPrefix(line, "#"), "uncommented example: %q", line)
	}
}

func TestPrintExplain_ScalarElements(t *testing.T) {
	type cfg struct {
		Hosts     []string `config:"hosts" default:"a,b"`
		Ports     [2]int   `config:"ports"`
		Passwords []string `config:"passwords" default:"FAKE_CREDENTIAL"`
		Port      int      `config:"port" default:"80"`
	}
	snap, err := config.LoadSnapshot[cfg](t.Context())
	require.NoError(t, err)
	var out bytes.Buffer
	require.NoError(t, PrintExplain(snap.Config, snap.Provenance, WithWriter(&out), WithFormat(FormatJSON)))
	var rows []explainRow
	require.NoError(t, json.Unmarshal(out.Bytes(), &rows))
	require.Len(t, rows, 6)
	assert.Equal(t, "hosts[0]", rows[0].Key)
	assert.Equal(t, "a", rows[0].Value)
	assert.Equal(t, "b", rows[1].Value)
	assert.Equal(t, "0", rows[2].Value)
	assert.Equal(t, redact.Placeholder, rows[4].Value)
	assert.NotContains(t, out.String(), "FAKE_CREDENTIAL")
}

func TestDiagnostics_DoNotPrintStructTags(t *testing.T) {
	type cfg struct {
		Items []struct {
			Password string `config:"password" default:"FAKE_CREDENTIAL" example:"FAKE_EXAMPLE"`
		} `config:"items"`
	}
	anonymous := struct {
		Password string `config:"password" default:"FAKE_CREDENTIAL" example:"FAKE_EXAMPLE"`
	}{}
	unknown := &config.UnknownKeysError{Type: reflect.TypeOf(anonymous), Keys: []config.UnknownKey{{Key: "typo"}}}
	assert.NotContains(t, unknown.Error(), "FAKE_CREDENTIAL")
	assert.NotContains(t, unknown.Error(), "FAKE_EXAMPLE")
	_, err := config.Load[struct {
		Password int `config:"password" example:"FAKE_EXAMPLE"`
	}](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.NotContains(t, err.Error(), "FAKE_EXAMPLE")
	for _, print := range []func(*bytes.Buffer) error{
		func(b *bytes.Buffer) error {
			printUsageErr := PrintUsage[cfg]("APP", WithWriter(b))
			return printUsageErr
		},
		func(b *bytes.Buffer) error {
			printTemplateErr := PrintTemplate[cfg]("APP", WithWriter(b))
			return printTemplateErr
		},
		func(b *bytes.Buffer) error {
			printRedactedErr := PrintRedacted(&cfg{}, WithWriter(b))
			return printRedactedErr
		},
		func(b *bytes.Buffer) error { raw, err := JSONSchema[cfg](); b.Write(raw); return err },
		func(b *bytes.Buffer) error {
			changes, err := config.Diff(&cfg{}, &cfg{Items: []struct {
				Password string `config:"password" default:"FAKE_CREDENTIAL" example:"FAKE_EXAMPLE"`
			}{{}}})
			if err == nil {
				err = json.NewEncoder(b).Encode(changes)
			}
			return err
		},
	} {
		var out bytes.Buffer
		require.NoError(t, print(&out))
		assert.NotContains(t, out.String(), "FAKE_CREDENTIAL")
		assert.NotContains(t, out.String(), "FAKE_EXAMPLE")
	}
}
