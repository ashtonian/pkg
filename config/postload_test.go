package config

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

func TestWithPostLoad_RunsAndMutates(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: hello\n")

	cfg, err := Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error {
			c.Derived = strings.ToUpper(c.Raw)
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Derived != "HELLO" {
		t.Errorf("Derived = %q, want %q", cfg.Derived, "HELLO")
	}
}

// The hook must run BEFORE validation, otherwise a field only the hook can
// populate can never satisfy validate:"required". This is the ordering the
// whole option exists for.
func TestWithPostLoad_RunsBeforeValidation(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: hello\n")

	// Without the hook, Derived is empty and validation must fail.
	_, err := Load[configtest.PostLoadConfig](t.Context(), WithRequiredFile(path))
	if err == nil {
		t.Fatal("expected validation to fail with Derived unset")
	} else if !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation, got: %v", err)
	}

	// With the hook, Derived is populated by the time the validator sees it.
	_, err = Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error {
			c.Derived = c.Raw
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// Secrets are injected before the hook, so a hook may derive from a resolved
// secret value.
func TestWithPostLoad_RunsAfterSecrets(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: hello\n")

	cfg, err := Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithSecretPopulator(func(_ context.Context, target any) error {
			target.(*configtest.PostLoadConfig).Secret = "resolved"
			return nil
		}),
		WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error {
			if c.Secret != "resolved" {
				err := fmt.Errorf("hook ran before secrets: Secret = %q", c.Secret)
				return err
			}
			c.Derived = c.Secret + "-derived"
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Derived != "resolved-derived" {
		t.Errorf("Derived = %q, want %q", cfg.Derived, "resolved-derived")
	}
}

func TestWithPostLoad_ErrorAbortsLoad(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: hello\n")
	sentinel := errors.New("derivation blew up")

	_, err := Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithPostLoad(func(_ context.Context, _ *configtest.PostLoadConfig) error { return sentinel }),
	)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !errors.Is(err, ErrPostLoad) {
		t.Errorf("expected ErrPostLoad, got: %v", err)
	}
	msg := err.Error()
	sentinelMsg := sentinel.Error()
	if !strings.Contains(msg, sentinelMsg) {
		t.Errorf("error should carry the hook's message, got: %v", err)
	}
}

func TestWithPostLoad_MultipleHooksRunInOrder(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: a\n")

	cfg, err := Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error { c.Derived = c.Raw + "1"; return nil }),
		WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error { c.Derived += "2"; return nil }),
		WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error { c.Derived += "3"; return nil }),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Derived != "a123" {
		t.Errorf("Derived = %q, want %q (hooks must run in registration order)", cfg.Derived, "a123")
	}
}

func TestWithPostLoad_FirstErrorStopsTheChain(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: a\n")
	var ran []string

	_, err := Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithPostLoad(func(_ context.Context, _ *configtest.PostLoadConfig) error { ran = append(ran, "first"); return nil }),
		WithPostLoad(func(_ context.Context, _ *configtest.PostLoadConfig) error {
			ran = append(ran, "second")
			err := errors.New("stop here")
			return err
		}),
		WithPostLoad(func(_ context.Context, _ *configtest.PostLoadConfig) error { ran = append(ran, "third"); return nil }),
	)
	if err == nil {
		t.Fatal("expected an error")
	}
	if len(ran) != 2 || ran[0] != "first" || ran[1] != "second" {
		t.Errorf("ran = %v, want [first second] — the third hook must not run", ran)
	}
}

// A hook typed for one struct handed to a load of another is caller error, but
// it must surface as a described error rather than a panic.
func TestWithPostLoad_TypeMismatchIsAnError(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: a\n")

	_, err := Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithPostLoad(func(_ context.Context, _ *configtest.ListenConfig) error { return nil }),
	)
	if err == nil {
		t.Fatal("expected an error for a mistyped hook")
	}
	if !errors.Is(err, ErrPostLoad) {
		t.Errorf("expected ErrPostLoad, got: %v", err)
	}
}

func TestWithPostLoad_ReceivesCallerContext(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: a\n")
	type ctxKey struct{}
	ctx := context.WithValue(t.Context(), ctxKey{}, "carried")

	_, err := Load[configtest.PostLoadConfig](ctx,
		WithRequiredFile(path),
		WithPostLoad(func(hookCtx context.Context, c *configtest.PostLoadConfig) error {
			got := hookCtx.Value(ctxKey{})
			if got != "carried" {
				err := fmt.Errorf("hook ctx value = %v, want %q", got, "carried")
				return err
			}
			c.Derived = "ok"
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
