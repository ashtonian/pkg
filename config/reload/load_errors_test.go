package reload

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-playground/validator/v10"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// A reload of a malformed optional file fails and keeps port
// 9000 live rather than swapping in the 8080 default.
func TestReload_MalformedOptionalFileKeepsLastConfig(t *testing.T) {
	path := configtest.WriteYAML(t, "port: 9000\n")
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(path), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	err = os.WriteFile(path, []byte("port: [unterminated\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Reload(t.Context())
	if !errors.Is(err, ErrFailed) || !errors.Is(err, config.ErrFileParse) {
		t.Fatalf("err = %v, want ErrFailed wrapping ErrFileParse", err)
	}
	got := r.Config().Port
	if got != 9000 {
		t.Errorf("Port = %d, want 9000 (the last good config)", got)
	}
	s := r.Stats()
	if s.Successes != 0 || s.Failures != 1 {
		t.Errorf("stats = %+v, want 0 successes / 1 failure", s)
	}
}

// Once a reloader has read an optional file, the file dropping out is a
// failure, not a silent revert to lower-precedence values.
func TestReload_OptionalFileRemovedAfterLoadFails(t *testing.T) {
	path := configtest.WriteYAML(t, "port: 9000\n")
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(path), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	err = os.Remove(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Reload(t.Context())
	if !errors.Is(err, ErrFailed) || !errors.Is(err, config.ErrFileRead) || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want ErrFailed wrapping ErrFileRead and fs.ErrNotExist", err)
	}
	got := r.Config().Port
	if got != 9000 {
		t.Errorf("Port = %d, want 9000", got)
	}
}

func TestReload_OptionalFileCreatedLaterIsLoadedThenRequired(t *testing.T) {
	path := filepath.Join(t.TempDir(), "overlay.yaml")
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(path), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("New with the optional file absent: %v", err)
	}
	got := r.Config().Port
	if got != 8080 {
		t.Fatalf("Port = %d, want the 8080 default", got)
	}

	err = os.WriteFile(path, []byte("port: 9100\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Reload(t.Context())
	if err != nil {
		t.Fatalf("Reload after the file appeared: %v", err)
	}
	got = r.Config().Port
	if got != 9100 {
		t.Fatalf("Port = %d, want 9100", got)
	}

	err = os.Remove(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Reload(t.Context())
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want fs.ErrNotExist once the loaded file is gone", err)
	}
}

var (
	errSecretBackend = errors.New("secret backend unreachable")
	errHook          = errors.New("hook rejected the config")
)

type causeCfg struct {
	Port     int    `config:"port" default:"8080" validate:"min=1"`
	Password string `config:"password"`
}

// Every stage exposes both its category sentinel and the underlying cause
// (the file error, the secret backend's error, the hook's error), through
// GetConfig and through a Reloader.
func TestErrorCauses_SurviveLoadAndReload(t *testing.T) {
	type breakage struct {
		opts    []config.Option
		breakIt func()
	}
	tests := []struct {
		name     string
		setup    func(t *testing.T) breakage
		category error
		causes   []error
		as       func(error) bool
	}{
		{
			name: "required file removed",
			setup: func(t *testing.T) breakage {
				path := configtest.WriteYAML(t, "port: 1\n")
				setup := breakage{
					opts:    []config.Option{config.WithRequiredFile(path)},
					breakIt: func() { _ = os.Remove(path) },
				}
				return setup
			},
			category: config.ErrFileRead,
			causes:   []error{fs.ErrNotExist},
			as: func(err error) bool {
				var pe *fs.PathError
				ok := errors.As(err, &pe)
				return ok
			},
		},
		{
			name: "file stops parsing",
			setup: func(t *testing.T) breakage {
				path := configtest.WriteYAML(t, "port: 1\n")
				setup := breakage{
					opts:    []config.Option{config.WithRequiredFile(path)},
					breakIt: func() { _ = os.WriteFile(path, []byte("port: [\n"), 0o644) },
				}
				return setup
			},
			category: config.ErrFileParse,
		},
		{
			name: "secret backend fails",
			setup: func(t *testing.T) breakage {
				var broken bool
				setup := breakage{
					opts: []config.Option{config.WithSecretPopulator(func(context.Context, any) error {
						if broken {
							return errSecretBackend
						}
						return nil
					})},
					breakIt: func() { broken = true },
				}
				return setup
			},
			category: config.ErrSecretProvider,
			causes:   []error{errSecretBackend},
		},
		{
			name: "secret backend times out",
			setup: func(t *testing.T) breakage {
				var broken bool
				setup := breakage{
					opts: []config.Option{config.WithSecretPopulator(func(context.Context, any) error {
						if broken {
							return context.DeadlineExceeded
						}
						return nil
					})},
					breakIt: func() { broken = true },
				}
				return setup
			},
			category: config.ErrSecretProvider,
			causes:   []error{context.DeadlineExceeded},
		},
		{
			name: "post-load hook rejects",
			setup: func(t *testing.T) breakage {
				var broken bool
				setup := breakage{
					opts: []config.Option{config.WithPostLoad(func(context.Context, *causeCfg) error {
						if broken {
							return errHook
						}
						return nil
					})},
					breakIt: func() { broken = true },
				}
				return setup
			},
			category: config.ErrPostLoad,
			causes:   []error{errHook},
		},
		{
			name: "validation fails",
			setup: func(t *testing.T) breakage {
				t.Setenv("CAUSE_PORT", "1")
				setup := breakage{
					opts:    []config.Option{config.WithEnvPrefix("CAUSE")},
					breakIt: func() { t.Setenv("CAUSE_PORT", "0") },
				}
				return setup
			},
			category: config.ErrValidation,
			as: func(err error) bool {
				var ve validator.ValidationErrors
				ok := errors.As(err, &ve)
				return ok
			},
		},
	}

	check := func(t *testing.T, err error, category error, causes []error, as func(error) bool) {
		t.Helper()
		if !errors.Is(err, category) {
			t.Errorf("errors.Is(%v, category %v) = false", err, category)
		}
		for _, cause := range causes {
			if !errors.Is(err, cause) {
				t.Errorf("errors.Is(%v, cause %v) = false", err, cause)
			}
		}
		if as != nil && !as(err) {
			t.Errorf("errors.As failed to extract the typed cause from %v", err)
		}
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := tt.setup(t)
			loader := config.NewLoader[causeCfg](b.opts...)
			r, err := New(t.Context(), loader, configtest.DiscardLogger())
			if err != nil {
				t.Fatalf("initial load: %v", err)
			}
			b.breakIt()

			_, err = config.Load[causeCfg](t.Context(), b.opts...)
			check(t, err, tt.category, tt.causes, tt.as)

			_, err = r.Reload(t.Context())
			if !errors.Is(err, ErrFailed) {
				t.Errorf("reload err = %v, want ErrFailed", err)
			}
			check(t, err, tt.category, tt.causes, tt.as)
		})
	}
}

// The first load refuses a secret tag with no populator, so the reloader is
// never built on an empty credential.
func TestNew_SecretTagWithoutPopulator(t *testing.T) {
	type cfg struct {
		Password string `config:"password" secret:"prod/db#password"`
	}
	r, err := New(t.Context(), config.NewLoader[cfg](), configtest.DiscardLogger())
	require.ErrorIs(t, err, config.ErrSecretProvider)
	require.ErrorContains(t, err, `password: secret "prod/db#password" has no populator`)
	assert.Nil(t, r)
}
