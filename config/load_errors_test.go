package config

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

// An optional file may be absent; it may not be broken. Before the fix every
// load error on an optional file was swallowed, so a syntax error booted (or
// reloaded) on defaults and reported success.
func TestGetConfig_MalformedOptionalFileFails(t *testing.T) {
	path := configtest.WriteYAML(t, "port: [unterminated\n")

	_, err := Load[configtest.PortConfig](t.Context(), WithFile(path), WithSkipValidation())
	if !errors.Is(err, ErrFileParse) {
		t.Fatalf("err = %v, want ErrFileParse", err)
	}
	if errors.Is(err, ErrFileRead) {
		t.Error("a YAML syntax error must not read as ErrFileRead")
	}
	unexpected := !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "line")
	if unexpected {
		t.Errorf("err = %q, want the path and the parser's line position", err)
	}
}

func TestGetConfig_UnreadableOptionalFileFails(t *testing.T) {
	dir := t.TempDir() // a directory exists but cannot be read as a file

	_, err := Load[configtest.PortConfig](t.Context(), WithFile(dir), WithSkipValidation())
	if !errors.Is(err, ErrFileRead) {
		t.Fatalf("err = %v, want ErrFileRead", err)
	}
	_, ok := errors.AsType[*fs.PathError](err)
	if !ok {
		t.Errorf("err = %v, want an *fs.PathError in the chain", err)
	}
}

type secretValidatedCfg struct {
	Password string `config:"password" sensitive:"true" validate:"min=20"`
}

// A validation failure logs no field values: they can be credentials.
func TestGetConfig_ValidationFailureDoesNotLogValues(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	_, err := Load[secretValidatedCfg](t.Context(),
		WithLogger(logger),
		WithDefaults(map[string]any{"password": "SECRET_LOG"}),
	)
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	logsString := logs.String()
	if strings.Contains(logsString, "SECRET_LOG") {
		t.Errorf("the failing value reached the log:\n%s", logs.String())
	}
	msg := err.Error()
	if strings.Contains(msg, "SECRET_LOG") {
		t.Errorf("the failing value reached the error: %v", err)
	}
}

func TestGetConfig_UsesInjectedLogger(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	_, err := Load[configtest.PortConfig](t.Context(), WithLogger(logger))
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	logsString := logs.String()
	if !strings.Contains(logsString, "config sources loaded") {
		t.Errorf("loader diagnostics did not reach the injected logger:\n%s", logs.String())
	}
}

func TestWithDefaults_Merges(t *testing.T) {
	type cfg struct {
		Host string `config:"host"`
		Port int    `config:"port"`
	}
	first := map[string]any{"host": "a", "port": 1}
	got, err := Load[cfg](t.Context(),
		WithDefaults(first),
		WithDefaults(map[string]any{"port": 2}),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	if got.Host != "a" || got.Port != 2 {
		t.Errorf("got %+v, want host from the first call and port from the second", *got)
	}
	if first["port"] != 1 {
		t.Error("WithDefaults modified the caller's map")
	}
}

type ctxRecordingValidator struct{ got context.Context }

func (v *ctxRecordingValidator) Struct(any) error {
	err := errors.New("Struct called instead of StructCtx")
	return err
}
func (v *ctxRecordingValidator) StructCtx(ctx context.Context, _ any) error {
	v.got = ctx
	return nil
}

type ctxKey struct{}

func TestGetConfig_PassesCtxToContextAwareValidator(t *testing.T) {
	v := &ctxRecordingValidator{}
	ctx := context.WithValue(t.Context(), ctxKey{}, "load")
	_, err := Load[configtest.PortConfig](ctx, WithValidator(v))
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	unexpected := v.got == nil || v.got.Value(ctxKey{}) != "load"
	if unexpected {
		t.Error("StructCtx did not receive the load's ctx")
	}
}

// A value of the wrong type is a validation error, not an uncategorized one.
func TestGetConfig_UndecodableValueIsAValidationError(t *testing.T) {
	path := configtest.WriteYAML(t, "port: not-a-number\n")
	_, err := Load[configtest.PortConfig](t.Context(), WithRequiredFile(path), WithSkipValidation())
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "port") {
		t.Errorf("err = %q, want the key named", err)
	}
}

type namedCfg struct {
	DB struct {
		MaxConns int `config:"max_conns" validate:"min=1"`
	} `config:"db"`
	Region string `validate:"required"`
}

// The default validator names a failing field by the key the operator wrote.
func TestGetConfig_ValidationNamesFieldsByKey(t *testing.T) {
	path := configtest.WriteYAML(t, "db:\n  max_conns: 0\n")
	_, err := Load[namedCfg](t.Context(), WithRequiredFile(path))
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	for _, want := range []string{"db.max_conns(min=1)", "region(required)"} {
		msg := err.Error()
		if !strings.Contains(msg, want) {
			t.Errorf("err = %q, want it to contain %q", err, want)
		}
	}
}

func TestFieldName(t *testing.T) {
	type s struct {
		Tagged   int `config:"max_conns"`
		Options  int `config:"opts,omitempty"`
		Untagged int
		Skipped  int `config:"-"`
	}
	typ := reflect.TypeFor[s]()
	for field, want := range map[string]string{
		"Tagged":   "max_conns",
		"Options":  "opts",
		"Untagged": "untagged",
		"Skipped":  "Skipped",
	} {
		f, _ := typ.FieldByName(field)
		got := FieldName(f)
		if got != want {
			t.Errorf("FieldName(%s) = %q, want %q", field, got, want)
		}
	}
}
