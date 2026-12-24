package config

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

type emptyYAMLServer struct {
	Host string `config:"host" default:"localhost"`
	Port int    `config:"port" default:"8080" validate:"min=1"`
}

type emptyYAMLConfig struct {
	Name    string                      `config:"name" default:"svc"`
	Tags    []string                    `config:"tags" default:"a,b"`
	Labels  map[string]string           `config:"labels" default:"team=core"`
	Server  emptyYAMLServer             `config:"server"`
	Servers []emptyYAMLServer           `config:"servers"`
	Named   map[string]*emptyYAMLServer `config:"named"`
}

// loadYAMLFiles loads T from files holding bodies, each above the one before.
func loadYAMLFiles[T any](t *testing.T, bodies ...string) (Snapshot[T], error) {
	t.Helper()
	dir := t.TempDir()
	paths := make([]string, len(bodies))
	for i, body := range bodies {
		paths[i] = filepath.Join(dir, string(rune('a'+i))+".yaml")
		configtest.WriteFile(t, paths[i], body)
	}
	snap, err := LoadSnapshot[T](t.Context(), WithRequiredFiles(paths...))
	return snap, err
}

func TestLoad_EmptyYAMLValueSetsNothing(t *testing.T) {
	defaults := func(change func(*emptyYAMLConfig)) emptyYAMLConfig {
		cfg := emptyYAMLConfig{
			Name:   "svc",
			Tags:   []string{"a", "b"},
			Labels: map[string]string{"team": "core"},
			Server: emptyYAMLServer{Host: "localhost", Port: 8080},
		}
		if change != nil {
			change(&cfg)
		}
		return cfg
	}
	server := emptyYAMLServer{Host: "localhost", Port: 8080}
	tests := []struct {
		name, body string
		want       emptyYAMLConfig
	}{
		{"keys at the root", "name:\ntags:\nlabels:\n", defaults(nil)},
		{"a section with every key commented out", "server:\n  # host: example.com\n  # port: 1\n", defaults(nil)},
		{"a key in a section", "server:\n  host: h\n  port:\n", defaults(func(c *emptyYAMLConfig) { c.Server.Host = "h" })},
		{"every key of a section", "server:\n  host:\n  port:\n", defaults(nil)},
		{"a key in a list element", "servers:\n  - host: h\n    port:\n", defaults(func(c *emptyYAMLConfig) {
			c.Servers = []emptyYAMLServer{{Host: "h", Port: 8080}}
		})},
		{"a key in a map entry", "named:\n  a:\n    port:\n", defaults(func(c *emptyYAMLConfig) {
			c.Named = map[string]*emptyYAMLServer{"a": &server}
		})},
		{"a map entry", "named:\n  a:\n  b: {}\n", defaults(func(c *emptyYAMLConfig) {
			c.Named = map[string]*emptyYAMLServer{"b": &server}
		})},
		{"flow style", "{name: , server: {host, port: 1}}\n", defaults(func(c *emptyYAMLConfig) { c.Server.Port = 1 })},
		{"an anchor and its alias", "x-name: &name\nname: *name\n", defaults(nil)},
		{"a key beside a merge", "x-server: &s\n  port: 1\nserver:\n  <<: *s\n  port:\n", defaults(func(c *emptyYAMLConfig) { c.Server.Port = 1 })},
		{"an empty document", "---\n", defaults(nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snap, err := loadYAMLFiles[emptyYAMLConfig](t, tt.body)
			require.NoError(t, err)
			assert.Equal(t, tt.want, *snap.Config)
		})
	}
}

// An empty value is in no report: it leaves a lower file's value in force,
// and one under a key no field reads is not unknown.
func TestLoad_EmptyYAMLValueIsNoInput(t *testing.T) {
	snap, err := loadYAMLFiles[emptyYAMLConfig](t, "name: low\nserver:\n  port: 1\n", "name:\nserver:\nnmae:\n")
	require.NoError(t, err)
	assert.Equal(t, "low", snap.Config.Name)
	assert.Equal(t, 1, snap.Config.Server.Port)
	assert.Empty(t, snap.Shadowed)
	assert.Equal(t, "a.yaml", filepath.Base(snap.Provenance["name"].Input.Name))
}

// A null the file writes clears what is beneath it, however it is spelled,
// and an empty list item holds its place as one.
func TestLoad_WrittenYAMLNullClears(t *testing.T) {
	for _, null := range []string{"null", "Null", "NULL", "~", "!!null"} {
		t.Run(null, func(t *testing.T) {
			snap, err := loadYAMLFiles[emptyYAMLConfig](t, "name: low\n", "name: "+null+"\ntags: "+null+"\nlabels: "+null+"\nnamed:\n  a: "+null+"\n")
			require.NoError(t, err)
			assert.Empty(t, snap.Config.Name)
			assert.Empty(t, snap.Config.Tags)
			assert.Empty(t, snap.Config.Labels)
			assert.Equal(t, map[string]*emptyYAMLServer{"a": nil}, snap.Config.Named)
		})
	}

	type list struct {
		Items []*int `config:"items"`
	}
	snap, err := loadYAMLFiles[list](t, "items:\n  -\n  - 2\n")
	require.NoError(t, err)
	require.Len(t, snap.Config.Items, 2)
	assert.Nil(t, snap.Config.Items[0])

	empty, err := loadYAMLFiles[emptyYAMLConfig](t, "name: \"\"\n")
	require.NoError(t, err)
	assert.Empty(t, empty.Config.Name, "quoted empty text is a value")
}

func TestLoad_EmptyYAMLValueIsStillParsed(t *testing.T) {
	tests := []struct {
		name, body string
		line       int
	}{
		{"set, then empty", "name: a\nname:\n", 2},
		{"empty, then set", "name:\nname: a\n", 2},
		{"empty twice", "name:\nname:\n", 2},
		{"a merge of nothing", "server:\n  <<:\n", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadYAMLFiles[emptyYAMLConfig](t, tt.body)
			require.ErrorIs(t, err, ErrFileParse)
			var parseErr *ParseError
			require.ErrorAs(t, err, &parseErr)
			assert.Equal(t, tt.line, parseErr.Line)
		})
	}
}
