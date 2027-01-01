package reload

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/clock"
	"github.com/ashtonian/pkg/config/internal/clock/clocktest"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// A reload whose context ends — before it starts, or inside a post-load hook
// that then returns nil — publishes nothing, counts as no attempt and fires no
// callback.
func TestReload_CancelledContextPublishesNothing(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	write := func(port string) {
		err := os.WriteFile(file, []byte("port: "+port+"\n"), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}
	write("9000")
	var cancelInHook context.CancelFunc
	callbacks := 0
	loader := config.NewLoader[configtest.ListenConfig](
		config.WithFile(file),
		config.WithSkipValidation(),
		config.WithPostLoad(func(context.Context, *configtest.ListenConfig) error {
			if cancelInHook != nil {
				cancelInHook()
			}
			return nil
		}),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithOnSuccess(func(_ context.Context, ev Event[configtest.ListenConfig]) { callbacks++ }))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop(context.Background())
	write("9001")

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = r.Reload(cancelled)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrFailed) {
		t.Fatalf("Reload with a cancelled context = %v, want context.Canceled and not ErrFailed", err)
	}

	hookCtx, cancel := context.WithCancel(context.Background())
	cancelInHook = cancel
	_, err = r.Reload(hookCtx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Reload cancelled inside the post-load hook = %v, want context.Canceled", err)
	}
	cancelInHook = nil

	got := r.Config().Port
	if got != 9000 {
		t.Errorf("an abandoned reload published port %d", got)
	}
	s := r.Stats()
	if s.Attempts != 0 || callbacks != 0 {
		t.Errorf("abandoned reloads counted %d attempts and fired %d callbacks", s.Attempts, callbacks)
	}
}

// stageCounts counts the calls a load makes into the caller's code.
type stageCounts struct {
	base, environ, override, decodeHook, secrets, postLoad, validator int
}

type cancelCfg struct {
	Port int `config:"port"`
}

type countingValidator struct{ calls *int }

func (v countingValidator) Struct(any) error { *v.calls++; return nil }

// stagedOptions builds a load that touches every caller-supplied stage,
// counting each call, and runs midway when the base provider reads.
func stagedOptions[T any](t *testing.T, n *stageCounts, midway func()) []config.Option {
	t.Helper()
	provider := func(count *int, data map[string]any, then func()) config.ContextProvider {
		p, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
			*count++
			if then != nil {
				then()
			}
			return data, nil
		}, "")
		require.NoError(t, err)
		return p
	}
	opts := []config.Option{
		config.WithBaseProvider(provider(&n.base, map[string]any{"port": 1}, midway), nil),
		config.WithEnvPrefix("APP"),
		config.WithEnviron(func() []string {
			n.environ++
			environ := []string{"APP_PORT=2"}
			return environ
		}),
		config.WithOverrideProvider(provider(&n.override, map[string]any{"port": 3}, nil), nil),
		config.WithDecodeHook(func(from, to reflect.Type, data any) (any, error) { n.decodeHook++; return data, nil }),
		config.WithSecretPopulator(func(context.Context, any) error { n.secrets++; return nil }),
		config.WithPostLoad(func(context.Context, *T) error { n.postLoad++; return nil }),
		config.WithValidator(countingValidator{&n.validator}),
	}
	return opts
}

var errShutdown = errors.New("shutting down")

// A reloader whose construction context has ended, or ends while the first
// config loads, is not built: its loader does not run, or what it returns
// is neither applied nor published. A live context publishes generation 1.
func TestNewReloader_EndedContextPublishesNothing(t *testing.T) {
	applied := 0
	applier := WithApplier(Applier[cancelCfg]{Name: "port", Prefixes: []string{"port"}, ApplyInitial: true,
		Apply: func(context.Context, ApplyEvent[cancelCfg]) (ApplyResult, error) {
			applied++
			return ApplyResult{}, nil
		}})
	ended, cancel := context.WithCancelCause(context.Background())
	cancel(errShutdown)

	loads := 0
	load := func(context.Context) (*cancelCfg, error) {
		loads++
		cfg := &cancelCfg{Port: 1}
		return cfg, nil
	}
	r, err := NewFunc(ended, load, configtest.DiscardLogger(), applier)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, errShutdown)
	assert.Nil(t, r)
	assert.Zero(t, loads)

	var n stageCounts
	loader := config.NewLoader[cancelCfg](stagedOptions[cancelCfg](t, &n, nil)...)
	built, err := New(ended, loader, configtest.DiscardLogger(), applier)
	require.ErrorIs(t, err, errShutdown)
	assert.Nil(t, built)
	assert.Equal(t, stageCounts{}, n)

	midway, cancel := context.WithCancelCause(context.Background())
	r, err = NewFunc(midway, func(context.Context) (*cancelCfg, error) {
		cancel(errShutdown)
		cfg := &cancelCfg{Port: 1}
		return cfg, nil
	}, configtest.DiscardLogger(), applier)
	require.ErrorIs(t, err, errShutdown)
	require.NotErrorIs(t, err, ErrFailed)
	assert.Nil(t, r)
	assert.Zero(t, applied, "a candidate loaded as the context ended is not applied")

	midway, cancel = context.WithCancelCause(context.Background())
	stopping := WithApplier(Applier[cancelCfg]{Name: "first", Prefixes: []string{"port"}, ApplyInitial: true,
		Apply: func(context.Context, ApplyEvent[cancelCfg]) (ApplyResult, error) {
			cancel(errShutdown)
			return ApplyResult{}, nil
		}})
	r, err = NewFunc(midway, load, configtest.DiscardLogger(), stopping)
	require.ErrorIs(t, err, errShutdown)
	assert.Nil(t, r, "applied as the context ended, still not published")
	var abandoned *AbandonedApplyError
	require.ErrorAs(t, err, &abandoned)
	assert.Equal(t, []string{"first"}, abandoned.Applied, "the applier that applied it is named for rollback")
	require.ErrorContains(t, err, "after appliers first applied it")

	type twoKeys struct {
		Port int    `config:"port"`
		Host string `config:"host"`
	}
	midway, cancel = context.WithCancelCause(context.Background())
	later := 0
	r2, err := NewFunc(midway, func(context.Context) (*twoKeys, error) {
		cfg := &twoKeys{Port: 1, Host: "h"}
		return cfg, nil
	}, configtest.DiscardLogger(),
		WithApplier(Applier[twoKeys]{Name: "ports", Prefixes: []string{"port"}, ApplyInitial: true,
			Apply: func(context.Context, ApplyEvent[twoKeys]) (ApplyResult, error) {
				cancel(errShutdown)
				return ApplyResult{}, nil
			}}),
		WithApplier(Applier[twoKeys]{Name: "hosts", Prefixes: []string{"host"}, ApplyInitial: true,
			Apply: func(context.Context, ApplyEvent[twoKeys]) (ApplyResult, error) {
				later++
				return ApplyResult{}, nil
			}}))
	require.ErrorIs(t, err, errShutdown)
	assert.Nil(t, r2)
	assert.Zero(t, later, "no applier starts once the context ends")
	require.ErrorAs(t, err, &abandoned)
	assert.Equal(t, []string{"ports"}, abandoned.Applied)

	r, err = NewFunc(t.Context(), load, configtest.DiscardLogger(), applier)
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.Background()) })
	assert.Equal(t, uint64(1), r.Snapshot().Generation)
	assert.Equal(t, 1, r.Config().Port)
	assert.Equal(t, 1, applied)
	assert.Zero(t, r.Stats().Attempts, "the first load is not a reload")
}

// An ApplyInitial applier that fails as the context ends leaves the first
// load abandoned, not merely unapplied: the error wraps why the context
// ended and names the appliers that did apply it for rollback, beside the
// failures. Nothing was published, and neither part says otherwise.
func TestNewReloader_ApplierFailingAsTheContextEndsIsAbandoned(t *testing.T) {
	type keys struct {
		Port int    `config:"port"`
		Host string `config:"host"`
	}
	loader := func(context.Context) (*keys, error) {
		cfg := &keys{Port: 1, Host: "h"}
		return cfg, nil
	}
	applier := func(name, prefix string, apply func() error) Option {
		applier := WithApplier(Applier[keys]{Name: name, Prefixes: []string{prefix}, ApplyInitial: true,
			Apply: func(context.Context, ApplyEvent[keys]) (ApplyResult, error) {
				err := apply()
				return ApplyResult{}, err
			}})
		return applier
	}
	for _, tc := range []struct {
		name    string
		applied string
		failed  string
		build   func(cancel context.CancelCauseFunc) []Option
	}{
		{"the last fails as it ends the context", "ports", "hosts", func(cancel context.CancelCauseFunc) []Option {
			opts := []Option{
				applier("ports", "port", func() error { return nil }),
				applier("hosts", "host", func() error {
					cancel(errShutdown)
					err := errors.New("host sink closed")
					return err
				}),
			}
			return opts
		}},
		{"an earlier one failed, the last ends the context", "hosts", "ports", func(cancel context.CancelCauseFunc) []Option {
			opts := []Option{
				applier("ports", "port", func() error {
					err := errors.New("port sink closed")
					return err
				}),
				applier("hosts", "host", func() error { cancel(errShutdown); return nil }),
			}
			return opts
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			r, err := NewFunc(ctx, loader, configtest.DiscardLogger(), tc.build(cancel)...)
			assert.Nil(t, r)
			require.ErrorIs(t, err, context.Canceled)
			require.ErrorIs(t, err, errShutdown)
			require.NotErrorIs(t, err, ErrFailed)
			var abandoned *AbandonedApplyError
			require.ErrorAs(t, err, &abandoned)
			assert.Equal(t, []string{tc.applied}, abandoned.Applied)
			require.ErrorIs(t, err, ErrApply)
			var failed *ApplyError
			require.ErrorAs(t, err, &failed)
			require.Len(t, failed.Failures, 1)
			assert.Equal(t, tc.failed, failed.Failures[0].Applier)
			assert.True(t, failed.Initial)
			assert.Contains(t, err.Error(), "sink closed")
			assert.NotContains(t, err.Error(), "configuration published")
		})
	}
}

var errUnavailable = errors.New("secret store: 503")

// remoteStore is a source a test makes hang or fail. Its reads take the
// load's context, as a store's client does.
type remoteStore struct {
	port  atomic.Int64
	reads atomic.Int64
	// hung has a read block until its context ends, as a client that sets no
	// deadline of its own does.
	hung atomic.Bool
	// down has a read fail as a store does in passing.
	down atomic.Bool
}

func newRemoteStore(port int64) *remoteStore {
	store := &remoteStore{}
	store.port.Store(port)
	return store
}

func (s *remoteStore) loader(t *testing.T) *config.Loader[configtest.PortConfig] {
	t.Helper()
	provider, err := config.NewMapProvider(func(ctx context.Context) (map[string]any, error) {
		s.reads.Add(1)
		if s.hung.Load() {
			<-ctx.Done()
			err := ctx.Err()
			return nil, err
		}
		if s.down.Load() {
			return nil, errUnavailable
		}
		entries := map[string]any{"port": int(s.port.Load())}
		return entries, nil
	}, "")
	require.NoError(t, err)
	loader := config.NewLoader[configtest.PortConfig](config.WithOverrideProvider(provider, nil), config.WithSkipValidation())
	return loader
}

// reloadFailure is one failure WithOnError reported, and when.
type reloadFailure struct {
	trigger string
	err     error
	at      time.Time
	// ctxErr is the error of the context the callback was given.
	ctxErr error
}

// reloadFailures records every failure a reloader reports.
type reloadFailures struct {
	mu   sync.Mutex
	seen []reloadFailure
}

func (f *reloadFailures) option() Option {
	option := WithOnError(func(ctx context.Context, trigger string, err error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.seen = append(f.seen, reloadFailure{trigger: trigger, err: err, at: time.Now(), ctxErr: ctx.Err()})
	})
	return option
}

func (f *reloadFailures) all() []reloadFailure {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := append([]reloadFailure(nil), f.seen...)
	return seen
}

// stopRun stops r and waits for the Run that done reports.
func stopRun[T any](t *testing.T, r *Reloader[T], done <-chan error) {
	t.Helper()
	require.NoError(t, r.Stop(t.Context()))
	require.NoError(t, <-done)
}

// An automatic reload whose source never answers ends at the reload timeout:
// the config stays, the attempt is counted and reported as ErrTimeout, and
// the next trigger reloads.
func TestReloader_AutomaticReloadEndsAtItsDeadline(t *testing.T) {
	synctest.Test(t, testAutomaticReloadEndsAtItsDeadline)
}

func testAutomaticReloadEndsAtItsDeadline(t *testing.T) {
	store := newRemoteStore(9000)
	var failures reloadFailures
	var logs safeBuffer
	r, err := New(t.Context(), store.loader(t), slog.New(slog.NewTextHandler(&logs, nil)), failures.option())
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- r.Run(context.Background()) }()

	store.port.Store(9001)
	store.hung.Store(true)
	began := time.Now()
	r.SourceChanged()
	synctest.Wait()
	assert.Equal(t, int64(2), store.reads.Load(), "the reload is in the store's read")
	assert.Zero(t, r.Stats().Attempts)

	time.Sleep(DefaultReloadTimeout)
	synctest.Wait()
	seen := failures.all()
	require.Len(t, seen, 1)
	assert.Equal(t, TriggerSourceChanged, seen[0].trigger)
	assert.Equal(t, DefaultReloadTimeout, seen[0].at.Sub(began))
	require.ErrorIs(t, seen[0].ctxErr, context.Canceled, "the callback gets the context the deadline ended")
	require.ErrorIs(t, seen[0].err, ErrFailed)
	require.ErrorIs(t, seen[0].err, ErrTimeout)
	require.ErrorIs(t, seen[0].err, context.DeadlineExceeded)
	require.NotErrorIs(t, seen[0].err, context.Canceled, "what the load said as it ended is text, not a cause")
	require.NotErrorIs(t, seen[0].err, config.ErrSource)
	require.EqualError(t, seen[0].err, "config reload: config timeout after 30s: loading override provider 0: config source: context canceled")
	assert.Equal(t, config.KindTimeout, config.Diagnose(seen[0].err).Kind)

	snapshot := r.Snapshot()
	assert.Equal(t, 9000, snapshot.Config.Port, "the config stays")
	assert.Equal(t, uint64(1), snapshot.Generation)
	assert.Equal(t, uint64(1), snapshot.Stats.Attempts)
	assert.Equal(t, uint64(1), snapshot.Stats.Failures)
	assert.Equal(t, TriggerSourceChanged, snapshot.Stats.LastTrigger)
	require.NotNil(t, snapshot.Stats.LastError)
	assert.Equal(t, config.KindTimeout, snapshot.Stats.LastError.Kind)
	assert.Contains(t, logs.String(), `msg="config reload failed" trigger=source_changed retry_in=1s`)

	store.hung.Store(false)
	r.SourceChanged()
	synctest.Wait()
	assert.Equal(t, 9001, r.Config().Port, "the next trigger reloads")
	stats := r.Stats()
	assert.Equal(t, uint64(1), stats.Successes)
	assert.Nil(t, stats.LastError)

	reads := store.reads.Load()
	time.Sleep(time.Hour)
	synctest.Wait()
	assert.Equal(t, reads, store.reads.Load(), "the reload that succeeded ended the retries")
	stopRun(t, r, done)
}

// WithReloadTimeout(0) leaves an automatic reload unbounded, and Stop still
// abandons it without a verdict.
func TestReloader_NoDeadlineWhenTheTimeoutIsZero(t *testing.T) {
	synctest.Test(t, testNoDeadlineWhenTheTimeoutIsZero)
}

func testNoDeadlineWhenTheTimeoutIsZero(t *testing.T) {
	store := newRemoteStore(9000)
	var failures reloadFailures
	r, err := New(t.Context(), store.loader(t), configtest.DiscardLogger(), WithReloadTimeout(0), failures.option())
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- r.Run(context.Background()) }()

	store.hung.Store(true)
	r.SourceChanged()
	time.Sleep(24 * time.Hour)
	synctest.Wait()
	assert.Equal(t, int64(2), store.reads.Load(), "the reload is still in the store's read")
	assert.Zero(t, r.Stats().Attempts)

	stopRun(t, r, done)
	assert.Zero(t, r.Stats().Attempts, "a reload Stop ended reaches no verdict")
	assert.Empty(t, failures.all())
}

// A deadline or a retry wait the reloader cannot keep fails construction.
func TestNew_RefusesTimesItCannotKeep(t *testing.T) {
	tests := []struct {
		name   string
		option Option
		ok     bool
	}{
		{name: "a negative reload timeout", option: WithReloadTimeout(-time.Second)},
		{name: "a negative poll interval", option: WithPollInterval(-time.Second)},
		{name: "a negative retry wait", option: WithRetry(-time.Second, time.Minute)},
		{name: "a first retry wait of zero with a longest", option: WithRetry(0, time.Minute)},
		{name: "a longest retry wait of zero", option: WithRetry(time.Second, 0)},
		{name: "a longest retry wait below the first", option: WithRetry(time.Minute, time.Second)},
		{name: "no reload timeout", option: WithReloadTimeout(0), ok: true},
		{name: "no polling", option: WithPollInterval(0), ok: true},
		{name: "no retries", option: WithRetry(0, 0), ok: true},
		{name: "one retry wait", option: WithRetry(time.Second, time.Second), ok: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(t.Context(), newRemoteStore(9000).loader(t), configtest.DiscardLogger(), tt.option)
			if tt.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, config.ErrOption)
		})
	}
}

func TestNew_RefusesANilCallback(t *testing.T) {
	for name, option := range map[string]Option{"WithOnSuccess": WithOnSuccess[configtest.PortConfig](nil), "WithOnError": WithOnError(nil)} {
		store := newRemoteStore(9000)
		_, err := New(t.Context(), store.loader(t), configtest.DiscardLogger(), option)
		require.ErrorIs(t, err, config.ErrOption, name)
		require.ErrorContains(t, err, name)
		assert.Zero(t, store.reads.Load(), "%s: no source is read", name)
	}
}

// A manual Reload keeps its caller's context: the reload timeout does not
// end it, and one that fails is returned to its caller and not tried again.
func TestReload_ManualReloadHasNoDeadlineAndNoRetry(t *testing.T) {
	synctest.Test(t, testManualReloadHasNoDeadlineAndNoRetry)
}

func testManualReloadHasNoDeadlineAndNoRetry(t *testing.T) {
	store := newRemoteStore(9000)
	var failures reloadFailures
	r, err := New(t.Context(), store.loader(t), configtest.DiscardLogger(), failures.option())
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- r.Run(context.Background()) }()

	const patience = 10 * DefaultReloadTimeout
	store.hung.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	began := time.Now()
	_, err = r.Reload(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotErrorIs(t, err, ErrFailed)
	require.NotErrorIs(t, err, ErrTimeout)
	assert.Equal(t, patience, time.Since(began), "the caller's context ended it, not the reload timeout")
	assert.Zero(t, r.Stats().Attempts)

	store.hung.Store(false)
	store.down.Store(true)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrFailed)
	require.ErrorIs(t, err, config.ErrSource)
	reads := store.reads.Load()
	time.Sleep(time.Hour)
	synctest.Wait()
	assert.Equal(t, reads, store.reads.Load(), "a manual reload that failed is not tried again")
	assert.Len(t, failures.all(), 1)
	stopRun(t, r, done)
}

// The reload timeout covers the appliers, which run once the config is
// published. An expiry there is not ErrTimeout, whose config stays: the
// config is live, and the appliers report what they did not apply.
func TestReloader_DeadlineAfterPublishingIsTheAppliers(t *testing.T) {
	synctest.Test(t, testDeadlineAfterPublishingIsTheAppliers)
}

func testDeadlineAfterPublishingIsTheAppliers(t *testing.T) {
	var host atomic.Pointer[string]
	first := "a.example.com"
	host.Store(&first)
	provider, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		entries := map[string]any{"host": *host.Load(), "port": len(*host.Load())}
		return entries, nil
	}, "")
	require.NoError(t, err)
	loader := config.NewLoader[configtest.ListenConfig](config.WithOverrideProvider(provider, nil), config.WithSkipValidation())

	slow := WithApplier(Applier[configtest.ListenConfig]{Name: "host", Prefixes: []string{"host"},
		Apply: func(ctx context.Context, _ ApplyEvent[configtest.ListenConfig]) (ApplyResult, error) {
			<-ctx.Done()
			cause := context.Cause(ctx)
			return ApplyResult{}, cause
		}})
	var called atomic.Bool
	next := WithApplier(Applier[configtest.ListenConfig]{Name: "port", Prefixes: []string{"port"},
		Apply: func(context.Context, ApplyEvent[configtest.ListenConfig]) (ApplyResult, error) {
			called.Store(true)
			return ApplyResult{}, nil
		}})
	var failures reloadFailures
	var logs safeBuffer
	r, err := New(t.Context(), loader, slog.New(slog.NewTextHandler(&logs, nil)), slow, next, failures.option())
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- r.Run(context.Background()) }()

	second := "bb.example.com"
	host.Store(&second)
	r.SourceChanged()
	time.Sleep(DefaultReloadTimeout)
	synctest.Wait()

	snapshot := r.Snapshot()
	assert.Equal(t, second, snapshot.Config.Host, "the config was published before the deadline passed")
	assert.Equal(t, uint64(2), snapshot.Generation)
	assert.Equal(t, uint64(1), snapshot.Stats.Successes)
	assert.Zero(t, snapshot.Stats.Failures)
	assert.Empty(t, failures.all(), "a published config is not a failed reload")
	assert.False(t, called.Load())
	require.Len(t, snapshot.Appliers, 2)
	require.NotNil(t, snapshot.Appliers[0].LastError)
	assert.Equal(t, config.KindApply, snapshot.Appliers[0].LastError.Kind)
	assert.Contains(t, snapshot.Appliers[0].LastError.Message, "the reload deadline of 30s passed")
	require.NotNil(t, snapshot.Appliers[1].LastError)
	assert.Contains(t, snapshot.Appliers[1].LastError.Message, "not called")
	assert.Contains(t, logs.String(), "config published but not fully applied")
	assert.NotContains(t, logs.String(), "config timeout")
	stopRun(t, r, done)
}

// heldProvider is a provider whose reads take no context: each blocks until
// the test releases it.
type heldProvider struct {
	reads   atomic.Int64
	release chan struct{}
}

func (p *heldProvider) Read() (map[string]any, error) {
	p.reads.Add(1)
	<-p.release
	entries := map[string]any{"port": 9000}
	return entries, nil
}

func (*heldProvider) ReadBytes() ([]byte, error) {
	err := errors.New("not used")
	return nil, err
}

// A provider whose Read takes no context is bounded too: the reload stops
// waiting at its deadline and leaves the read running. Until that read
// returns, each reload fails at once without calling the provider again, and
// Stop does not wait for it.
func TestReloader_PlainProviderIsNotReadTwiceAtOnce(t *testing.T) {
	synctest.Test(t, testPlainProviderIsNotReadTwiceAtOnce)
}

func testPlainProviderIsNotReadTwiceAtOnce(t *testing.T) {
	provider := &heldProvider{release: make(chan struct{}, 1)}
	provider.release <- struct{}{} // the first load's read
	loader := config.NewLoader[configtest.PortConfig](config.WithOverrideProvider(provider, nil), config.WithSkipValidation())
	var failures reloadFailures
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), failures.option())
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- r.Run(context.Background()) }()

	r.SourceChanged()
	time.Sleep(DefaultReloadTimeout)
	synctest.Wait()
	seen := failures.all()
	require.Len(t, seen, 1)
	require.ErrorIs(t, seen[0].err, ErrTimeout)
	require.EqualError(t, seen[0].err, "config reload: config timeout after 30s: loading override provider 0: its read has not returned: context canceled: the reload deadline of 30s passed")
	assert.Equal(t, int64(2), provider.reads.Load())

	time.Sleep(DefaultRetryInitial)
	synctest.Wait()
	seen = failures.all()
	require.Len(t, seen, 2)
	assert.Equal(t, TriggerRetry, seen[1].trigger)
	assert.Equal(t, DefaultRetryInitial, seen[1].at.Sub(seen[0].at), "it fails at once, not at a deadline of its own")
	require.ErrorIs(t, seen[1].err, ErrTimeout)
	require.EqualError(t, seen[1].err, "config reload: loading override provider 0: config timeout: its read for an earlier load has not returned")
	assert.Equal(t, int64(2), provider.reads.Load(), "the provider is not called while its read is out")

	stopRun(t, r, done)
	provider.release <- struct{}{} // the read left behind, so the bubble can end
}

// The deadline and the retry keep the reloader's clock: only moving it ends
// the reload and brings the retry.
func TestReloader_DeadlineAndRetryKeepTheReloadersClock(t *testing.T) {
	store := newRemoteStore(9000)
	clk := clocktest.New()
	failed := make(chan error, 4)
	onReload, reloads := reloadEvents[configtest.PortConfig]()
	r, err := New(t.Context(), store.loader(t), configtest.DiscardLogger(), withClock(clk), onReload,
		WithOnError(func(_ context.Context, _ string, err error) { failed <- err }))
	require.NoError(t, err)
	runReloader(t, r)

	store.port.Store(9001)
	store.hung.Store(true)
	r.SourceChanged()
	clk.Await(t, "the reload to start under its deadline", func() bool {
		_, armed := clk.Due(clock.Deadline)
		return armed
	})
	clk.Advance(DefaultReloadTimeout)
	err = recv(t, failed, "the reload to end at its deadline")
	require.ErrorIs(t, err, ErrTimeout)

	store.hung.Store(false)
	clk.Await(t, "the retry to wait", func() bool {
		_, armed := clk.Due(clock.Retry)
		return armed
	})
	clk.Advance(DefaultRetryInitial)
	ev := recv(t, reloads, "the retry")
	assert.Equal(t, TriggerRetry, ev.Trigger)
	assert.Equal(t, 9001, ev.New.Port)
}
