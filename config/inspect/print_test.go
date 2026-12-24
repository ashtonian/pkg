package inspect

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

type SensitiveConfig struct {
	Host     string `config:"host" default:"localhost"`
	Password string `config:"password" sensitive:"true"`
	APIKey   string `config:"apikey"` // auto-detected sensitive (contains "key")
	Token    string `config:"token"`  // auto-detected sensitive
	Normal   string `config:"normal" default:"hello"`
}

func TestPrintRedacted_Table(t *testing.T) {
	cfg := &SensitiveConfig{
		Host:     "localhost",
		Password: "secret123",
		APIKey:   "key-abc",
		Token:    "tok-xyz",
		Normal:   "hello",
	}
	var buf bytes.Buffer
	err := PrintRedacted(cfg, WithWriter(&buf))
	if err != nil {
		t.Fatalf("PrintRedacted: %v", err)
	}
	output := buf.String()

	if !strings.Contains(output, "FIELD") {
		t.Error("table should contain header")
	}
	if !strings.Contains(output, "[REDACTED]") {
		t.Error("sensitive fields should be redacted")
	}
	if !strings.Contains(output, "localhost") {
		t.Error("normal values should appear")
	}
	if strings.Contains(output, "secret123") {
		t.Error("password should be redacted")
	}
}

func TestPrintRedacted_JSON(t *testing.T) {
	cfg := &SensitiveConfig{
		Host:     "localhost",
		Password: "secret123",
	}
	var buf bytes.Buffer
	err := PrintRedacted(cfg, WithFormat("json"), WithWriter(&buf))
	if err != nil {
		t.Fatalf("PrintRedacted: %v", err)
	}
	output := buf.String()

	if !strings.Contains(output, "[REDACTED]") {
		t.Error("JSON should redact sensitive fields")
	}
	if strings.Contains(output, "secret123") {
		t.Error("password should be redacted in JSON")
	}
}

func TestPrintRedacted_SortByName(t *testing.T) {
	cfg := &SensitiveConfig{
		Host:   "localhost",
		APIKey: "key",
		Normal: "hello",
	}
	var buf bytes.Buffer
	err := PrintRedacted(cfg, WithWriter(&buf), WithSortByName())
	if err != nil {
		t.Fatalf("PrintRedacted: %v", err)
	}
	output := buf.String()

	apikeyIdx := strings.Index(output, "apikey")
	hostIdx := strings.Index(output, "host")
	if apikeyIdx < 0 || hostIdx < 0 {
		t.Fatalf("expected both apikey and host in output:\n%s", output)
	}
	if apikeyIdx > hostIdx {
		t.Error("apikey should appear before host when sorted")
	}
}

func TestRedactedMap(t *testing.T) {
	cfg := &SensitiveConfig{
		Host:     "localhost",
		Password: "secret123",
		Normal:   "hello",
	}

	m := RedactedMap(cfg)
	if m["password"] != "[REDACTED]" {
		t.Errorf("password = %v, want [REDACTED]", m["password"])
	}
	if m["host"] != "localhost" {
		t.Errorf("host = %v, want localhost", m["host"])
	}
}

func TestRedactedMap_Slice(t *testing.T) {
	type cfg struct {
		Tags []string `config:"tags"`
		Name string   `config:"name"`
	}
	c := &cfg{Tags: []string{"a", "b"}, Name: "test"}
	m := RedactedMap(c)

	if m["name"] != "test" {
		t.Errorf("name = %v, want test", m["name"])
	}
	// Slice should be preserved as a value in the map.
	tags, ok := m["tags"]
	if !ok {
		t.Fatal("tags key missing from map")
	}
	tagsStr := fmt.Sprintf("%v", tags)
	if !strings.Contains(tagsStr, "a") || !strings.Contains(tagsStr, "b") {
		t.Errorf("tags = %v, want to contain a and b", tags)
	}
}

func TestRedactedMap_Map(t *testing.T) {
	type cfg struct {
		Labels map[string]string `config:"labels"`
	}
	c := &cfg{Labels: map[string]string{"env": "prod"}}
	m := RedactedMap(c)

	// Maps expand one entry per key, so a key can be judged sensitive.
	if m[`labels["env"]`] != "prod" {
		t.Errorf(`labels["env"] = %v, want prod (map = %v)`, m[`labels["env"]`], m)
	}
}

func TestPrintRedacted_SliceAndMap(t *testing.T) {
	type cfg struct {
		Tags   []string          `config:"tags"`
		Labels map[string]string `config:"labels"`
		Secret []string          `config:"secret_tokens" sensitive:"true"`
	}
	c := &cfg{
		Tags:   []string{"a", "b"},
		Labels: map[string]string{"k": "v"},
		Secret: []string{"tok1", "tok2"},
	}
	var buf bytes.Buffer
	err := PrintRedacted(c, WithWriter(&buf))
	if err != nil {
		t.Fatalf("PrintRedacted: %v", err)
	}
	output := buf.String()

	if !strings.Contains(output, "a") {
		t.Error("table should contain slice value 'a'")
	}
	if !strings.Contains(output, "[REDACTED]") {
		t.Error("sensitive slice should be redacted")
	}
	if strings.Contains(output, "tok1") {
		t.Error("sensitive slice values should be redacted")
	}
}

type DescConfig struct {
	Host   string `config:"host" default:"localhost" desc:"Server hostname"`
	Port   int    `config:"port" default:"8080" desc:"Server port" validate:"min=1,max=65535"`
	Debug  bool   `config:"debug" default:"false" desc:"Enable debug mode"`
	Secret string `config:"secret" sensitive:"true" desc:"API secret key"`
	NoDesc string `config:"nodesc" default:"val"`
}

func TestWithIncludeDescriptions_Table(t *testing.T) {
	cfg := &DescConfig{
		Host:  "localhost",
		Port:  8080,
		Debug: false,
	}
	var buf bytes.Buffer
	err := PrintRedacted(cfg, WithWriter(&buf), WithIncludeDescriptions())
	if err != nil {
		t.Fatalf("PrintRedacted: %v", err)
	}
	output := buf.String()

	if !strings.Contains(output, "DESCRIPTION") {
		t.Error("table with descriptions should contain DESCRIPTION header")
	}
	if !strings.Contains(output, "Server hostname") {
		t.Errorf("table should contain desc value 'Server hostname', got:\n%s", output)
	}
	if !strings.Contains(output, "Server port") {
		t.Errorf("table should contain desc value 'Server port', got:\n%s", output)
	}
	if !strings.Contains(output, "Enable debug mode") {
		t.Errorf("table should contain desc value 'Enable debug mode', got:\n%s", output)
	}
}

func TestWithIncludeDescriptions_JSON(t *testing.T) {
	cfg := &DescConfig{
		Host: "localhost",
		Port: 8080,
	}
	var buf bytes.Buffer
	err := PrintRedacted(cfg, WithFormat("json"), WithWriter(&buf), WithIncludeDescriptions())
	if err != nil {
		t.Fatalf("PrintRedacted: %v", err)
	}
	output := buf.String()

	if !strings.Contains(output, "Server hostname") {
		t.Errorf("JSON with descriptions should contain desc value, got:\n%s", output)
	}
	if !strings.Contains(output, "description") {
		t.Errorf("JSON with descriptions should contain 'description' key, got:\n%s", output)
	}
}

func TestWithIncludeDescriptions_NoDescFields(t *testing.T) {
	// Fields without desc:"" tag should show empty description.
	type NoDCfg struct {
		Name string `config:"name" default:"test"`
	}
	cfg := &NoDCfg{Name: "test"}
	var buf bytes.Buffer
	err := PrintRedacted(cfg, WithWriter(&buf), WithIncludeDescriptions())
	if err != nil {
		t.Fatalf("PrintRedacted: %v", err)
	}
	output := buf.String()

	if !strings.Contains(output, "DESCRIPTION") {
		t.Error("table with descriptions should still contain DESCRIPTION header")
	}
}

func TestWithoutIncludeDescriptions_Table(t *testing.T) {
	cfg := &DescConfig{
		Host: "localhost",
		Port: 8080,
	}
	var buf bytes.Buffer
	err := PrintRedacted(cfg, WithWriter(&buf))
	if err != nil {
		t.Fatalf("PrintRedacted: %v", err)
	}
	output := buf.String()

	if strings.Contains(output, "DESCRIPTION") {
		t.Error("table without WithIncludeDescriptions should not contain DESCRIPTION header")
	}
}
