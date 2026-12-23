package reload

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// armWaitsForReload is what Arm logs once it holds the arming lock and waits
// for the reload in flight before comparing the files with the last load.
const armWaitsForReload = "config reload waiting for the reload in flight trigger=file_change"

// Stop releases triggers Arm set up for a Start that never ran; after Stop,
// Arm refuses and Start returns at once.
func TestArm_StopReleasesUnservedTriggers(t *testing.T) {
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(configtest.WriteYAML(t, "port: 9000\n")), config.WithSkipValidation())
	r, err := New(t.Context(), loader, WithFileWatch(0))
	if err != nil {
		t.Fatal(err)
	}
	armReloader(t, r)
	r.armSem <- struct{}{}
	watch := r.armed.watch
	<-r.armSem

	err = r.Stop(context.Background())
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case _, open := <-watch.Watcher.Events:
		if open {
			t.Fatal("the armed file watch delivered an event after Stop")
		}
	case <-time.After(time.Second):
		t.Fatal("Stop left the armed file watch open")
	}
	err = r.Arm(t.Context())
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("Arm after Stop = %v, want ErrStopped", err)
	}
	err = r.Run(t.Context())
	if err != nil {
		t.Fatalf("Start after Stop = %v, want nil", err)
	}
}

// Start serves the triggers Arm set up, and Arm while they are served, or a
// second Arm before Start, sets up nothing more.
func TestArm_StartServesWhatArmSetUp(t *testing.T) {
	logs := newLogRecorder()
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(configtest.WriteYAML(t, "port: 9000\n")), config.WithSkipValidation(), config.WithLogger(slog.New(logs)))
	r, err := New(t.Context(), loader, WithFileWatch(0))
	if err != nil {
		t.Fatal(err)
	}
	armed := func() (*triggers, bool) {
		r.armSem <- struct{}{}
		defer func() { <-r.armSem }()
		running := r.running.Load()
		return r.armed, running
	}

	armReloader(t, r)
	first, _ := armed()
	armReloader(t, r)
	again, _ := armed()
	if again != first {
		t.Fatal("a second Arm set up a second set of triggers")
	}

	runReloader(t, r)
	logs.waitFor(t, "config reloader started")
	tr, running := armed()
	if tr != nil || !running {
		t.Fatalf("Run did not take the armed triggers (armed %v, running %v)", tr != nil, running)
	}
	armReloader(t, r)
	tr, running = armed()
	if tr != nil || !running {
		t.Fatalf("Arm while Run serves set up triggers no Run serves (armed %v, running %v)", tr != nil, running)
	}
}

// An Arm queued behind another — itself waiting out a manual reload — gives
// up when its own context ends, instead of waiting past it and then
// reporting success.
func TestArm_QueuedArmHonoursItsContext(t *testing.T) {
	var hold atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	logs := newLogRecorder()
	loader := config.NewLoader[configtest.PortConfig](
		config.WithFile(configtest.WriteYAML(t, "port: 9000\n")),
		config.WithSkipValidation(),
		config.WithLogger(slog.New(logs)),
		config.WithPostLoad(func(context.Context, *configtest.PortConfig) error {
			if hold.Load() {
				close(entered)
				<-release
			}
			return nil
		}),
	)
	r, err := New(t.Context(), loader, WithFileWatch(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	hold.Store(true)
	manual := make(chan error, 1)
	go func() { _, err := r.Reload(context.Background()); manual <- err }()
	<-entered

	first := make(chan error, 1)
	go func() { first <- r.Arm(context.Background()) }()
	logs.waitFor(t, armWaitsForReload)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	armErr := r.Arm(ctx)
	if !errors.Is(armErr, context.DeadlineExceeded) {
		t.Fatalf("queued Arm = %v, want its deadline", armErr)
	}

	close(release)
	e := <-manual
	if e != nil {
		t.Fatal(e)
	}
	firstArmErr := <-first
	if firstArmErr != nil {
		t.Fatalf("first Arm: %v", firstArmErr)
	}
	stopErr := r.Stop(context.Background())
	if stopErr != nil {
		t.Fatal(stopErr)
	}
}

// Stop does not wait on the arming lock past its context: an Arm holding it
// while it waits out a manual reload holds Stop up only within ctx.
func TestStop_BoundedWhileArmWaits(t *testing.T) {
	var hold atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	logs := newLogRecorder()
	loader := config.NewLoader[configtest.PortConfig](
		config.WithFile(configtest.WriteYAML(t, "port: 9000\n")),
		config.WithSkipValidation(),
		config.WithLogger(slog.New(logs)),
		config.WithPostLoad(func(context.Context, *configtest.PortConfig) error {
			if hold.Load() {
				close(entered)
				<-release
			}
			return nil
		}),
	)
	r, err := New(t.Context(), loader, WithFileWatch(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	hold.Store(true)
	manual := make(chan error, 1)
	go func() { _, err := r.Reload(context.Background()); manual <- err }()
	<-entered
	arm := make(chan error, 1)
	go func() { arm <- r.Arm(context.Background()) }()
	logs.waitFor(t, armWaitsForReload)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	stopErr := r.Stop(ctx)
	if !errors.Is(stopErr, context.DeadlineExceeded) {
		t.Fatalf("Stop with a reload in flight = %v, want its deadline", stopErr)
	}
	e := <-arm
	if !errors.Is(e, ErrStopped) {
		t.Fatalf("Arm waiting when Stop was called = %v, want ErrStopped", e)
	}
	close(release)
	manualReloadErr := <-manual
	if manualReloadErr != nil {
		t.Fatal(manualReloadErr)
	}
	stopErr = r.Stop(context.Background())
	if stopErr != nil {
		t.Fatalf("second Stop: %v", stopErr)
	}
	armErr := r.Arm(context.Background())
	if !errors.Is(armErr, ErrStopped) {
		t.Fatalf("Arm after Stop = %v", armErr)
	}
}
