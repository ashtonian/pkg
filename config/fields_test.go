package config

import (
	"errors"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

type fieldsInner struct {
	Host string `koanf:"host" default:"localhost"`
}

type fieldsEmbedded struct {
	Region string `koanf:"region" default:"us"`
}

type fieldsCfg struct {
	Name       string            `koanf:"name,omitempty" default:"svc"`
	Ignored    string            `koanf:"-" default:"must-not-load"`
	Rest       map[string]any    `koanf:",remain"`
	Untagged   int               `default:"3"`
	Inner      fieldsInner       `koanf:"inner"`
	InnerPtr   *fieldsInner      `koanf:"inner_ptr"`
	Squashed   fieldsEmbedded    `koanf:",squash"`
	Started    time.Time         `koanf:"started"`
	ListenAddr netip.Addr        `koanf:"listen_addr"`
	Timeout    time.Duration     `koanf:"timeout" default:"5s"`
	Tags       []string          `koanf:"tags"`
	Labels     map[string]string `koanf:"labels"`
	Any        any               `koanf:"any"`
}

func fieldPaths(fields []Field) []string {
	paths := make([]string, 0, len(fields))
	for _, f := range fields {
		paths = append(paths, f.Path)
	}
	return paths
}

func TestFields_KeyRules(t *testing.T) {
	got := fieldPaths(Fields[fieldsCfg]())
	want := []string{
		"name",           // tag options are not part of the name
		"untagged",       // lowercased field name
		"inner.host",     // nested struct
		"inner_ptr.host", // pointer to struct
		"region",         // squash merges into the parent
		"started",        // TextUnmarshaler struct is one leaf
		"listen_addr",    // ditto
		"timeout",
		"tags",
		"labels",
		"any",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Fields paths = %v\nwant           %v", got, want)
	}
}

// DefaultsFromTags turned koanf:"-" into
// an "ignored" key and loaded the field's default.
func TestDefaultsFromTags_SkipsIgnoredField(t *testing.T) {
	defaults := DefaultsFromTags[fieldsCfg]()
	want := map[string]any{
		"name":           "svc",
		"untagged":       "3",
		"inner.host":     "localhost",
		"inner_ptr.host": "localhost",
		"region":         "us",
		"timeout":        "5s",
	}
	if !reflect.DeepEqual(defaults, want) {
		t.Errorf("DefaultsFromTags = %v\nwant             %v", defaults, want)
	}

}

// A TextUnmarshaler struct is a leaf for env mapping as well, so a key with
// an underscore resolves exactly (listen_addr, not listen.addr).
func TestGetConfig_TextUnmarshalerLeafFromEnv(t *testing.T) {
	t.Setenv("FLD_LISTEN_ADDR", "10.0.0.7")
	cfg, err := Load[fieldsCfg](t.Context(), WithEnvPrefix("FLD"), WithSkipValidation())
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	got := cfg.ListenAddr.String()
	if got != "10.0.0.7" {
		t.Errorf("ListenAddr = %s, want 10.0.0.7", got)
	}
}

type fieldsNode struct {
	Name string      `koanf:"name" default:"root"`
	Next *fieldsNode `koanf:"next"`
}

// A recursive type overflowed the stack.
// The walk now stops at the recursion; the recursive part still decodes
// from a file.
func TestFields_RecursiveTypeTerminates(t *testing.T) {
	got := fieldPaths(Fields[fieldsNode]())
	if !slices.Equal(got, []string{"name"}) {
		t.Errorf("Fields = %v, want [name]", got)
	}

	path := configtest.WriteYAML(t, "name: a\nnext:\n  name: b\n")
	cfg, err := Load[fieldsNode](t.Context(), WithRequiredFile(path), WithSkipValidation())
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	if cfg.Next == nil || cfg.Next.Name != "b" {
		t.Errorf("Next = %+v, want the file's nested node", cfg.Next)
	}
}

// An interface T dereferenced a nil
// reflect.Type and panicked.
func TestFields_NonStructHasNoFields(t *testing.T) {
	got := Fields[any]()
	if len(got) != 0 {
		t.Errorf("Fields[any] = %v, want none", got)
	}
	got = Fields[int]()
	if len(got) != 0 {
		t.Errorf("Fields[int] = %v, want none", got)
	}
	defaultsFromTags := DefaultsFromTags[any]()
	if len(defaultsFromTags) != 0 {
		t.Errorf("DefaultsFromTags[any] = %v, want empty", defaultsFromTags)
	}
	paths := fieldPaths(Fields[*fieldsInner]())
	if !slices.Equal(paths, []string{"host"}) {
		t.Errorf("Fields[*fieldsInner] = %v, want [host]", paths)
	}
}

type envLimits struct {
	MaxPageSize     *int `koanf:"max_page_size"`
	DefaultPageSize int  `koanf:"default_page_size"`
	Enabled         bool `koanf:"enabled"`
}

type envMapCfg struct {
	Features map[string]envLimits `koanf:"features"`
	Labels   map[string]string    `koanf:"labels"`
}

// A map of structs has keys no schema names; its variables resolve by
// matching the element's field names, so a key with underscores (audit_logs)
// and a field with underscores (max_page_size) both survive.
func TestGetConfig_EnvIntoMapOfStructs(t *testing.T) {
	t.Setenv("MAPENV_FEATURES_AUDIT_LOGS_MAX_PAGE_SIZE", "500")
	t.Setenv("MAPENV_FEATURES_DEVICES_DEFAULT_PAGE_SIZE", "3")
	t.Setenv("MAPENV_FEATURES_DEVICES_ENABLED", "true")
	t.Setenv("MAPENV_LABELS_ENV", "prod")

	cfg, err := Load[envMapCfg](t.Context(), WithEnvPrefix("MAPENV"), WithSkipValidation())
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	audit := cfg.Features["audit_logs"]
	if audit.MaxPageSize == nil || *audit.MaxPageSize != 500 {
		t.Errorf("features[audit_logs].max_page_size = %v, want 500 (features = %+v)", audit.MaxPageSize, cfg.Features)
	}
	d := cfg.Features["devices"]
	if d.DefaultPageSize != 3 || !d.Enabled {
		t.Errorf("features[devices] = %+v, want default_page_size 3, enabled", d)
	}
	if cfg.Labels["env"] != "prod" {
		t.Errorf("labels = %v: a map of scalars takes the rest of the name as its key", cfg.Labels)
	}
}

// When one element field's name ends another's (size, max_page_size), a
// variable can name two different entries; it is refused, naming both,
// instead of setting the one a suffix rule happens to prefer.
func TestGetConfig_AmbiguousMapEnvIsRefused(t *testing.T) {
	type entry struct {
		Size        int `koanf:"size"`
		MaxPageSize int `koanf:"max_page_size"`
	}
	type cfg struct {
		Features map[string]entry `koanf:"features"`
	}
	t.Setenv("AMBIG_FEATURES_AUDIT_MAX_PAGE_SIZE", "7")
	t.Setenv("AMBIG_FEATURES_DEVICES_SIZE", "3") // one reading only
	_, err := Load[cfg](t.Context(), WithEnvPrefix("AMBIG"), WithSkipValidation())
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("GetConfig = %v, want ErrValidation for the ambiguous variable", err)
	}
	for _, want := range []string{"AMBIG_FEATURES_AUDIT_MAX_PAGE_SIZE", `features["audit"].max_page_size`, `features["audit_max_page"].size`} {
		msg := err.Error()
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
	msg := err.Error()
	if strings.Contains(msg, "DEVICES_SIZE") {
		t.Errorf("an unambiguous variable was reported: %v", err)
	}
}
