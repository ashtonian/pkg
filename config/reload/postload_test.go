package reload

import (
	"context"
	"errors"
	"testing"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// The reason WithPostLoad exists: under a Reloader, a hook failure must
// preserve the previous config exactly as a validation failure does.
func TestWithPostLoad_ReloaderPreservesConfigOnHookFailure(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: first\n")
	failing := false

	loader := config.NewLoader[configtest.PostLoadConfig](
		config.WithRequiredFile(path),
		config.WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error {
			if failing {
				err := errors.New("derivation rejected the new file")
				return err
			}
			c.Derived = c.Raw
			return nil
		}),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cfg := r.Config()
	if cfg.Derived != "first" {
		t.Fatalf("initial Derived = %q, want %q", r.Config().Derived, "first")
	}

	failing = true
	_, err = r.Reload(context.Background())
	if err == nil {
		t.Fatal("expected the reload to fail")
	} else if !errors.Is(err, ErrFailed) {
		t.Errorf("expected ErrFailed, got: %v", err)
	}

	got := r.Config().Derived
	if got != "first" {
		t.Errorf("Derived = %q, want %q — a failed hook must not publish a config", got, "first")
	}
}
