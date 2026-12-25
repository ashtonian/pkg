package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	err := configtest.ClearEnv("APP")
	if err != nil {
		fmt.Fprintln(os.Stderr, "clearing the environment:", err)
		os.Exit(1)
	}
	m.Run()
}

// mapPopulator returns a SecretPopulator that walks `secret:"key"` tags on
// target's exported fields and assigns string values from the supplied map.
// Mirrors a secret store's populate call for the subset of types the test
// suite exercises (string fields only).
func mapPopulator(secrets map[string]string) SecretPopulator {
	populator := func(_ context.Context, target any) error {
		v := reflect.ValueOf(target)
		kind := v.Kind()
		if kind != reflect.Pointer || v.IsNil() {
			err := fmt.Errorf("mapPopulator: target must be non-nil pointer to struct")
			return err
		}
		v = v.Elem()
		kind = v.Kind()
		if kind != reflect.Struct {
			err := fmt.Errorf("mapPopulator: target must point to struct")
			return err
		}
		t := v.Type()
		for i := range t.NumField() {
			tag := t.Field(i).Tag.Get("secret")
			if tag == "" || tag == "-" {
				continue
			}
			val, ok := secrets[tag]
			if !ok {
				err := fmt.Errorf("secret %q not found", tag)
				return err
			}
			f := v.Field(i)
			fKind := f.Kind()
			if fKind != reflect.String || !f.CanSet() {
				err := fmt.Errorf("mapPopulator: unsupported or unsettable field %s", t.Field(i).Name)
				return err
			}
			f.SetString(val)
		}
		return nil
	}
	return populator
}

// --- Test config structs ---

type BasicConfig struct {
	Host    string        `config:"host" default:"localhost"`
	Port    int           `config:"port" default:"8080"`
	Debug   bool          `config:"debug" default:"false"`
	Timeout time.Duration `config:"timeout" default:"30s"`
}

type NestedConfig struct {
	Server   ServerSubConfig   `config:"server"`
	Database DatabaseSubConfig `config:"database"`
}

type ServerSubConfig struct {
	Host string `config:"host" default:"0.0.0.0"`
	Port int    `config:"port" default:"8080"`
}

type DatabaseSubConfig struct {
	DSN      string `config:"dsn" validate:"required"`
	MaxConns int    `config:"maxconns" default:"25"`
}

type SecretConfig struct {
	DBPassword string `config:"dbpassword" secret:"db/password" sensitive:"true"`
	APIKey     string `config:"apikey" secret:"api/key"`
}

type ValidationConfig struct {
	Port    int    `config:"port" default:"8080" validate:"min=1,max=65535"`
	Workers int    `config:"workers" default:"4" validate:"min=1,max=100"`
	Email   string `config:"email" validate:"omitempty,email"`
}

type AllTypesConfig struct {
	Str     string        `config:"str" default:"hello"`
	Bool    bool          `config:"bool" default:"true"`
	Int     int           `config:"int" default:"42"`
	Float64 float64       `config:"float64" default:"2.5"`
	Dur     time.Duration `config:"dur" default:"5s"`
}

type IgnoredFieldConfig struct {
	Host    string `config:"host" default:"localhost"`
	Ignored string `config:"-"`
}

type RequiredFieldConfig struct {
	Name string `config:"name" validate:"required"`
	Port int    `config:"port" default:"8080"`
}

type FlagConfig struct {
	Host string `config:"host" default:"localhost" flag:"host"`
	Port int    `config:"port" default:"8080" flag:"port"`
	DB   FlagDB `config:"db"`
}

type FlagDB struct {
	Host string `config:"host" default:"localhost" flag:"db-host"`
	Port int    `config:"port" default:"5432" flag:"db-port"`
}

// --- DefaultsFromTags Tests ---

func TestDefaultsFromTags_Basic(t *testing.T) {
	defaults := DefaultsFromTags[BasicConfig]()

	if defaults["host"] != "localhost" {
		t.Errorf("host = %v, want localhost", defaults["host"])
	}
	if defaults["port"] != "8080" {
		t.Errorf("port = %v, want 8080", defaults["port"])
	}
	if defaults["debug"] != "false" {
		t.Errorf("debug = %v, want false", defaults["debug"])
	}
	if defaults["timeout"] != "30s" {
		t.Errorf("timeout = %v, want 30s", defaults["timeout"])
	}
}

func TestDefaultsFromTags_Nested(t *testing.T) {
	type Inner struct {
		Val string `config:"val" default:"inner-default"`
	}
	type Outer struct {
		Name  string `config:"name" default:"outer-name"`
		Inner Inner  `config:"inner"`
	}

	defaults := DefaultsFromTags[Outer]()

	if defaults["name"] != "outer-name" {
		t.Errorf("name = %v, want outer-name", defaults["name"])
	}
	if defaults["inner.val"] != "inner-default" {
		t.Errorf("inner.val = %v, want inner-default", defaults["inner.val"])
	}
}

func TestDefaultsFromTags_NoDefaults(t *testing.T) {
	type NoDefaults struct {
		Name string `config:"name"`
	}
	defaults := DefaultsFromTags[NoDefaults]()
	if len(defaults) != 0 {
		t.Errorf("expected empty map, got %v", defaults)
	}
}

func TestDefaultsFromTags_NonStruct(t *testing.T) {
	defaults := DefaultsFromTags[string]()
	if len(defaults) != 0 {
		t.Errorf("expected empty map for non-struct, got %v", defaults)
	}
}

func TestDefaultsFromTags_IgnoredField(t *testing.T) {
	defaults := DefaultsFromTags[IgnoredFieldConfig]()
	_, ok := defaults["-"]
	if ok {
		t.Error("ignored field should not appear in defaults")
	}
	if defaults["host"] != "localhost" {
		t.Errorf("host = %v, want localhost", defaults["host"])
	}
}

// --- GetConfig Tests ---

func TestGetConfig_Defaults(t *testing.T) {
	cfg, err := Load[BasicConfig](t.Context(), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "localhost" {
		t.Errorf("Host = %q, want %q", cfg.Host, "localhost")
	}
	if cfg.Port != 8080 {
		t.Errorf("Port = %d, want %d", cfg.Port, 8080)
	}
	if cfg.Debug != false {
		t.Errorf("Debug = %v, want false", cfg.Debug)
	}
	if cfg.Timeout != 30*time.Second {
		t.Errorf("Timeout = %v, want 30s", cfg.Timeout)
	}
}

func TestGetConfig_AllTypes(t *testing.T) {
	cfg, err := Load[AllTypesConfig](t.Context(), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Str != "hello" {
		t.Errorf("Str = %q, want %q", cfg.Str, "hello")
	}
	if cfg.Bool != true {
		t.Errorf("Bool = %v, want true", cfg.Bool)
	}
	if cfg.Int != 42 {
		t.Errorf("Int = %d, want 42", cfg.Int)
	}
	if cfg.Float64 != 2.5 {
		t.Errorf("Float64 = %f, want 2.5", cfg.Float64)
	}
	if cfg.Dur != 5*time.Second {
		t.Errorf("Dur = %v, want 5s", cfg.Dur)
	}
}

func TestGetConfig_EnvVars(t *testing.T) {
	t.Setenv("APP_HOST", "api.example.com")
	t.Setenv("APP_PORT", "9000")
	t.Setenv("APP_DEBUG", "true")
	t.Setenv("APP_TIMEOUT", "10s")

	cfg, err := Load[BasicConfig](t.Context(),
		WithEnvPrefix("APP"),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "api.example.com" {
		t.Errorf("Host = %q, want %q", cfg.Host, "api.example.com")
	}
	if cfg.Port != 9000 {
		t.Errorf("Port = %d, want %d", cfg.Port, 9000)
	}
	if cfg.Debug != true {
		t.Errorf("Debug = %v, want true", cfg.Debug)
	}
	if cfg.Timeout != 10*time.Second {
		t.Errorf("Timeout = %v, want 10s", cfg.Timeout)
	}
}

func TestGetConfig_EnvOverridesFile(t *testing.T) {
	yamlContent := "host: from-file\nport: 3000\n"
	path := configtest.WriteYAML(t, yamlContent)

	t.Setenv("TEST_HOST", "from-env")

	cfg, err := Load[BasicConfig](t.Context(),
		WithFile(path),
		WithEnvPrefix("TEST"),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "from-env" {
		t.Errorf("Host = %q, want %q (env should override file)", cfg.Host, "from-env")
	}
	if cfg.Port != 3000 {
		t.Errorf("Port = %d, want %d (from file)", cfg.Port, 3000)
	}
}

func TestGetConfig_FileOverridesDefault(t *testing.T) {
	yamlContent := "host: from-file\nport: 3000\n"
	path := configtest.WriteYAML(t, yamlContent)

	cfg, err := Load[BasicConfig](t.Context(),
		WithFile(path),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "from-file" {
		t.Errorf("Host = %q, want %q", cfg.Host, "from-file")
	}
	if cfg.Port != 3000 {
		t.Errorf("Port = %d, want %d", cfg.Port, 3000)
	}
}

// --- Nested Config Tests ---

func TestGetConfig_NestedStruct(t *testing.T) {
	yamlContent := `server:
  host: 10.0.0.1
  port: 9090
database:
  dsn: postgres://localhost/test
  maxconns: 50
`
	path := configtest.WriteYAML(t, yamlContent)

	cfg, err := Load[NestedConfig](t.Context(),
		WithFile(path),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.Host != "10.0.0.1" {
		t.Errorf("Server.Host = %q, want %q", cfg.Server.Host, "10.0.0.1")
	}
	if cfg.Server.Port != 9090 {
		t.Errorf("Server.Port = %d, want %d", cfg.Server.Port, 9090)
	}
	if cfg.Database.DSN != "postgres://localhost/test" {
		t.Errorf("Database.DSN = %q, want %q", cfg.Database.DSN, "postgres://localhost/test")
	}
	if cfg.Database.MaxConns != 50 {
		t.Errorf("Database.MaxConns = %d, want %d", cfg.Database.MaxConns, 50)
	}
}

func TestGetConfig_NestedWithEnvPrefix(t *testing.T) {
	t.Setenv("APP_SERVER_HOST", "10.0.0.1")
	t.Setenv("APP_SERVER_PORT", "9090")
	t.Setenv("APP_DATABASE_DSN", "postgres://localhost/test")

	cfg, err := Load[NestedConfig](t.Context(),
		WithEnvPrefix("APP"),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.Host != "10.0.0.1" {
		t.Errorf("Server.Host = %q, want %q", cfg.Server.Host, "10.0.0.1")
	}
	if cfg.Database.DSN != "postgres://localhost/test" {
		t.Errorf("Database.DSN = %q, want %q", cfg.Database.DSN, "postgres://localhost/test")
	}
}

// --- Secret Provider Tests ---

func TestGetConfig_SecretPopulator(t *testing.T) {
	populator := mapPopulator(map[string]string{
		"db/password": "supersecret",
		"api/key":     "key-123",
	})

	cfg, err := Load[SecretConfig](t.Context(),
		WithSecretPopulator(populator),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.DBPassword != "supersecret" {
		t.Errorf("DBPassword = %q, want %q", cfg.DBPassword, "supersecret")
	}
	if cfg.APIKey != "key-123" {
		t.Errorf("APIKey = %q, want %q", cfg.APIKey, "key-123")
	}
}

func TestGetConfig_SecretPopulator_Error(t *testing.T) {
	populator := mapPopulator(map[string]string{})

	_, err := Load[SecretConfig](t.Context(),
		WithSecretPopulator(populator),
		WithSkipValidation(),
	)
	if err == nil {
		t.Fatal("expected error for missing secret")
	}
	if !errors.Is(err, ErrSecretProvider) {
		t.Errorf("expected ErrSecretProvider, got: %v", err)
	}
}

// --- Validation Tests ---

func TestGetConfig_Validation_Pass(t *testing.T) {
	cfg, err := Load[ValidationConfig](t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Port != 8080 {
		t.Errorf("Port = %d, want 8080", cfg.Port)
	}
}

func TestGetConfig_Validation_Fail(t *testing.T) {
	t.Setenv("APP_PORT", "0")

	_, err := Load[ValidationConfig](t.Context(), WithEnvPrefix("APP"))
	if err == nil {
		t.Fatal("expected validation error for Port=0")
	}
	if !errors.Is(err, ErrValidation) {
		t.Errorf("expected ErrValidation, got: %v", err)
	}
}

func TestGetConfig_Validation_Required(t *testing.T) {
	_, err := Load[RequiredFieldConfig](t.Context())
	if err == nil {
		t.Fatal("expected validation error for missing required field")
	}
	if !errors.Is(err, ErrValidation) {
		t.Errorf("expected ErrValidation, got: %v", err)
	}
}

func TestGetConfig_Validation_Required_Set(t *testing.T) {
	t.Setenv("APP_NAME", "test-app")

	cfg, err := Load[RequiredFieldConfig](t.Context(), WithEnvPrefix("APP"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Name != "test-app" {
		t.Errorf("Name = %q, want %q", cfg.Name, "test-app")
	}
}

func TestGetConfig_Validation_Skip(t *testing.T) {
	t.Setenv("APP_PORT", "0")

	cfg, err := Load[ValidationConfig](t.Context(),
		WithEnvPrefix("APP"),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Port != 0 {
		t.Errorf("Port = %d, want 0", cfg.Port)
	}
}

// --- File Source Tests ---

func TestGetConfig_YAMLFile(t *testing.T) {
	yamlContent := "host: yaml-host\nport: 7777\ndebug: true\ntimeout: 15s\n"
	path := configtest.WriteYAML(t, yamlContent)

	cfg, err := Load[BasicConfig](t.Context(),
		WithFile(path),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "yaml-host" {
		t.Errorf("Host = %q, want %q", cfg.Host, "yaml-host")
	}
	if cfg.Port != 7777 {
		t.Errorf("Port = %d, want %d", cfg.Port, 7777)
	}
	if cfg.Debug != true {
		t.Errorf("Debug = %v, want true", cfg.Debug)
	}
	if cfg.Timeout != 15*time.Second {
		t.Errorf("Timeout = %v, want 15s", cfg.Timeout)
	}
}

func TestGetConfig_YAMLFile_NestedStruct(t *testing.T) {
	yamlContent := `server:
  host: yaml-server
  port: 3000
database:
  dsn: postgres://yaml/db
  maxconns: 10
`
	path := configtest.WriteYAML(t, yamlContent)

	cfg, err := Load[NestedConfig](t.Context(),
		WithFile(path),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.Host != "yaml-server" {
		t.Errorf("Server.Host = %q, want %q", cfg.Server.Host, "yaml-server")
	}
	if cfg.Server.Port != 3000 {
		t.Errorf("Server.Port = %d, want %d", cfg.Server.Port, 3000)
	}
	if cfg.Database.DSN != "postgres://yaml/db" {
		t.Errorf("Database.DSN = %q, want %q", cfg.Database.DSN, "postgres://yaml/db")
	}
	if cfg.Database.MaxConns != 10 {
		t.Errorf("Database.MaxConns = %d, want %d", cfg.Database.MaxConns, 10)
	}
}

func TestGetConfig_MissingOptionalFile(t *testing.T) {
	cfg, err := Load[BasicConfig](t.Context(),
		WithFile("/nonexistent/config.yaml"),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("optional missing file should not error: %v", err)
	}
	if cfg.Host != "localhost" {
		t.Errorf("Host = %q, want default %q", cfg.Host, "localhost")
	}
}

func TestGetConfig_MissingRequiredFile(t *testing.T) {
	_, err := Load[BasicConfig](t.Context(),
		WithRequiredFile("/nonexistent/config.yaml"),
		WithSkipValidation(),
	)
	if err == nil {
		t.Fatal("expected error for missing required file")
	}
	if !errors.Is(err, ErrFileRead) {
		t.Errorf("expected ErrFileRead, got: %v", err)
	}
}

func TestGetConfig_MultipleFiles_MergedLeftToRight(t *testing.T) {
	base := configtest.WriteYAML(t, "host: base-host\nport: 1111\n")
	override := configtest.WriteYAML(t, "port: 2222\n")

	cfg, err := Load[BasicConfig](t.Context(),
		WithFiles(base, override),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "base-host" {
		t.Errorf("Host = %q, want %q (from base)", cfg.Host, "base-host")
	}
	if cfg.Port != 2222 {
		t.Errorf("Port = %d, want %d (from override)", cfg.Port, 2222)
	}
}

func TestGetConfig_MustConfigFiles(t *testing.T) {
	f := configtest.WriteYAML(t, "host: ok\n")
	_, err := Load[BasicConfig](t.Context(),
		WithRequiredFiles(f, "/nonexistent/config.yaml"),
		WithSkipValidation(),
	)
	if err == nil {
		t.Fatal("expected error for missing required file")
	}
	if !errors.Is(err, ErrFileRead) {
		t.Errorf("expected ErrFileRead, got: %v", err)
	}
}

// --- Ignored Field Tests ---

func TestGetConfig_IgnoredField(t *testing.T) {
	cfg, err := Load[IgnoredFieldConfig](t.Context(), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "localhost" {
		t.Errorf("Host = %q, want %q", cfg.Host, "localhost")
	}
	if cfg.Ignored != "" {
		t.Errorf("Ignored = %q, want empty", cfg.Ignored)
	}
}

// --- Programmatic Defaults Tests ---

func TestGetConfig_ProgrammaticDefaults(t *testing.T) {
	cfg, err := Load[BasicConfig](t.Context(),
		WithDefaults(map[string]any{
			"host": "prog-host",
			"port": 5555,
		}),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "prog-host" {
		t.Errorf("Host = %q, want %q", cfg.Host, "prog-host")
	}
	if cfg.Port != 5555 {
		t.Errorf("Port = %d, want %d", cfg.Port, 5555)
	}
}

func TestGetConfig_ProgrammaticDefaults_FileOverrides(t *testing.T) {
	path := configtest.WriteYAML(t, "host: from-file\n")

	cfg, err := Load[BasicConfig](t.Context(),
		WithDefaults(map[string]any{
			"host": "prog-host",
			"port": 5555,
		}),
		WithFile(path),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "from-file" {
		t.Errorf("Host = %q, want %q (file should override programmatic default)", cfg.Host, "from-file")
	}
	if cfg.Port != 5555 {
		t.Errorf("Port = %d, want %d (from programmatic default)", cfg.Port, 5555)
	}
}

// --- Precedence Integration Tests ---

func TestGetConfig_FullPrecedence(t *testing.T) {
	path := configtest.WriteYAML(t, "host: file-host\n")
	t.Setenv("TEST_HOST", "env-host")

	cfg, err := Load[BasicConfig](t.Context(),
		WithFile(path),
		WithEnvPrefix("TEST"),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "env-host" {
		t.Errorf("Host = %q, want %q (env should win over file and default)", cfg.Host, "env-host")
	}
}

func TestGetConfig_Precedence_ProgrammaticOverStructDefault(t *testing.T) {
	cfg, err := Load[BasicConfig](t.Context(),
		WithDefaults(map[string]any{
			"host": "prog-host",
		}),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "prog-host" {
		t.Errorf("Host = %q, want %q", cfg.Host, "prog-host")
	}
}

func TestGetConfig_Precedence_ProviderOverEnv(t *testing.T) {
	t.Setenv("TEST_HOST", "env-host")

	extraProvider := configtest.MapSource{
		"host": "provider-host",
	}

	cfg, err := Load[BasicConfig](t.Context(),
		WithEnvPrefix("TEST"),
		WithOverrideProvider(extraProvider, nil),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "provider-host" {
		t.Errorf("Host = %q, want %q (extra provider should win over env)", cfg.Host, "provider-host")
	}
}

// --- WithProvider Tests ---

func TestGetConfig_WithProvider(t *testing.T) {
	p := configtest.MapSource{
		"host": "from-provider",
	}

	cfg, err := Load[BasicConfig](t.Context(),
		WithOverrideProvider(p, nil),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "from-provider" {
		t.Errorf("Host = %q, want %q", cfg.Host, "from-provider")
	}
}

func TestGetConfig_MultipleProviders(t *testing.T) {
	p1 := configtest.MapSource{
		"host": "from-p1",
		"port": 1111,
	}
	p2 := configtest.MapSource{
		"port": 2222,
	}

	cfg, err := Load[BasicConfig](t.Context(),
		WithOverrideProvider(p1, nil),
		WithOverrideProvider(p2, nil),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Host != "from-p1" {
		t.Errorf("Host = %q, want %q", cfg.Host, "from-p1")
	}
	if cfg.Port != 2222 {
		t.Errorf("Port = %d, want %d (p2 should override p1)", cfg.Port, 2222)
	}
}

// --- Custom Validator Tests ---

func TestGetConfig_CustomValidator(t *testing.T) {
	cfg, err := Load[ValidationConfig](t.Context(),
		WithValidator(nil), // nil falls back to default
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Port != 8080 {
		t.Errorf("Port = %d, want 8080", cfg.Port)
	}
}

// --- Complex Type Tests: Slices ---

func TestGetConfig_YAMLArray(t *testing.T) {
	yamlContent := "tags:\n  - a\n  - b\n  - c\n"
	path := configtest.WriteYAML(t, yamlContent)

	type cfg struct {
		Tags []string `config:"tags"`
	}

	c, err := Load[cfg](t.Context(), WithFile(path), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(c.Tags) != 3 {
		t.Fatalf("Tags length = %d, want 3", len(c.Tags))
	}
	want := []string{"a", "b", "c"}
	for i, w := range want {
		if c.Tags[i] != w {
			t.Errorf("Tags[%d] = %q, want %q", i, c.Tags[i], w)
		}
	}
}

func TestGetConfig_SliceFromEnvVar(t *testing.T) {
	t.Setenv("APP_TAGS", "x,y,z")

	type cfg struct {
		Tags []string `config:"tags"`
	}

	c, err := Load[cfg](t.Context(), WithEnvPrefix("APP"), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(c.Tags) != 3 {
		t.Fatalf("Tags length = %d, want 3", len(c.Tags))
	}
	for i, want := range []string{"x", "y", "z"} {
		if c.Tags[i] != want {
			t.Errorf("Tags[%d] = %q, want %q", i, c.Tags[i], want)
		}
	}
}

func TestGetConfig_SliceFromDefault(t *testing.T) {
	type cfg struct {
		Tags []string `config:"tags" default:"a,b,c"`
	}

	c, err := Load[cfg](t.Context(), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(c.Tags) != 3 {
		t.Fatalf("Tags length = %d, want 3", len(c.Tags))
	}
	for i, want := range []string{"a", "b", "c"} {
		if c.Tags[i] != want {
			t.Errorf("Tags[%d] = %q, want %q", i, c.Tags[i], want)
		}
	}
}

func TestGetConfig_SliceEnvOverridesDefault(t *testing.T) {
	t.Setenv("APP_TAGS", "x,y")

	type cfg struct {
		Tags []string `config:"tags" default:"a,b,c"`
	}

	c, err := Load[cfg](t.Context(), WithEnvPrefix("APP"), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(c.Tags) != 2 {
		t.Fatalf("Tags length = %d, want 2", len(c.Tags))
	}
	for i, want := range []string{"x", "y"} {
		if c.Tags[i] != want {
			t.Errorf("Tags[%d] = %q, want %q", i, c.Tags[i], want)
		}
	}
}

func TestGetConfig_IntSlice(t *testing.T) {
	yamlContent := "ports:\n  - 8080\n  - 9090\n"
	path := configtest.WriteYAML(t, yamlContent)

	type cfg struct {
		Ports []int `config:"ports"`
	}

	c, err := Load[cfg](t.Context(), WithFile(path), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(c.Ports) != 2 {
		t.Fatalf("Ports length = %d, want 2", len(c.Ports))
	}
	if c.Ports[0] != 8080 || c.Ports[1] != 9090 {
		t.Errorf("Ports = %v, want [8080 9090]", c.Ports)
	}
}

func TestGetConfig_SliceOfStructs(t *testing.T) {
	yamlContent := "servers:\n  - host: a.com\n    port: 1\n  - host: b.com\n    port: 2\n"
	path := configtest.WriteYAML(t, yamlContent)

	type server struct {
		Host string `config:"host"`
		Port int    `config:"port"`
	}
	type cfg struct {
		Servers []server `config:"servers"`
	}

	c, err := Load[cfg](t.Context(), WithFile(path), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(c.Servers) != 2 {
		t.Fatalf("Servers length = %d, want 2", len(c.Servers))
	}
	if c.Servers[0].Host != "a.com" || c.Servers[0].Port != 1 {
		t.Errorf("Servers[0] = %+v, want {a.com 1}", c.Servers[0])
	}
	if c.Servers[1].Host != "b.com" || c.Servers[1].Port != 2 {
		t.Errorf("Servers[1] = %+v, want {b.com 2}", c.Servers[1])
	}
}

// --- Complex Type Tests: Maps ---

func TestGetConfig_YAMLMap(t *testing.T) {
	yamlContent := "labels:\n  env: prod\n  region: us\n"
	path := configtest.WriteYAML(t, yamlContent)

	type cfg struct {
		Labels map[string]string `config:"labels"`
	}

	c, err := Load[cfg](t.Context(), WithFile(path), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(c.Labels) != 2 {
		t.Fatalf("Labels length = %d, want 2", len(c.Labels))
	}
	if c.Labels["env"] != "prod" {
		t.Errorf("Labels[env] = %q, want prod", c.Labels["env"])
	}
	if c.Labels["region"] != "us" {
		t.Errorf("Labels[region] = %q, want us", c.Labels["region"])
	}
}

func TestGetConfig_MapFromEnvVar(t *testing.T) {
	// APP_LABELS_ENV sets the entry env of the map: the key labels.env.
	t.Setenv("APP_LABELS_ENV", "prod")
	t.Setenv("APP_LABELS_REGION", "eu")

	type cfg struct {
		Labels map[string]string `config:"labels"`
	}

	c, err := Load[cfg](t.Context(), WithEnvPrefix("APP"), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(c.Labels) != 2 {
		t.Fatalf("Labels length = %d, want 2", len(c.Labels))
	}
	if c.Labels["env"] != "prod" {
		t.Errorf("Labels[env] = %q, want prod", c.Labels["env"])
	}
	if c.Labels["region"] != "eu" {
		t.Errorf("Labels[region] = %q, want eu", c.Labels["region"])
	}
}

func TestGetConfig_MapOfSlices(t *testing.T) {
	yamlContent := "routes:\n  api:\n    - /v1\n    - /v2\n  admin:\n    - /dashboard\n"
	path := configtest.WriteYAML(t, yamlContent)

	type cfg struct {
		Routes map[string][]string `config:"routes"`
	}

	c, err := Load[cfg](t.Context(), WithFile(path), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(c.Routes) != 2 {
		t.Fatalf("Routes length = %d, want 2", len(c.Routes))
	}
	if len(c.Routes["api"]) != 2 {
		t.Errorf("Routes[api] length = %d, want 2", len(c.Routes["api"]))
	}
	if len(c.Routes["admin"]) != 1 {
		t.Errorf("Routes[admin] length = %d, want 1", len(c.Routes["admin"]))
	}
}

func TestGetConfig_MapFromProgrammaticDefaults(t *testing.T) {
	type cfg struct {
		Labels map[string]string `config:"labels"`
	}

	c, err := Load[cfg](t.Context(),
		WithDefaults(map[string]any{
			"labels": map[string]any{
				"env":    "dev",
				"region": "local",
			},
		}),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Labels["env"] != "dev" {
		t.Errorf("Labels[env] = %q, want dev", c.Labels["env"])
	}
	if c.Labels["region"] != "local" {
		t.Errorf("Labels[region] = %q, want local", c.Labels["region"])
	}
}

// --- Complex Type Tests: Pointers ---

func TestGetConfig_PointerFields(t *testing.T) {
	yamlContent := "name: hello\ncount: 42\n"
	path := configtest.WriteYAML(t, yamlContent)

	type cfg struct {
		Name  *string `config:"name"`
		Count *int    `config:"count"`
		Opt   *string `config:"opt"` // not set
	}

	c, err := Load[cfg](t.Context(), WithFile(path), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Name == nil || *c.Name != "hello" {
		t.Errorf("Name = %v, want *hello", c.Name)
	}
	if c.Count == nil || *c.Count != 42 {
		t.Errorf("Count = %v, want *42", c.Count)
	}
	if c.Opt != nil {
		t.Errorf("Opt = %v, want nil", c.Opt)
	}
}

func TestGetConfig_PointerFieldsFromEnv(t *testing.T) {
	t.Setenv("APP_NAME", "from-env")
	t.Setenv("APP_COUNT", "99")

	type cfg struct {
		Name  *string `config:"name"`
		Count *int    `config:"count"`
		Opt   *string `config:"opt"`
	}

	c, err := Load[cfg](t.Context(), WithEnvPrefix("APP"), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Name == nil || *c.Name != "from-env" {
		t.Errorf("Name = %v, want *from-env", c.Name)
	}
	if c.Count == nil || *c.Count != 99 {
		t.Errorf("Count = %v, want *99", c.Count)
	}
	if c.Opt != nil {
		t.Errorf("Opt = %v, want nil", c.Opt)
	}
}

func TestGetConfig_PointerToStruct(t *testing.T) {
	yamlContent := "db:\n  host: dbhost\n  port: 5432\n"
	path := configtest.WriteYAML(t, yamlContent)

	type dbCfg struct {
		Host string `config:"host"`
		Port int    `config:"port"`
	}
	type cfg struct {
		DB    *dbCfg `config:"db"`
		Cache *dbCfg `config:"cache"` // not set
	}

	c, err := Load[cfg](t.Context(), WithFile(path), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.DB == nil {
		t.Fatal("DB should not be nil")
	}
	if c.DB.Host != "dbhost" || c.DB.Port != 5432 {
		t.Errorf("DB = %+v, want {Host:dbhost Port:5432}", c.DB)
	}
}

func TestGetConfig_PointerToStructWithDefaults(t *testing.T) {
	type inner struct {
		Host string `config:"host" default:"defaulthost"`
		Port int    `config:"port" default:"3000"`
	}
	type cfg struct {
		Server *inner `config:"server"`
	}

	c, err := Load[cfg](t.Context(), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Pointer struct should be populated from defaults.
	if c.Server == nil {
		t.Fatal("Server should not be nil when defaults exist")
	}
	if c.Server.Host != "defaulthost" {
		t.Errorf("Server.Host = %q, want defaulthost", c.Server.Host)
	}
	if c.Server.Port != 3000 {
		t.Errorf("Server.Port = %d, want 3000", c.Server.Port)
	}
}

// --- Complex Type Tests: Mixed ---

func TestGetConfig_ComplexNestedConfig(t *testing.T) {
	yamlContent := `
app:
  name: myapp
  debug: true
  tags:
    - web
    - api
  labels:
    env: staging
    team: platform
  servers:
    - host: primary.com
      port: 443
    - host: backup.com
      port: 8443
`
	path := configtest.WriteYAML(t, yamlContent)

	type server struct {
		Host string `config:"host"`
		Port int    `config:"port"`
	}
	type appCfg struct {
		Name    string            `config:"name"`
		Debug   bool              `config:"debug"`
		Tags    []string          `config:"tags"`
		Labels  map[string]string `config:"labels"`
		Servers []server          `config:"servers"`
	}
	type cfg struct {
		App appCfg `config:"app"`
	}

	c, err := Load[cfg](t.Context(), WithFile(path), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.App.Name != "myapp" {
		t.Errorf("App.Name = %q, want myapp", c.App.Name)
	}
	if !c.App.Debug {
		t.Error("App.Debug = false, want true")
	}
	if len(c.App.Tags) != 2 {
		t.Fatalf("App.Tags length = %d, want 2", len(c.App.Tags))
	}
	if c.App.Tags[0] != "web" || c.App.Tags[1] != "api" {
		t.Errorf("App.Tags = %v, want [web api]", c.App.Tags)
	}
	if c.App.Labels["env"] != "staging" {
		t.Errorf("App.Labels[env] = %q, want staging", c.App.Labels["env"])
	}
	if len(c.App.Servers) != 2 {
		t.Fatalf("App.Servers length = %d, want 2", len(c.App.Servers))
	}
	if c.App.Servers[0].Host != "primary.com" {
		t.Errorf("App.Servers[0].Host = %q, want primary.com", c.App.Servers[0].Host)
	}
}

// --- Nested Struct Env Var Tests ---

func TestGetConfig_NestedEnvWithUnderscoreInTag(t *testing.T) {
	t.Setenv("APP_DB_HOST", "localhost")
	t.Setenv("APP_DB_MAX_CONNS", "50")
	t.Setenv("APP_DB_IDLE_TIMEOUT", "30s")

	type dbCfg struct {
		Host        string        `config:"host"`
		MaxConns    int           `config:"max_conns"`
		IdleTimeout time.Duration `config:"idle_timeout"`
	}
	type cfg struct {
		DB dbCfg `config:"db"`
	}

	c, err := Load[cfg](t.Context(), WithEnvPrefix("APP"), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.DB.Host != "localhost" {
		t.Errorf("DB.Host = %q, want localhost", c.DB.Host)
	}
	if c.DB.MaxConns != 50 {
		t.Errorf("DB.MaxConns = %d, want 50", c.DB.MaxConns)
	}
	if c.DB.IdleTimeout != 30*time.Second {
		t.Errorf("DB.IdleTimeout = %v, want 30s", c.DB.IdleTimeout)
	}
}

func TestGetConfig_DeepNestedEnvWithUnderscores(t *testing.T) {
	t.Setenv("APP_SERVER_TLS_CERT_FILE", "/path/cert.pem")
	t.Setenv("APP_SERVER_TLS_KEY_FILE", "/path/key.pem")
	t.Setenv("APP_SERVER_TLS_MIN_VERSION", "1.3")

	type tlsCfg struct {
		CertFile   string `config:"cert_file"`
		KeyFile    string `config:"key_file"`
		MinVersion string `config:"min_version"`
	}
	type serverCfg struct {
		TLS tlsCfg `config:"tls"`
	}
	type cfg struct {
		Server serverCfg `config:"server"`
	}

	c, err := Load[cfg](t.Context(), WithEnvPrefix("APP"), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Server.TLS.CertFile != "/path/cert.pem" {
		t.Errorf("CertFile = %q, want /path/cert.pem", c.Server.TLS.CertFile)
	}
	if c.Server.TLS.KeyFile != "/path/key.pem" {
		t.Errorf("KeyFile = %q, want /path/key.pem", c.Server.TLS.KeyFile)
	}
	if c.Server.TLS.MinVersion != "1.3" {
		t.Errorf("MinVersion = %q, want 1.3", c.Server.TLS.MinVersion)
	}
}

func TestGetConfig_MapFieldsStillWorkFromEnv(t *testing.T) {
	// Map fields use the fallback transform since their keys are dynamic.
	t.Setenv("APP_LABELS_ENV", "prod")
	t.Setenv("APP_LABELS_REGION", "us")
	t.Setenv("APP_NAME", "myapp")

	type cfg struct {
		Name   string            `config:"name"`
		Labels map[string]string `config:"labels"`
	}

	c, err := Load[cfg](t.Context(), WithEnvPrefix("APP"), WithSkipValidation())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Name != "myapp" {
		t.Errorf("Name = %q, want myapp", c.Name)
	}
	if c.Labels["env"] != "prod" {
		t.Errorf("Labels[env] = %q, want prod", c.Labels["env"])
	}
	if c.Labels["region"] != "us" {
		t.Errorf("Labels[region] = %q, want us", c.Labels["region"])
	}
}

// --- ConfigError / i18n Integration Tests ---

// --- Helper ---

type looseConfig struct {
	A any            `config:"a"`
	B any            `config:"b"`
	M map[string]int `config:"m"`
}

// A map a source holds under two keys merges as two maps: a higher source, or
// a dotted default, that sets a key of one leaves the other as it was.
func TestMerge_AMapHeldTwiceIsTwoMaps(t *testing.T) {
	shared := map[string]any{"x": 1}
	held := map[string]any{"a": shared, "b": shared}
	setA := WithOverrideProvider(configtest.MapSource{"a": map[string]any{"x": 2}}, nil)
	for name, opts := range map[string][]Option{
		"provider":         {WithBaseProvider(configtest.MapSource(held), nil), setA},
		"WithDefaults":     {WithDefaults(held), setA},
		"a dotted default": {WithDefaults(map[string]any{"a": shared, "b": shared, "a.x": 2})},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load[looseConfig](t.Context(), opts...)
			require.NoError(t, err)
			assert.Equal(t, looseConfig{A: map[string]any{"x": 2}, B: map[string]any{"x": 1}}, *got)
			assert.Equal(t, map[string]any{"x": 1}, shared)
		})
	}
}

// A provider may return one map on every read. A load neither changes it nor
// hands any of it to the config, so changing a loaded config leaves the next
// load as the first.
func TestMerge_ConfigSharesNothingWithItsSource(t *testing.T) {
	source := func() configtest.MapSource {
		data := configtest.MapSource{
			"a": map[string]any{"hosts": []string{"h1"}, "list": []any{map[string]any{"k": 1}}},
			"b": &[]string{"p1"},
		}
		return data
	}
	data := source()
	opts := []Option{
		WithBaseProvider(data, nil),
		WithOverrideProvider(configtest.MapSource{"a": map[string]any{"added": true}}, nil),
	}
	first, err := Load[looseConfig](t.Context(), opts...)
	require.NoError(t, err)
	a := first.A.(map[string]any)
	assert.Equal(t, true, a["added"])
	a["hosts"].([]string)[0] = "changed"
	a["list"].([]any)[0].(map[string]any)["k"] = "changed"
	(*first.B.(*[]string))[0] = "changed"

	assert.Equal(t, source(), data)
	second, err := Load[looseConfig](t.Context(), opts...)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"hosts": []string{"h1"}, "list": []any{map[string]any{"k": 1}}, "added": true}, second.A)
}

// A source's nil map is a map a higher source sets keys of.
func TestMerge_OverANilMap(t *testing.T) {
	unset := map[string]any(nil)
	got, err := Load[looseConfig](t.Context(),
		WithBaseProvider(configtest.MapSource{"a": unset, "b": unset, "m": unset}, nil),
		WithOverrideProvider(configtest.MapSource{"a": map[string]any{"k": 1}, "m": map[string]any{"k": 1}}, nil))
	require.NoError(t, err)
	assert.Equal(t, looseConfig{A: map[string]any{"k": 1}, B: unset, M: map[string]int{"k": 1}}, *got)
}

// A Validatable's Validate runs after the validator, on the config the
// post-load hooks produced; its error is ErrValidation with it as the cause.
func TestValidation_RootValidate(t *testing.T) {
	load := func(opts ...Option) error {
		_, err := Load[configtest.RangeConfig](t.Context(), opts...)
		return err
	}
	err := load(WithDefaults(map[string]any{"min": 5, "max": 1}))
	require.ErrorIs(t, err, ErrValidation)
	require.ErrorIs(t, err, configtest.ErrMinMax)
	assert.Contains(t, err.Error(), "min must not exceed max")

	// The tag validator reports first.
	err = load(WithDefaults(map[string]any{"min": -1, "max": -5}))
	require.ErrorIs(t, err, ErrValidation)
	require.NotErrorIs(t, err, configtest.ErrMinMax)

	// Post-load normalization happens before Validate.
	err = load(WithDefaults(map[string]any{"min": 5, "max": 1}), WithPostLoad(func(_ context.Context, c *configtest.RangeConfig) error {
		c.Max = c.Min
		return nil
	}))
	require.NoError(t, err)

	// A custom validator replaces the tag rules, not Validate; skipping
	// validation skips both.
	err = load(WithDefaults(map[string]any{"min": 5, "max": 1}), WithValidator(nopValidator{}))
	require.ErrorIs(t, err, configtest.ErrMinMax)
	require.NoError(t, load(WithDefaults(map[string]any{"min": 5, "max": 1}), WithSkipValidation()))
}

type nopValidator struct{}

func (nopValidator) Struct(any) error { return nil }

func TestNewMapProvider(t *testing.T) {
	type cfg struct {
		DB struct {
			Host string `config:"host"`
			Port int    `config:"port"`
		} `config:"db"`
	}
	rows := map[string]any{"db.host": "a", "db.port": 1}
	var seen context.Context
	src, err := NewMapProvider(func(ctx context.Context) (map[string]any, error) {
		seen = ctx
		return rows, nil
	}, ".")
	require.NoError(t, err)

	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "load")
	got, err := Load[cfg](ctx, WithBaseProvider(src, nil))
	require.NoError(t, err)
	assert.Equal(t, "a", got.DB.Host)
	assert.Equal(t, "load", seen.Value(key{}), "read sees the load's context")

	rows["db.host"] = "b" // read afresh on every load
	got, err = Load[cfg](t.Context(), WithBaseProvider(src, nil))
	require.NoError(t, err)
	assert.Equal(t, "b", got.DB.Host)

	for _, bad := range []map[string]any{
		{"db": "x", "db.host": "y"},
		{"db.": "x"},
		{"db..host": "x"},
		{"db": "x", "db-x": "y", "db.host": "z"},
	} {
		p, providerErr := NewMapProvider(func(context.Context) (map[string]any, error) { return bad, nil }, ".")
		require.NoError(t, providerErr)
		_, providerErr = Load[cfg](t.Context(), WithBaseProvider(p, nil), WithAllowUnknownKeys())
		require.ErrorIs(t, providerErr, ErrSource, "%v", bad)
	}

	nested, err := NewMapProvider(func(context.Context) (map[string]any, error) {
		entries := map[string]any{"db": map[string]any{"port": 5}}
		return entries, nil
	}, "")
	require.NoError(t, err)
	got, err = Load[cfg](t.Context(), WithBaseProvider(nested, nil))
	require.NoError(t, err)
	assert.Equal(t, 5, got.DB.Port)

	empty, err := NewMapProvider(func(context.Context) (map[string]any, error) { return nil, nil }, ".")
	require.NoError(t, err)
	_, err = Load[cfg](t.Context(), WithBaseProvider(empty, nil))
	require.NoError(t, err)

	failing, err := NewMapProvider(func(context.Context) (map[string]any, error) {
		storeDownErr := errors.New("store down")
		return nil, storeDownErr
	}, ".")
	require.NoError(t, err)
	_, err = Load[cfg](t.Context(), WithBaseProvider(failing, nil))
	require.ErrorIs(t, err, ErrSource)
	assert.Contains(t, err.Error(), "store down")

	_, err = NewMapProvider(nil, ".")
	require.Error(t, err)
	_, err = NewMapProvider(func(context.Context) (map[string]any, error) { return nil, nil }, "/")
	require.Error(t, err)
}

// What read returns is copied: a load cannot change the caller's map.
func TestNewMapProvider_CopiesWhatReadReturns(t *testing.T) {
	tags := []any{"a"}
	src, err := NewMapProvider(func(context.Context) (map[string]any, error) {
		tagses := map[string]any{"tags": tags}
		return tagses, nil
	}, "")
	require.NoError(t, err)
	m, err := src.ReadContext(t.Context())
	require.NoError(t, err)
	m["tags"].([]any)[0] = "changed"
	assert.Equal(t, "a", tags[0])
	_, err = src.ReadBytes()
	require.Error(t, err)
}

// WithDefaults owns what it was given: mutable data reached through structs,
// arrays and pointers is copied, not only maps and slices.
func TestWithDefaults_SnapshotsNestedData(t *testing.T) {
	type block struct {
		Names []string `config:"names"`
	}
	type cfg struct {
		Block block    `config:"block"`
		Ptr   *block   `config:"ptr"`
		Arr   [1][]int `config:"arr"`
	}
	names := []string{"original"}
	ptrNames := []string{"original"}
	arr := [1][]int{{1}}
	opt := WithDefaults(map[string]any{
		"block": block{Names: names},
		"ptr":   &block{Names: ptrNames},
		"arr":   arr,
	})
	names[0], ptrNames[0], arr[0][0] = "changed", "changed", 2

	got, err := Load[cfg](t.Context(), opt, WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, []string{"original"}, got.Block.Names)
	require.NotNil(t, got.Ptr)
	assert.Equal(t, []string{"original"}, got.Ptr.Names)
	assert.Equal(t, [1][]int{{1}}, got.Arr)
}

// Map keys are copied too: a pointer key's target changed by the caller
// afterwards does not reach a load.
func TestWithDefaults_CopiesMapKeys(t *testing.T) {
	type key struct{ Label string }
	type cfg struct {
		Values map[*key]string `config:"values"`
	}
	k := &key{Label: "original"}
	opt := WithDefaults(map[string]any{"values": map[*key]string{k: "value"}})
	k.Label = "changed"
	got, err := Load[cfg](t.Context(), opt, WithSkipValidation())
	require.NoError(t, err)
	require.Len(t, got.Values, 1)
	for copied := range got.Values {
		assert.Equal(t, "original", copied.Label)
		assert.NotSame(t, k, copied)
	}
}
