package reload

import (
	"bytes"
	"context"
	"log/slog"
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

// captureDefault installs a slog default writing to a buffer for the test.
func captureDefault(t *testing.T) *safeBuffer {
	t.Helper()
	var buf safeBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	buffer := &buf
	return buffer
}

// Without a logger, lines go to slog.Default() as it is when they are
// written, so a reloader built before the process logger is configured logs
// through the configured one.
func TestLogger_FollowsSetDefault(t *testing.T) {
	synctest.Test(t, testLoggerFollowsSetDefault)
}

func testLoggerFollowsSetDefault(t *testing.T) {
	loader := config.NewLoader[configtest.PortConfig](config.WithDefaults(map[string]any{"port": 1}), config.WithSkipValidation())
	r, err := New(t.Context(), loader, WithPollInterval(time.Hour))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.Background()) })

	buf := captureDefault(t)
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "config sources loaded", "the load's lines")
	runReloader(t, r)
	synctest.Wait()
	assert.Contains(t, buf.String(), "config reloader started", "the reloader's start line")
}

// An explicit logger stays fixed; WithLogger(nil) sends the reloader's
// lines to the default even when the load options name a logger.
func TestLogger_ExplicitAndExplicitNil(t *testing.T) {
	synctest.Test(t, testLoggerExplicitAndExplicitNil)
}

func testLoggerExplicitAndExplicitNil(t *testing.T) {
	var fixed safeBuffer
	logger := slog.New(slog.NewTextHandler(&fixed, &slog.HandlerOptions{Level: slog.LevelDebug}))
	buf := captureDefault(t)

	loader := config.NewLoader[configtest.PortConfig](config.WithDefaults(map[string]any{"port": 1}), config.WithSkipValidation(), config.WithLogger(logger))
	r, err := New(t.Context(), loader, WithPollInterval(time.Hour))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.Background()) })
	runReloader(t, r)
	synctest.Wait()
	assert.Contains(t, fixed.String(), "config reloader started", "the inherited logger")
	assert.NotContains(t, buf.String(), "config reloader started")

	loader = config.NewLoader[configtest.PortConfig](config.WithDefaults(map[string]any{"port": 1}), config.WithSkipValidation(), config.WithLogger(logger))
	r2, err := New(t.Context(), loader, WithPollInterval(time.Hour), WithLogger(nil))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r2.Stop(context.Background()) })
	runReloader(t, r2)
	synctest.Wait()
	assert.Contains(t, buf.String(), "config reloader started", "the default logger")
}

// A failed Validate under a reloader keeps the previous config.
func TestValidation_RootValidateGatesTheSwap(t *testing.T) {
	values := map[string]any{"min": 1, "max": 2}
	src, err := config.NewMapProvider(func(context.Context) (map[string]any, error) { return values, nil }, "")
	require.NoError(t, err)
	loader := config.NewLoader[configtest.RangeConfig](config.WithBaseProvider(src, nil))
	r, err := New(t.Context(), loader)
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.Background()) })

	values = map[string]any{"min": 9, "max": 2}
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrFailed)
	require.ErrorIs(t, err, configtest.ErrMinMax)
	assert.Equal(t, 1, r.Config().Min)
}
