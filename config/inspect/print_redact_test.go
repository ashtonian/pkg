package inspect

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/redact"
)

type redactInner struct {
	Value string `config:"value"`
}

type redactContainers struct {
	Block  redactInner            `config:"block" sensitive:"true"`
	Ptr    *redactInner           `config:"ptr" sensitive:"true"`
	Blocks []redactInner          `config:"blocks" sensitive:"true"`
	ByName map[string]redactInner `config:"by_name" sensitive:"true"`
	Plain  redactInner            `config:"plain"`
}

func newRedactContainers() redactContainers {
	containers := redactContainers{
		Block:  redactInner{Value: "SECRET_STRUCT"},
		Ptr:    &redactInner{Value: "SECRET_PTR"},
		Blocks: []redactInner{{Value: "SECRET_SLICE"}},
		ByName: map[string]redactInner{"a": {Value: "SECRET_MAP"}},
		Plain:  redactInner{Value: "visible"},
	}
	return containers
}

// Sensitive:"true" on a struct, slice or
// map field was only consulted at leaves, so the walker descended past it and
// printed the contents.
func TestRedaction_SensitiveContainerTag(t *testing.T) {
	cfg := newRedactContainers()

	m := RedactedMap(cfg)
	// A sensitive map or list is one value: its keys may be secrets.
	for _, key := range []string{"block.value", "ptr.value", "blocks", "by_name"} {
		if m[key] != redact.Placeholder {
			t.Errorf("RedactedMap[%s] = %v, want %s", key, m[key], redact.Placeholder)
		}
	}
	if m["plain.value"] != "visible" {
		t.Errorf("plain.value = %v, want visible: redaction must not spread to untagged siblings", m["plain.value"])
	}

	var buf bytes.Buffer
	err := PrintRedacted(cfg, WithWriter(&buf), WithFormat(FormatJSON))
	if err != nil {
		t.Fatalf("PrintRedacted: %v", err)
	}
	bufString := buf.String()
	if strings.Contains(bufString, "SECRET_") {
		t.Errorf("a secret reached PrintRedacted output:\n%s", buf.String())
	}
}

type redactLoop struct {
	Name     string      `config:"name"`
	Password string      `config:"password"`
	Next     *redactLoop `config:"next"`
}

func TestRedaction_PointerCycleTerminates(t *testing.T) {
	a := &redactLoop{Name: "a", Password: "SECRET_CYCLE"}
	a.Next = a

	m := RedactedMap(a)
	if m["next"] != redact.CyclePlaceholder {
		t.Errorf("next = %v, want %s", m["next"], redact.CyclePlaceholder)
	}
	if m["password"] != redact.Placeholder {
		t.Errorf("password = %v, want %s", m["password"], redact.Placeholder)
	}
}

func TestPrintRedacted_PointerLeafPrintsValue(t *testing.T) {
	port := 8443
	cfg := struct {
		Port  *int `config:"port"`
		Unset *int `config:"unset"`
	}{Port: &port}

	m := RedactedMap(cfg)
	if m["port"] != "8443" {
		t.Errorf("port = %v, want 8443 (the value, not the pointer)", m["port"])
	}
	if m["unset"] != "<nil>" {
		t.Errorf("unset = %v, want <nil>", m["unset"])
	}
}

type failingWriter struct{}

var errWriteFailed = errors.New("disk full")

func (failingWriter) Write([]byte) (int, error) { return 0, errWriteFailed }

// Every writer error was discarded, so a truncated
// export looked successful.
func TestPrintRedacted_ReturnsWriterError(t *testing.T) {
	cfg := struct {
		Host string `config:"host" desc:"server host"`
	}{Host: "h"}

	for _, format := range []string{FormatTable, FormatJSON, FormatYAML} {
		for _, desc := range []bool{false, true} {
			opts := []PrintOption{WithWriter(failingWriter{}), WithFormat(format)}
			if desc {
				opts = append(opts, WithIncludeDescriptions())
			}
			err := PrintRedacted(cfg, opts...)
			if !errors.Is(err, errWriteFailed) {
				t.Errorf("format %s, descriptions %v: err = %v, want the writer's error", format, desc, err)
			}
		}
	}
}

func TestPrintRedacted_UnknownFormat(t *testing.T) {
	var buf bytes.Buffer
	err := PrintRedacted(struct{}{}, WithWriter(&buf), WithFormat(FormatEnv))
	unexpected := err == nil || !strings.Contains(err.Error(), `"env"`)
	if unexpected {
		t.Errorf("err = %v, want an unknown-format error naming env", err)
	}
	bufLen := buf.Len()
	if bufLen != 0 {
		t.Errorf("wrote %q for an unknown format", buf.String())
	}
}

// A credential under a sensitive key
// of a dynamic map was printed, because only field names were judged and a
// map was printed whole.
func TestRedaction_DynamicMapKeys(t *testing.T) {
	cfg := struct {
		Settings map[string]any `config:"settings"`
	}{Settings: map[string]any{
		"password": "SECRET_TOP",
		"region":   "us",
		"nested":   map[string]any{"api_key": "SECRET_NESTED", "zone": "a"},
		"list":     []any{map[string]any{"token": "SECRET_LIST"}},
	}}

	m := RedactedMap(cfg)
	want := map[string]string{
		`settings["password"]`:       redact.Placeholder,
		`settings["region"]`:         "us",
		`settings["nested"].api_key`: redact.Placeholder,
		`settings["nested"].zone`:    "a",
		`settings["list"][0].token`:  redact.Placeholder,
	}
	for key, value := range want {
		if m[key] != value {
			t.Errorf("RedactedMap[%s] = %v, want %v", key, m[key], value)
		}
	}
	s := fmt.Sprint(m)
	if strings.Contains(s, "SECRET_") {
		t.Errorf("a secret survived redaction: %v", m)
	}
}

// keyPair decodes from text, so the printers show it whole; a field of it
// named like a credential keeps it out of every output.
type keyPair struct {
	Public  string
	Private string
}

func (k *keyPair) UnmarshalText(b []byte) error {
	k.Public, k.Private, _ = strings.Cut(string(b), ":")
	return nil
}

func TestRedaction_SelfDecodedStructHoldingACredential(t *testing.T) {
	type cfg struct {
		Signing keyPair   `config:"signing"`
		Rotated []keyPair `config:"rotated"`
		Empty   []keyPair `config:"empty"`
		Started time.Time `config:"started"`
		DSN     string    `config:"dsn"`
	}
	c := &cfg{
		Signing: keyPair{Public: "pub", Private: "SECRET_PRIVATE"},
		Rotated: []keyPair{{Public: "old", Private: "SECRET_ROTATED"}},
		DSN:     "postgres://u:SECRET_DSN@db/x",
	}
	m := RedactedMap(c)
	assert.Equal(t, redact.Placeholder, m["signing"])
	assert.Equal(t, redact.Placeholder, m["rotated"])
	assert.Equal(t, "[]", m["empty"])
	assert.Equal(t, redact.Placeholder, m["dsn"])
	assert.NotEqual(t, redact.Placeholder, m["started"], "a struct with no exported field that could hold a credential prints")

	var buf bytes.Buffer
	require.NoError(t, PrintRedacted(c, WithWriter(&buf), WithFormat(FormatJSON)))
	assert.NotContains(t, buf.String(), "SECRET_")
}
