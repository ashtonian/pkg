package config

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnknownInput_AdjacentTranspositions(t *testing.T) {
	type mail struct {
		From string `config:"from"`
		Port int    `config:"port"`
		Host string `config:"host"`
	}
	type cfg struct {
		Mail mail `config:"mail"`
	}
	_, err := Decode[cfg](t.Context(), map[string]any{"mail": map[string]any{"prot": 25, "hots": "localhost"}})
	var unknown *UnknownKeysError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, []UnknownKey{{Key: "mail.hots", Suggestion: "mail.host"}, {Key: "mail.prot", Suggestion: "mail.port"}}, unknown.Keys)
	_, err = Load[cfg](t.Context(), WithEnvPrefix("APP"), WithEnviron(func() []string {
		values := []string{"APP_MAIL_HOTS=localhost", "APP_MAIL_PROT=25"}
		return values
	}), WithUnknownKeys(func(_ context.Context, report *UnknownKeysError) error {
		assert.Equal(t, []UnknownKey{{Key: "APP_MAIL_HOTS", Suggestion: "APP_MAIL_HOST"}, {Key: "APP_MAIL_PROT", Suggestion: "APP_MAIL_PORT"}}, report.Variables)
		return nil
	}))
	require.NoError(t, err)
}

func TestUnknownInput_ReferencedVariables(t *testing.T) {
	type ref struct {
		Name string `config:"name" envref:"true"`
	}
	type cfg struct {
		PasswordEnv string   `config:"password_env" envref:"true"`
		Names       []string `config:"names" envref:"true"`
		Items       []ref    `config:"items"`
	}
	var report *UnknownKeysError
	got, err := Decode[cfg](t.Context(), map[string]any{"password_env": "APP_PASSWORD", "names": []string{"APP_FIRST", "APP_SECOND"}, "items": []any{map[string]any{"name": "APP_ITEM"}}},
		WithEnvPrefix("APP"), WithEnviron(func() []string {
			values := []string{"APP_PASSWORD=s", "APP_FIRST=a", "APP_SECOND=b", "APP_ITEM=c", "APP_TYPO=x"}
			return values
		}),
		WithUnknownKeys(func(_ context.Context, u *UnknownKeysError) error { report = u; return nil }))
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "APP_PASSWORD", got.PasswordEnv)
	require.NotNil(t, report)
	assert.Equal(t, []UnknownKey{{Key: "APP_TYPO"}}, report.Variables)
}

func TestUnknownInput_ClaimsAndEffectiveReferences(t *testing.T) {
	type ref struct {
		Name string `config:"name" envref:"true"`
	}
	type cfg struct {
		Name string         `config:"name" envref:"true" default:"APP_DEFAULT" env:"ref"`
		Refs map[string]ref `config:"refs"`
	}
	var report *UnknownKeysError
	opts := []Option{WithEnvPrefix("APP"), WithKnownVariables("APP_KNOWN"), WithVariableFilter(func(name string) bool {
		claimed := strings.HasPrefix(name, "APP_EXTERNAL_")
		return claimed
	}),
		WithEnviron(func() []string {
			values := []string{"ref=APP_REPLACED", "APP_DEFAULT=secret", "APP_REPLACED=secret", "APP_MAP=secret", "APP_KNOWN=secret", "APP_EXTERNAL_ONE=secret", "APP_WRONG=secret"}
			return values
		}),
		WithUnknownKeys(func(_ context.Context, u *UnknownKeysError) error { report = u; return nil })}
	got, err := Decode[cfg](t.Context(), map[string]any{"refs": map[string]any{"a": map[string]any{"name": "APP_MAP"}}, "wrong_key": "secret"}, opts...)
	require.NoError(t, err)
	assert.Equal(t, "APP_REPLACED", got.Name, "env:ref retains its alternate-name meaning")
	require.NotNil(t, report)
	assert.Equal(t, []UnknownKey{{Key: "wrong_key"}}, report.Keys)
	var names []string
	for _, v := range report.Variables {
		names = append(names, v.Key)
	}
	assert.Equal(t, []string{"APP_DEFAULT", "APP_WRONG"}, names)
	assert.NotContains(t, report.Error(), "secret")
}

func TestUnknownInput_InvalidReferencesAreSchemaErrors(t *testing.T) {
	_, err := FieldsChecked[struct {
		Value int `config:"value" envref:"true"`
	}]()
	require.ErrorIs(t, err, ErrSchema)
	_, err = FieldsChecked[struct {
		Value string `config:"value" envref:"yes"`
	}]()
	require.ErrorIs(t, err, ErrSchema)
	_, err = FieldsChecked[struct {
		Ignored int `config:"-" envref:"true"`
	}]()
	require.NoError(t, err)
}

// A claimed variable is in no diagnostic: neither the error a load without a
// handler fails with nor the log of one whose handler accepts the rest.
func TestUnknownInput_ClaimsFilterDiagnostics(t *testing.T) {
	type cfg struct {
		Reference string `config:"reference" envref:"true" default:"APP_SECRET"`
	}
	for _, handler := range []bool{false, true} {
		var out bytes.Buffer
		opts := []Option{
			WithEnvPrefix("APP"),
			WithEnviron(func() []string {
				values := []string{"APP_SECRET=hidden", "APP_KNOWN=hidden", "APP_EXTERNAL=hidden", "APP_TYPO=hidden"}
				return values
			}),
			WithKnownVariables("APP_KNOWN"),
			WithVariableFilter(func(name string) bool {
				claimed := name == "APP_EXTERNAL"
				return claimed
			}),
			WithLogger(slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))),
		}
		if handler {
			opts = append(opts, WithAllowUnknownKeys())
		}
		_, err := Load[cfg](t.Context(), opts...)
		diagnostics := out.String()
		if handler {
			require.NoError(t, err)
		} else {
			assert.NotContains(t, diagnostics, "APP_TYPO", "the error names it, so the log does not")
			require.ErrorIs(t, err, ErrValidation)
			diagnostics += err.Error()
		}
		assert.Contains(t, diagnostics, "APP_TYPO")
		for _, name := range []string{"APP_SECRET", "APP_KNOWN", "APP_EXTERNAL", "hidden"} {
			assert.NotContains(t, diagnostics, name, "handler=%v", handler)
		}
	}
}
