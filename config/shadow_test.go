package config

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

func fileInput(path string) Source {
	in := Source{Kind: SourceFile, Name: path}
	return in
}

func envSource(name, prefix string) Source {
	source := Source{Kind: SourceEnv, Name: name, Prefix: prefix}
	return source
}

// A higher source that replaces a whole section with a value that is no
// map shadows every key a lower source set beneath it.
func TestShadow_SectionReplacedWhole(t *testing.T) {
	dir := t.TempDir()
	base, over := filepath.Join(dir, "base.yaml"), filepath.Join(dir, "over.yaml")
	configtest.WriteFile(t, base, "db:\n  host: a\n  port: 5432\n")
	configtest.WriteFile(t, over, "db: null\n")
	snap, err := LoadSnapshot[configtest.ShadowConfig](t.Context(), WithFiles(base, over))
	require.NoError(t, err)
	assert.Equal(t, []Shadow{
		{Key: "db.host", Source: fileInput(base), By: fileInput(over)},
		{Key: "db.port", Source: fileInput(base), By: fileInput(over)},
	}, snap.Shadowed)
}

func TestShadow_JSON(t *testing.T) {
	s := Shadow{Key: "log_level", Source: fileInput("/etc/app.yaml"), By: envSource("APP_LOG_LEVEL", "APP")}
	encoded, err := json.Marshal(s)
	require.NoError(t, err)
	assert.JSONEq(t, `{"key":"log_level","source":{"kind":"file","name":"/etc/app.yaml"},"by":{"kind":"environment","name":"APP_LOG_LEVEL","prefix":"APP"}}`, string(encoded))
	assert.Equal(t, "log_level (file /etc/app.yaml, kept by environment APP_LOG_LEVEL)", s.String())
}

// Equal values digest equally however they were built, through reflection
// or not; values that differ in type or content do not; the key keys the
// digest.
func TestDigest(t *testing.T) {
	key := []byte("digest key")
	digest := func(v any) [32]byte {
		digest := newEncoder(key).digest(v)
		return digest
	}
	n, m := 5, 5
	at := func(text string) time.Time {
		v, err := time.Parse(time.RFC3339, text)
		require.NoError(t, err)
		return v
	}
	cyclic := map[string]any{}
	cyclic["self"] = cyclic
	nested := map[string]any{"a": []any{"x", map[string]any{"b": 1}}}
	list := []any{"x", nil, 1.5}
	byInt := map[int]string{}
	byInt[2], byInt[1] = "b", "a"
	for _, tt := range []struct {
		name  string
		a, b  any
		equal bool
	}{
		{"fresh pointers", &n, &m, true},
		{"a pointer and its value", &n, 5, true},
		{"a map through a pointer", &nested, nested, true},
		{"a list through a pointer", &list, list, true},
		{"map order", map[string]any{"a": 1, "b": []any{"x"}}, map[string]any{"b": []any{"x"}, "a": 1}, true},
		{"non-string keys in any order", byInt, map[int]string{1: "a", 2: "b"}, true},
		{"lists of maps", []any{map[string]any{"a": 1}}, []any{map[string]any{"a": 1}}, true},
		{"instants", at("2026-01-02T03:04:05Z"), at("2026-01-02T03:04:05Z"), true},
		{"cycles", cyclic, cyclic, true},
		{"int and string", 1, "1", false},
		{"int and int64", 1, int64(1), false},
		{"a typed map and an untyped one", map[string]string{"a": "x"}, map[string]any{"a": "x"}, false},
		{"list boundaries", []any{"ab", "c"}, []any{"a", "bc"}, false},
		{"nil and empty string", nil, "", false},
		{"instants apart", at("2026-01-02T03:04:05Z"), at("2026-01-02T03:04:06Z"), false},
		{"nested values", map[string]any{"a": map[string]any{"b": 1}}, map[string]any{"a": map[string]any{"b": 2}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.equal, digest(tt.a) == digest(tt.b))
		})
	}
	assert.NotEqual(t, digest("v"), newEncoder([]byte("another key")).digest("v"))
}

// One encoder digests every input of a load: reusing its hash and buffers
// gives each value the digest a fresh encoder gives it, whatever it
// digested before.
func TestEncoder_ReuseMatchesFresh(t *testing.T) {
	key := []byte("digest key")
	cyclic := map[string]any{}
	cyclic["self"] = cyclic
	values := []any{
		"a",
		map[string]any{"b": map[string]any{"c": []any{1, "x"}}, "a": 2},
		cyclic,
		nil,
		3.5,
		[]any{map[string]any{"k": true}, map[string]any{"j": false}},
		map[int]string{2: "b", 1: "a"},
		&struct{ N int }{1},
		"a",
	}
	shared := newEncoder(key)
	for round := range 2 {
		for i, v := range values {
			assert.Equal(t, newEncoder(key).digest(v), shared.digest(v), "value %d, round %d", i, round)
		}
	}
	assert.Empty(t, shared.visiting)
	assert.Empty(t, shared.keys)
}

// An input a key edit set in a list element is named by its element's key.
func TestShadow_NamesTheListElementAnEntrySet(t *testing.T) {
	type cfg struct {
		Pool []configtest.EditServer `config:"pool"`
	}
	entries := WithBaseEntries(func(context.Context) (map[string]any, error) {
		stored := map[string]any{"pool[0].port": 7}
		return stored, nil
	})
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "pool: [{host: x}]\n")
	snap, err := LoadSnapshot[cfg](t.Context(),
		WithDefaults(map[string]any{"pool": []configtest.EditServer{{Host: "a", Port: 1}}}), entries, WithFile(file))
	require.NoError(t, err)
	assert.Equal(t, []Shadow{{Key: "pool[0].port", Source: Source{Kind: SourceBase, Name: "0"}, By: fileInput(file)}}, snap.Shadowed)
}
