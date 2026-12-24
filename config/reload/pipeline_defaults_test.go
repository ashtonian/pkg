package reload

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// safeBuffer is a buffer a reloader's goroutine may write while a test reads.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	buf, err := b.buf.Write(p)
	return buf, err
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	buf := b.buf.String()
	return buf
}

// debugLogger writes every line of debug level and above to w.
func debugLogger(w io.Writer) *slog.Logger {
	logger := slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logger
}

// captureDefault installs a slog default writing to a buffer for the test.
func captureDefault(t *testing.T) *safeBuffer {
	t.Helper()
	var buf safeBuffer
	prev := slog.Default()
	slog.SetDefault(debugLogger(&buf))
	t.Cleanup(func() { slog.SetDefault(prev) })
	buffer := &buf
	return buffer
}

// Neither a load with no logger nor a reloader writes to the process's
// default logger: the loads are silent, and the reloader's events go to the
// logger it was given.
func TestLogger_NothingReachesTheDefault(t *testing.T) {
	synctest.Test(t, testLoggerNothingReachesTheDefault)
}

func testLoggerNothingReachesTheDefault(t *testing.T) {
	buf := captureDefault(t)
	environ := func() []string {
		vars := []string{"APP_PROT=1", "APP_PORT="}
		return vars
	}
	loader := config.NewLoader[configtest.PortConfig](config.WithEnvPrefix("APP"), config.WithEnviron(environ),
		config.WithAllowUnknownKeys(), config.WithSkipValidation())
	var events safeBuffer
	r, err := New(t.Context(), loader, debugLogger(&events), WithPollInterval(time.Hour))
	require.NoError(t, err)
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	runReloader(t, r)
	synctest.Wait()
	require.NoError(t, r.Stop(context.Background()))

	assert.Contains(t, events.String(), "config reloader started")
	assert.NotContains(t, events.String(), "config sources loaded", "a load logs to its own logger alone")
	assert.Empty(t, buf.String())
}

// A loader's logger gets the loads' lines inside a reloader too, and the
// reloader's gets the reload events.
func TestLogger_LoadsAndEventsGoToTheirOwn(t *testing.T) {
	synctest.Test(t, testLoggerLoadsAndEventsGoToTheirOwn)
}

func testLoggerLoadsAndEventsGoToTheirOwn(t *testing.T) {
	var loads, events safeBuffer
	loader := config.NewLoader[configtest.PortConfig](config.WithDefaults(map[string]any{"port": 1}), config.WithSkipValidation(), config.WithLogger(debugLogger(&loads)))
	r, err := New(t.Context(), loader, debugLogger(&events), WithPollInterval(time.Hour))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.Background()) })
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	runReloader(t, r)
	synctest.Wait()

	assert.Equal(t, 2, strings.Count(loads.String(), "config sources loaded"), "the first load and the reload")
	assert.NotContains(t, loads.String(), "config reloader started")
	assert.Contains(t, events.String(), "config reloader started")
	assert.NotContains(t, events.String(), "config sources loaded")
}

// A nil logger fails construction before anything loads: a failed background
// reload would have nowhere to go.
func TestNew_NilLogger(t *testing.T) {
	load := func(context.Context) (*configtest.PortConfig, error) {
		t.Error("the config loaded")
		return nil, nil
	}
	r, err := New(t.Context(), config.NewLoader[configtest.PortConfig](), nil)
	require.ErrorIs(t, err, config.ErrOption)
	require.ErrorContains(t, err, "logger is nil")
	assert.Nil(t, r)
	r, err = NewFunc(t.Context(), load, nil)
	require.ErrorIs(t, err, config.ErrOption)
	assert.Nil(t, r)
}

// A failed Validate under a reloader keeps the previous config.
func TestValidation_RootValidateGatesTheSwap(t *testing.T) {
	values := map[string]any{"min": 1, "max": 2}
	src, err := config.NewMapProvider(func(context.Context) (map[string]any, error) { return values, nil }, "")
	require.NoError(t, err)
	loader := config.NewLoader[configtest.RangeConfig](config.WithBaseProvider(src, nil))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.Background()) })

	values = map[string]any{"min": 9, "max": 2}
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrFailed)
	require.ErrorIs(t, err, configtest.ErrMinMax)
	assert.Equal(t, 1, r.Config().Min)
}
