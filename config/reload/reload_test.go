package reload

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
)

type appConfig struct {
	Rate int `koanf:"rate" validate:"min=1" reload:"live"`
}

func writeRate(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func TestNew_ReloadsWithTheLoader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeRate(t, path, "rate: 10\n")
	loader := config.NewLoader[appConfig](config.WithFile(path))
	var events []Event[appConfig]
	var failed []string
	var applied []int
	applier := Applier[appConfig]{
		Name:     "limiter",
		Prefixes: []string{"rate"},
		Apply: func(_ context.Context, ev ApplyEvent[appConfig]) (ApplyResult, error) {
			applied = append(applied, ev.Desired.Rate)
			return ApplyResult{}, nil
		},
	}
	reloader, err := New(t.Context(), loader,
		WithFileWatch(0), WithPollInterval(time.Hour), WithSignal(syscall.SIGHUP), WithWatchedFiles(path),
		WithTagChecks(), WithApplier(applier), config.WithProvenance(),
		WithOnSuccess(func(_ context.Context, ev Event[appConfig]) { events = append(events, ev) }),
		WithOnError(func(trigger string, _ error) { failed = append(failed, trigger) }),
	)
	require.NoError(t, err)
	assert.Equal(t, 10, reloader.Config().Rate)
	assert.NotEmpty(t, reloader.Snapshot().Provenance)

	writeRate(t, path, "rate: 20\n")
	result, err := reloader.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, uint64(2), result.Snapshot.Generation)
	assert.Equal(t, []int{20}, applied)
	require.Len(t, events, 1)
	assert.Equal(t, TriggerManual, events[0].Trigger)

	writeRate(t, path, "rate: 0\n")
	_, err = reloader.Reload(t.Context())
	require.ErrorIs(t, err, ErrFailed)
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Equal(t, []string{TriggerManual}, failed)
	assert.Equal(t, 20, reloader.Config().Rate)

	require.NoError(t, reloader.Stop(t.Context()))
	_, err = reloader.Reload(t.Context())
	require.ErrorIs(t, err, ErrStopped)
}

func TestNew_RefusesANilLoader(t *testing.T) {
	_, err := New[appConfig](t.Context(), nil)
	require.ErrorIs(t, err, config.ErrOption)
}

// A caller may hold a value from either package, and a reflection-based binder
// such as Kong finds it by its type.
func TestReloader_IsConfigsType(t *testing.T) {
	assert.Same(t, reflect.TypeFor[*config.Reloader[appConfig]](), reflect.TypeFor[*Reloader[appConfig]]())
	assert.Same(t, reflect.TypeFor[config.ReloadOption](), reflect.TypeFor[Option]())
}
