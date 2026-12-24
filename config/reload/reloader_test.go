package reload

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/clock/clocktest"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

type validatedCfg struct {
	Name string `config:"name" validate:"required"`
	Port int    `config:"port" default:"8080"`
}

func TestNewReloader_InitialLoad(t *testing.T) {
	loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	cfg := r.Config()
	if cfg == nil {
		t.Fatal("Config() returned nil")
	}
	if cfg.Host != "localhost" {
		t.Errorf("Host = %q, want %q", cfg.Host, "localhost")
	}
	if cfg.Port != 8080 {
		t.Errorf("Port = %d, want %d", cfg.Port, 8080)
	}
}

func TestNew_RefusesANilLoader(t *testing.T) {
	_, err := New[configtest.ListenConfig](t.Context(), nil, configtest.DiscardLogger())
	require.ErrorIs(t, err, config.ErrOption)
}

func TestNewReloader_InitialLoadError(t *testing.T) {
	loader := config.NewLoader[validatedCfg]()
	_, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err == nil {
		t.Fatal("expected error for missing required field")
	}
}

func TestNewReloader_WithEnvVars(t *testing.T) {
	t.Setenv("RELOAD_HOST", "envhost")

	loader := config.NewLoader[configtest.ListenConfig](config.WithEnvPrefix("RELOAD"), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cfg := r.Config()
	if cfg.Host != "envhost" {
		t.Errorf("Host = %q, want %q", r.Config().Host, "envhost")
	}
}

func TestReloader_Config_ReturnsCurrentConfig(t *testing.T) {
	loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	cfg1 := r.Config()
	cfg2 := r.Config()

	// Same pointer until reload.
	if cfg1 != cfg2 {
		t.Error("Config() should return the same pointer between reloads")
	}
}

func TestReloader_ManualReload(t *testing.T) {
	loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	before := r.Config()
	res, err := r.Reload(context.Background())
	if err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	after := res.Snapshot.Config

	// New pointer after reload (different allocation).
	if before == after {
		t.Error("Reload should return a new config pointer")
	}
	if after.Host != "localhost" {
		t.Errorf("Host = %q, want %q", after.Host, "localhost")
	}
}

func TestReloader_ManualReload_PicksUpEnvChanges(t *testing.T) {
	loader := config.NewLoader[configtest.ListenConfig](config.WithEnvPrefix("RELENV"), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cfg := r.Config()
	if cfg.Host != "localhost" {
		t.Errorf("initial Host = %q, want %q", r.Config().Host, "localhost")
	}

	// Change env var and reload.
	t.Setenv("RELENV_HOST", "changed")
	res, err := r.Reload(context.Background())
	if err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	newCfg := res.Snapshot.Config
	if newCfg.Host != "changed" {
		t.Errorf("reloaded Host = %q, want %q", newCfg.Host, "changed")
	}
	cfg = r.Config()
	if cfg.Host != "changed" {
		t.Errorf("Config().Host = %q, want %q", r.Config().Host, "changed")
	}
}

func TestReloader_ValidateBeforeSwap(t *testing.T) {
	// Start with a valid file.
	path := configtest.WriteYAML(t, "name: valid\nport: 9090\n")

	loader := config.NewLoader[validatedCfg](config.WithRequiredFile(path))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cfg := r.Config()
	if cfg.Name != "valid" {
		t.Fatalf("initial Name = %q, want %q", r.Config().Name, "valid")
	}

	// Write invalid config (missing required name field).
	err = os.WriteFile(path, []byte("port: 1111\n"), 0o644)
	if err != nil {
		t.Fatalf("writing invalid yaml: %v", err)
	}

	_, err = r.Reload(context.Background())
	if err == nil {
		t.Fatal("expected reload error for invalid config")
	}
	if !errors.Is(err, ErrFailed) {
		t.Errorf("expected ErrFailed, got: %v", err)
	}

	// Old config should be preserved.
	cfg = r.Config()
	if cfg.Name != "valid" {
		t.Errorf("Config().Name = %q, want %q (should preserve old config)", r.Config().Name, "valid")
	}
	cfg = r.Config()
	if cfg.Port != 9090 {
		t.Errorf("Config().Port = %d, want %d (should preserve old config)", r.Config().Port, 9090)
	}
}

func TestReloader_OnChange(t *testing.T) {
	var called int
	var lastOld, lastNew *configtest.ListenConfig

	loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithOnSuccess(func(_ context.Context, ev Event[configtest.ListenConfig]) {
		old, new := ev.Old, ev.New
		called++
		lastOld = old
		lastNew = new
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = r.Reload(context.Background())
	if err != nil {
		t.Fatalf("Reload failed: %v", err)
	}

	if called != 1 {
		t.Errorf("callback called %d times, want 1", called)
	}
	if lastOld == nil || lastNew == nil {
		t.Fatal("callback should receive old and new config")
	}
	if lastOld.Host != "localhost" || lastNew.Host != "localhost" {
		t.Errorf("old.Host=%q new.Host=%q, want localhost", lastOld.Host, lastNew.Host)
	}
}

func TestReloader_MultipleOnChange(t *testing.T) {
	var calls []string

	loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithOnSuccess(func(_ context.Context, ev Event[configtest.ListenConfig]) {
		calls = append(calls, "first")
	}), WithOnSuccess(func(_ context.Context, ev Event[configtest.ListenConfig]) {
		calls = append(calls, "second")
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	r.Reload(context.Background())

	if len(calls) != 2 {
		t.Fatalf("expected 2 callbacks, got %d", len(calls))
	}
	if calls[0] != "first" || calls[1] != "second" {
		t.Errorf("callbacks called in wrong order: %v", calls)
	}
}

func TestReloader_OnChange_PanicRecovery(t *testing.T) {
	var secondCalled bool

	loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithOnSuccess(func(_ context.Context, ev Event[configtest.ListenConfig]) {
		panic("intentional panic")
	}), WithOnSuccess(func(_ context.Context, ev Event[configtest.ListenConfig]) {
		secondCalled = true
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should not panic.
	_, err = r.Reload(context.Background())
	if err != nil {
		t.Fatalf("Reload should not fail due to callback panic: %v", err)
	}

	if !secondCalled {
		t.Error("second callback should still be called after first panics")
	}
}

func TestReloader_OnChange_NotCalledOnFailure(t *testing.T) {
	path := configtest.WriteYAML(t, "name: valid\n")
	var called int

	loader := config.NewLoader[validatedCfg](config.WithRequiredFile(path))
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithOnSuccess(func(_ context.Context, ev Event[validatedCfg]) {
		called++
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Write invalid config.
	os.WriteFile(path, []byte("port: 1111\n"), 0o644)

	_, err = r.Reload(context.Background())
	if err == nil {
		t.Fatal("expected reload error")
	}
	if called != 0 {
		t.Errorf("callback should not be called on reload failure, but was called %d times", called)
	}
}

func TestReloader_FileWatch(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "config.yaml")
	err := os.WriteFile(cfgFile, []byte("host: original\nport: 8080\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	clk := clocktest.New()
	onReload, reloads := reloadEvents[configtest.ListenConfig]()
	loader := config.NewLoader[configtest.ListenConfig](config.WithFile(cfgFile), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithFileWatch(50*time.Millisecond), withClock(clk), onReload)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cfg := r.Config()
	if cfg.Host != "original" {
		t.Fatalf("initial Host = %q, want %q", r.Config().Host, "original")
	}
	armReloader(t, r)
	runReloader(t, r)

	err = os.WriteFile(cfgFile, []byte("host: updated\nport: 9090\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	ev := clocktest.Receive(t, clk, reloads, "the file-change reload")
	if ev.Trigger != TriggerFileChange || ev.New.Host != "updated" || ev.New.Port != 9090 {
		t.Errorf("reload %s published %+v, want the file change's host updated and port 9090", ev.Trigger, *ev.New)
	}
}

// Each poll reloads exactly one interval after the last.
func TestReloader_PollInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 50 * time.Millisecond
		onReload, reloads := reloadEvents[configtest.ListenConfig]()
		loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
		r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithPollInterval(interval), onReload)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		start := time.Now()
		runReloader(t, r)
		for i := 1; i <= 3; i++ {
			ev := <-reloads
			if ev.Trigger != TriggerPoll {
				t.Fatalf("reload %d triggered by %s, want %s", i, ev.Trigger, TriggerPoll)
			}
			got := time.Since(start)
			if got != time.Duration(i)*interval {
				t.Errorf("poll %d ran %v after Run started, want %v", i, got, time.Duration(i)*interval)
			}
		}
	})
}

func TestReloader_Stop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
		r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithPollInterval(50*time.Millisecond))
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		done := make(chan error, 1)
		go func() { done <- r.Run(context.Background()) }()
		synctest.Wait()
		err = r.Stop(context.Background())
		if err != nil {
			t.Errorf("Stop: %v", err)
		}
		err = <-done
		if err != nil {
			t.Errorf("Run should return nil on Stop, got: %v", err)
		}
	})
}

func TestReloader_Stop_Idempotent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
		r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithPollInterval(50*time.Millisecond))
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		done := make(chan error, 1)
		go func() { done <- r.Run(context.Background()) }()
		synctest.Wait()
		for range 3 {
			err = r.Stop(context.Background())
			if err != nil {
				t.Errorf("Stop: %v", err)
			}
		}
		err = <-done
		if err != nil {
			t.Errorf("Run = %v, want nil after Stop", err)
		}
	})
}

func TestReloader_Start_ContextCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
		r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithPollInterval(50*time.Millisecond))
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- r.Run(ctx) }()
		synctest.Wait()
		cancel()
		err = <-done
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Run should return context.Canceled, got: %v", err)
		}
	})
}

// A Run called while another runs is refused and arms nothing: one poll
// interval reloads once, where a second loop's own ticker would reload again.
// After the first Run returns, another may start.
func TestReloader_SecondRunIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reloads := make(chan Event[configtest.ListenConfig], 4)
		loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
		r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithPollInterval(time.Minute), WithOnSuccess(func(_ context.Context, ev Event[configtest.ListenConfig]) { reloads <- ev }))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() {
			stopErr := r.Stop(context.Background())
			if stopErr != nil {
				t.Errorf("Stop: %v", stopErr)
			}
		})
		ctx, cancel := context.WithCancel(context.Background())
		first := make(chan error, 1)
		go func() { first <- r.Run(ctx) }()
		synctest.Wait()

		second := make(chan error, 1)
		go func() { second <- r.Run(context.Background()) }()
		synctest.Wait()
		select {
		case err := <-second:
			if !errors.Is(err, ErrRunning) {
				t.Fatalf("second Run = %v, want ErrRunning", err)
			}
		default:
			t.Fatal("a second Run serves alongside the first")
		}
		if errors.Is(ErrRunning, ErrFailed) {
			t.Error("ErrRunning must not read as a reload failure")
		}
		<-reloads
		synctest.Wait()
		s := r.Stats()
		if s.Attempts != 1 {
			t.Fatalf("one poll interval reloaded %d times, want 1", s.Attempts)
		}

		cancel()
		e := <-first
		if !errors.Is(e, context.Canceled) {
			t.Fatalf("first Run = %v, want context.Canceled", e)
		}
		next := make(chan error, 1)
		go func() { next <- r.Run(context.Background()) }()
		ev := <-reloads
		if ev.Trigger != TriggerPoll {
			t.Fatalf("the next Run's reload was triggered by %s, want %s", ev.Trigger, TriggerPoll)
		}
		stopErr := r.Stop(context.Background())
		if stopErr != nil {
			t.Fatalf("Stop: %v", stopErr)
		}
		nextRunErr := <-next
		if nextRunErr != nil {
			t.Fatalf("next Run = %v, want nil after Stop", nextRunErr)
		}
	})
}

func TestReloader_ConcurrentReloads(t *testing.T) {
	loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			for range 10 {
				_, _ = r.Reload(context.Background())
				_ = r.Config()
			}
		})
	}
	wg.Wait()

	// If we got here without a race or panic, the test passes.
	cfg := r.Config()
	if cfg.Host != "localhost" {
		t.Errorf("Host = %q, want %q", cfg.Host, "localhost")
	}
}
