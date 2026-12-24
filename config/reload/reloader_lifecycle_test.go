package reload

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/clock/clocktest"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/filewatch"
)

// logRecorder is a slog.Handler that keeps every message so a test can wait
// for the reloader to reach a state it only reports through its log.
type logRecorder struct {
	mu       sync.Mutex
	messages []string
	changed  chan struct{}
}

func newLogRecorder() *logRecorder {
	p := &logRecorder{changed: make(chan struct{}, 1)}
	return p
}

func (l *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (l *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return l }

func (l *logRecorder) WithGroup(string) slog.Handler { return l }

func (l *logRecorder) Handle(_ context.Context, rec slog.Record) error {
	var b strings.Builder
	b.WriteString(rec.Message)
	rec.Attrs(func(a slog.Attr) bool {
		b.WriteString(" " + a.String())
		return true
	})
	l.mu.Lock()
	l.messages = append(l.messages, b.String())
	l.mu.Unlock()
	select {
	case l.changed <- struct{}{}:
	default:
	}
	return nil
}

func (l *logRecorder) has(substr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, m := range l.messages {
		if strings.Contains(m, substr) {
			return true
		}
	}
	return false
}

func (l *logRecorder) waitFor(t *testing.T, substr string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for !l.has(substr) {
		select {
		case <-l.changed:
		case <-deadline:
			t.Fatalf("timeout waiting for a log line containing %q", substr)
		}
	}
}

// reloadEvents is an option that sends every successful reload's event to
// the channel it returns.
func reloadEvents[T any]() (Option, <-chan Event[T]) {
	ch := make(chan Event[T], 64)
	reloadOption := WithOnSuccess(func(_ context.Context, ev Event[T]) { ch <- ev })
	return reloadOption, ch
}

// recv waits for a value on ch without moving any clock.
func recv[V any](t *testing.T, ch <-chan V, what string) V {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("timeout waiting for %s", what)
		panic("unreachable")
	}
}

// awaitLog waits for a log line containing substr, firing each debounce the
// file watch arms meanwhile, as receive does.
func awaitLog(t *testing.T, clk *clocktest.Clock, logs *logRecorder, substr string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		changed := clk.Changes()
		if logs.has(substr) {
			return
		}
		due, ok := clk.Debounce()
		if ok {
			clk.Advance(due.Sub(clk.Now()))
			continue
		}
		select {
		case <-logs.changed:
		case <-changed:
		case <-deadline:
			t.Fatalf("timeout waiting for a log line containing %q", substr)
		}
	}
}

// runReloader runs r.Run in the background and stops it at cleanup.
func runReloader[T any](t *testing.T, r *Reloader[T]) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- r.Run(context.Background()) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := r.Stop(ctx)
		if err != nil {
			t.Errorf("Stop: %v", err)
		}
	})
	return done
}

// A manual reload reads port 9000 and is held; the file then
// changes to 9001. The watcher's reload must wait for the manual one and then
// apply 9001, not skip and leave 9000 live.
func TestReloader_FileChangeDuringManualReloadIsApplied(t *testing.T) {
	path := configtest.WriteYAML(t, "port: 9000\n")

	var holdNext atomic.Bool
	entered := make(chan struct{})
	release := make(chan struct{})
	logs := newLogRecorder()
	clk := clocktest.New()
	onReload, reloads := reloadEvents[configtest.PortConfig]()

	loader := config.NewLoader[configtest.PortConfig](
		config.WithFile(path),
		config.WithSkipValidation(),
		config.WithPostLoad(func(context.Context, *configtest.PortConfig) error {
			if holdNext.CompareAndSwap(true, false) {
				close(entered)
				<-release
			}
			return nil
		}),
	)
	r, err := New(t.Context(), loader, slog.New(logs), WithFileWatch(50*time.Millisecond), withClock(clk), onReload)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	armReloader(t, r)
	runReloader(t, r)

	holdNext.Store(true)
	manual := make(chan error, 1)
	go func() {
		_, err := r.Reload(context.Background())
		manual <- err
	}()
	<-entered // the manual reload has read port 9000 and holds the slot

	writeFileErr := os.WriteFile(path, []byte("port: 9001\n"), 0o644)
	if writeFileErr != nil {
		t.Fatal(writeFileErr)
	}
	awaitLog(t, clk, logs, "config reload waiting for the reload in flight trigger=file_change")

	close(release)
	e := <-manual
	if e != nil {
		t.Fatalf("manual reload: %v", e)
	}
	first := recv(t, reloads, "the manual reload")
	assert.Equal(t, TriggerManual, first.Trigger)
	assert.Equal(t, 9000, first.New.Port, "the manual reload read the file before it changed")
	next := clocktest.Receive(t, clk, reloads, "the file-change reload")
	assert.Equal(t, TriggerFileChange, next.Trigger)
	assert.Equal(t, 9001, next.New.Port)
}

// A pending debounce timer dies with Stop: Run stops it before returning, and
// no reload runs.
func TestReloader_StopDuringDebounceDoesNotReload(t *testing.T) {
	path := configtest.WriteYAML(t, "port: 9000\n")
	var changes atomic.Int32
	clk := clocktest.New()
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(path), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithFileWatch(300*time.Millisecond), withClock(clk), WithOnSuccess(func(_ context.Context, ev Event[configtest.PortConfig]) { changes.Add(1) }))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	done := make(chan error, 1)
	armReloader(t, r)
	go func() { done <- r.Run(context.Background()) }()

	err = os.WriteFile(path, []byte("port: 9001\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	clk.AwaitDebounce(t)

	err = r.Stop(context.Background())
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	err = <-done
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	_, armed := clk.Debounce()
	if armed {
		t.Fatal("Run returned with its debounce still armed")
	}

	got := r.Config().Port
	if got != 9000 {
		t.Errorf("Port = %d, want 9000: a reload ran after Stop", got)
	}
	n := changes.Load()
	if n != 0 {
		t.Errorf("OnChange fired %d times after Stop", n)
	}
	s := r.Stats()
	if s.Attempts != 0 {
		t.Errorf("stats = %+v, want no attempts", s)
	}
}

// Stop must not return while a reload that could still fire callbacks is
// running, and nothing may reload after it returns.
func TestReloader_StopWaitsForManualReload(t *testing.T) {
	synctest.Test(t, testStopWaitsForManualReload)
}

func testStopWaitsForManualReload(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var hold atomic.Bool
	var changes atomic.Int32

	loader := config.NewLoader[configtest.PortConfig](
		config.WithSkipValidation(),
		config.WithPostLoad(func(context.Context, *configtest.PortConfig) error {
			if hold.CompareAndSwap(true, false) {
				close(entered)
				<-release
			}
			return nil
		}),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithOnSuccess(func(_ context.Context, ev Event[configtest.PortConfig]) { changes.Add(1) }))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	hold.Store(true)
	manual := make(chan error, 1)
	go func() {
		_, err := r.Reload(context.Background())
		manual <- err
	}()
	<-entered

	short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	stopErr := r.Stop(short)
	if !errors.Is(stopErr, context.DeadlineExceeded) {
		t.Fatalf("Stop with a reload in flight = %v, want context.DeadlineExceeded", stopErr)
	}
	n := changes.Load()
	if n != 0 {
		t.Fatalf("OnChange fired before the held reload was released")
	}

	close(release)
	stopErr = r.Stop(context.Background())
	if stopErr != nil {
		t.Fatalf("Stop: %v", stopErr)
	}
	e := <-manual
	if e != nil {
		t.Fatalf("the in-flight reload should complete: %v", e)
	}
	n = changes.Load()
	if n != 1 {
		t.Fatalf("OnChange fired %d times, want exactly the in-flight reload's 1", n)
	}

	_, reloadErr := r.Reload(context.Background())
	if !errors.Is(reloadErr, ErrStopped) {
		t.Errorf("Reload after Stop = %v, want ErrStopped", reloadErr)
	}
	if errors.Is(ErrStopped, ErrFailed) {
		t.Error("ErrStopped must not read as a reload failure")
	}
	n = changes.Load()
	if n != 1 {
		t.Errorf("OnChange fired after Stop returned")
	}
}

// Stop cancels an automatic reload in flight; the abandoned reload is neither
// a success nor a failure.
func TestReloader_StopCancelsAutomaticReload(t *testing.T) {
	synctest.Test(t, testStopCancelsAutomaticReload)
}

func testStopCancelsAutomaticReload(t *testing.T) {
	var arm atomic.Bool
	entered := make(chan struct{})
	var failures atomic.Int32

	loader := config.NewLoader[configtest.PortConfig](
		config.WithSkipValidation(),
		config.WithSecretPopulator(func(ctx context.Context, _ any) error {
			if arm.CompareAndSwap(true, false) {
				close(entered)
				<-ctx.Done() // a secret backend that only returns on cancellation
				err := ctx.Err()
				return err
			}
			return nil
		}),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithPollInterval(20*time.Millisecond), WithOnError(func(string, error) { failures.Add(1) }))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	arm.Store(true)
	done := make(chan error, 1)
	go func() { done <- r.Run(context.Background()) }()
	<-entered
	before := r.Stats()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = r.Stop(ctx)
	if err != nil {
		t.Fatalf("Stop did not cancel the automatic reload: %v", err)
	}
	err = <-done
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	s := r.Stats()
	if s.Failures != before.Failures || s.Attempts != before.Attempts {
		t.Errorf("stats moved from %+v to %+v: an abandoned reload must not count", before, s)
	}
	n := failures.Load()
	if n != 0 {
		t.Errorf("OnReloadError fired %d times for an abandoned reload", n)
	}
}

func TestReload_AbandonedByContextIsNotAFailure(t *testing.T) {
	synctest.Test(t, testAbandonedByContextIsNotAFailure)
}

func testAbandonedByContextIsNotAFailure(t *testing.T) {
	var arm atomic.Bool
	var failures atomic.Int32
	loader := config.NewLoader[configtest.PortConfig](
		config.WithSkipValidation(),
		config.WithSecretPopulator(func(ctx context.Context, _ any) error {
			if arm.Load() {
				<-ctx.Done()
				err := ctx.Err()
				return err
			}
			return nil
		}),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithOnError(func(string, error) { failures.Add(1) }))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	arm.Store(true)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = r.Reload(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if errors.Is(err, ErrFailed) {
		t.Error("an abandoned reload must not read as ErrFailed")
	}
	s := r.Stats()
	if s.Attempts != 0 {
		t.Errorf("stats = %+v, want no attempts", s)
	}
	n := failures.Load()
	if n != 0 {
		t.Errorf("OnReloadError fired %d times", n)
	}
}

func TestReloader_StartAfterStopReturnsImmediately(t *testing.T) {
	synctest.Test(t, testRunAfterStopReturnsImmediately)
}

func testRunAfterStopReturnsImmediately(t *testing.T) {
	loader := config.NewLoader[configtest.PortConfig](config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithPollInterval(time.Millisecond))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = r.Stop(context.Background())
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- r.Run(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run after Stop = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run ran after Stop")
	}
	s := r.Stats()
	if s.Attempts != 0 {
		t.Errorf("stats = %+v, want no attempts", s)
	}
}

// portProvider is a koanf provider whose value the test changes, standing in
// for a source the reloader cannot watch (a replicated store, an API).
type portProvider struct{ port atomic.Int64 }

func (p *portProvider) Read() (map[string]any, error) {
	entries := map[string]any{"port": int(p.port.Load())}
	return entries, nil
}

func (p *portProvider) ReadBytes() ([]byte, error) {
	err := errors.New("portProvider: Read only")
	return nil, err
}

func TestReloader_SourceChangedWithoutWatchers(t *testing.T) {
	synctest.Test(t, testSourceChangedWithoutWatchers)
}

func testSourceChangedWithoutWatchers(t *testing.T) {
	src := &portProvider{}
	src.port.Store(9000)
	loader := config.NewLoader[configtest.PortConfig](config.WithOverrideProvider(src, nil), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// A request made before Run is served once Run runs.
	src.port.Store(9001)
	r.SourceChanged()
	done := make(chan error, 1)
	go func() { done <- r.Run(context.Background()) }()

	synctest.Wait()
	got := r.Config().Port
	if got != 9001 {
		t.Errorf("Port = %d, want the pre-Run request served", got)
	}
	s := r.Stats()
	if s.Attempts != 1 || s.LastTrigger != TriggerSourceChanged {
		t.Errorf("stats = %+v, want one %s reload", s, TriggerSourceChanged)
	}

	err = r.Stop(context.Background())
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	err = <-done
	if err != nil {
		t.Errorf("Run = %v, want nil after Stop", err)
	}
	r.SourceChanged() // after Stop: ignored, must not block
}

// The race a cluster-config listener has with Reload: a change
// committed while a reload is in flight — after it read the source — is lost
// when the second trigger is turned away. SourceChanged must apply it.
func TestReloader_SourceChangedDuringReloadIsApplied(t *testing.T) {
	synctest.Test(t, testSourceChangedDuringReloadIsApplied)
}

func testSourceChangedDuringReloadIsApplied(t *testing.T) {
	src := &portProvider{}
	src.port.Store(9000)
	var hold atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})

	loader := config.NewLoader[configtest.PortConfig](
		config.WithOverrideProvider(src, nil),
		config.WithSkipValidation(),
		config.WithPostLoad(func(context.Context, *configtest.PortConfig) error {
			if hold.CompareAndSwap(true, false) {
				close(entered)
				<-release
			}
			return nil
		}),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	runReloader(t, r)

	hold.Store(true)
	manual := make(chan error, 1)
	go func() {
		_, err := r.Reload(context.Background())
		manual <- err
	}()
	<-entered // the manual reload has read 9000

	src.port.Store(9001)
	r.SourceChanged()
	close(release)
	e := <-manual
	if e != nil {
		t.Fatalf("manual reload: %v", e)
	}
	synctest.Wait()
	got := r.Config().Port
	if got != 9001 {
		t.Errorf("Port = %d, want the change committed mid-reload", got)
	}
	s := r.Stats()
	if s.Attempts != 2 || s.LastTrigger != TriggerSourceChanged {
		t.Errorf("stats = %+v, want the manual reload then one %s reload", s, TriggerSourceChanged)
	}
}

// A burst of requests while a reload runs collapses into one more reload.
func TestReloader_SourceChangedCoalesces(t *testing.T) {
	synctest.Test(t, testSourceChangedCoalesces)
}

func testSourceChangedCoalesces(t *testing.T) {
	src := &portProvider{}
	var hold atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	loader := config.NewLoader[configtest.PortConfig](
		config.WithOverrideProvider(src, nil),
		config.WithSkipValidation(),
		config.WithPostLoad(func(context.Context, *configtest.PortConfig) error {
			if hold.CompareAndSwap(true, false) {
				close(entered)
				<-release
			}
			return nil
		}),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	runReloader(t, r)

	hold.Store(true)
	r.SourceChanged()
	<-entered // the first request's reload is running
	for range 50 {
		r.SourceChanged()
	}
	close(release)

	synctest.Wait()
	got := r.Stats().Attempts
	if got != 2 {
		t.Errorf("Attempts = %d, want 2: fifty requests during one reload are one follow-up", got)
	}
}

// Files created steadily next to the config file cannot hold the debounce
// open forever: with one every half window, the change still applies no later
// than ten windows after the burst began. Each is a new name, which every
// backend reports; kqueue can miss the first write to a file it has only just
// begun to watch. That it fires at the bound and not before is asserted on
// the file watch itself, where no late event can end a burst early.
func TestReloader_BusyDirectoryCannotStarveAFileChange(t *testing.T) {
	const debounce = 50 * time.Millisecond
	path := configtest.WriteYAML(t, "port: 9000\n")
	clk := clocktest.New()
	onReload, reloads := reloadEvents[configtest.PortConfig]()
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(path), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithFileWatch(debounce), withClock(clk), onReload)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	armReloader(t, r)
	runReloader(t, r)

	err = os.WriteFile(path, []byte("port: 9001\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	clk.AwaitDebounce(t)
	began := clk.Now()
	for i := range 2*filewatch.MaxDebounceWindows - 1 {
		armed := clk.ResetCount()
		sibling := filepath.Join(filepath.Dir(path), "busy-"+strconv.Itoa(i)+".log")
		err = os.WriteFile(sibling, nil, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		clk.Await(t, "the sibling file to re-arm the debounce", func() bool {
			cond := clk.ResetCount() > armed
			return cond
		})
		clk.Advance(debounce / 2)
	}
	clk.Advance(debounce / 2)

	ev := recv(t, reloads, "the file change")
	assert.Equal(t, TriggerFileChange, ev.Trigger)
	assert.Equal(t, 9001, ev.New.Port)
	bound := began.Add(filewatch.MaxDebounceWindows * debounce).UTC()
	at := ev.Result.Snapshot.Stats.LastSuccess
	if at.After(bound) {
		t.Errorf("the change applied %v after the burst began, past its %v bound", at.Sub(began), bound.Sub(began))
	}
}
