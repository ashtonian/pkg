package reload

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/clock/clocktest"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/filewatch"
)

// watchedReloader starts a file-watching reloader over opts on a fake clock
// and returns the channel its successful reloads arrive on.
func watchedReloader(t *testing.T, opts ...config.Option) (*clocktest.Clock, <-chan Event[configtest.ListenConfig]) {
	t.Helper()
	clk := clocktest.New()
	onReload, reloads := reloadEvents[configtest.ListenConfig]()
	loader := config.NewLoader[configtest.ListenConfig](append(opts, config.WithSkipValidation())...)
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithFileWatch(50*time.Millisecond), withClock(clk), onReload)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	armReloader(t, r)
	runReloader(t, r)
	return clk, reloads
}

// awaitHost settles the watch until a reload publishes host want.
func awaitHost(t *testing.T, clk *clocktest.Clock, reloads <-chan Event[configtest.ListenConfig], want string) {
	t.Helper()
	for {
		ev := clocktest.Receive(t, clk, reloads, "a reload producing host "+want)
		if ev.New.Host == want {
			return
		}
	}
}

// Editing the file a symlink points at changes what the reloader reads, though
// the declared path is never written.
func TestFileWatch_EditOfTheSymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "releases", "target.yaml")
	err := os.MkdirAll(filepath.Dir(target), 0o755)
	if err != nil {
		t.Fatal(err)
	}
	err = os.WriteFile(target, []byte("host: before\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.yaml")
	err = os.Symlink(target, link)
	if err != nil {
		t.Fatal(err)
	}
	clk, reloads := watchedReloader(t, config.WithRequiredFile(link))
	err = os.WriteFile(target, []byte("host: after\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	awaitHost(t, clk, reloads, "after")
}

// Removing a file the running config was read from is a change: the reload
// it triggers fails, because a file read once stays required, and the
// failure is reported rather than waiting for some later trigger.
func TestFileWatch_RemovalIsReported(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	writeFileErr := os.WriteFile(file, []byte("host: from-file\n"), 0o644)
	if writeFileErr != nil {
		t.Fatal(writeFileErr)
	}
	clk := clocktest.New()
	failed := make(chan error, 16)
	loader := config.NewLoader[configtest.ListenConfig](config.WithFile(file), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithFileWatch(50*time.Millisecond), withClock(clk), WithOnError(func(_ context.Context, _ string, err error) { failed <- err }))
	if err != nil {
		t.Fatal(err)
	}
	armReloader(t, r)
	runReloader(t, r)

	err = os.Remove(file)
	if err != nil {
		t.Fatal(err)
	}
	err = clocktest.Receive(t, clk, failed, "the reload removing the file triggers")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reload error %v does not identify the missing file", err)
	}
	cfg := r.Config()
	if cfg.Host != "from-file" {
		t.Fatalf("a failed reload replaced the config: host %q", r.Config().Host)
	}
}

// An optional file inside a directory that does not exist yet is picked up
// once the directory and the file appear.
func TestFileWatch_DirectoryCreatedLater(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "later", "deeper", "config.yaml")
	clk, reloads := watchedReloader(t, config.WithFile(file))
	err := os.MkdirAll(filepath.Dir(file), 0o755)
	if err != nil {
		t.Fatal(err)
	}
	err = os.WriteFile(file, []byte("host: appeared\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	awaitHost(t, clk, reloads, "appeared")
}

// A change made after New loaded and before the watch existed
// produces no event: Arm finds it by comparing the files with what was loaded,
// and Start reloads it. A change after Arm and before Start is reported by the
// watch Arm set up. Unchanged files cause no reload.
func TestFileWatch_ChangeBeforeStartIsNotMissed(t *testing.T) {
	type harness struct {
		r       *Reloader[configtest.ListenConfig]
		file    string
		clk     *clocktest.Clock
		reloads <-chan Event[configtest.ListenConfig]
		logs    *logRecorder
	}
	newReloader := func(t *testing.T) harness {
		file := filepath.Join(t.TempDir(), "config.yaml")
		err := os.WriteFile(file, []byte("host: at-load\n"), 0o644)
		if err != nil {
			t.Fatal(err)
		}
		clk := clocktest.New()
		onReload, reloads := reloadEvents[configtest.ListenConfig]()
		logs := newLogRecorder()
		loader := config.NewLoader[configtest.ListenConfig](config.WithFile(file), config.WithSkipValidation())
		r, err := New(t.Context(), loader, slog.New(logs), WithFileWatch(50*time.Millisecond), withClock(clk), onReload)
		if err != nil {
			t.Fatal(err)
		}
		reloader := harness{r: r, file: file, clk: clk, reloads: reloads, logs: logs}
		return reloader
	}
	write := func(t *testing.T, file, content string) {
		err := os.WriteFile(file, []byte(content), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	t.Run("unchanged", func(t *testing.T) {
		h := newReloader(t)
		armReloader(t, h.r)
		runReloader(t, h.r)
		h.logs.waitFor(t, "config reloader started")
		s := h.r.Stats()
		if s.Attempts != 0 {
			t.Fatalf("Run reloaded unchanged files (%d attempts)", s.Attempts)
		}
	})
	t.Run("before Arm", func(t *testing.T) {
		h := newReloader(t)
		write(t, h.file, "host: before-arm\n")
		armReloader(t, h.r)
		runReloader(t, h.r)
		ev := recv(t, h.reloads, "the catch-up reload")
		assert.Equal(t, "before-arm", ev.New.Host, "Run reloads before serving any event")
	})
	t.Run("between Arm and Start", func(t *testing.T) {
		h := newReloader(t)
		armReloader(t, h.r)
		write(t, h.file, "host: after-arm\n")
		runReloader(t, h.r)
		awaitHost(t, h.clk, h.reloads, "after-arm")
	})
}

// An ancestor renamed away and recreated sends no event to the directory the
// watch holds, which follows the old tree; Run's recheck notices the
// replacement and reloads the new file.
func TestReloader_AncestorReplacedIsReloaded(t *testing.T) {
	root := configtest.RealTempDir(t)
	parent := filepath.Join(root, "config")
	dir := filepath.Join(parent, "nested")
	file := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	configtest.WriteFile(t, file, "port: 1\n")
	clk := clocktest.New()
	logs := newLogRecorder()
	onReload, reloads := reloadEvents[configtest.PortConfig]()
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(file), config.WithSkipValidation())
	r, err := New(t.Context(), loader, slog.New(logs), WithFileWatch(10*time.Millisecond), withClock(clk), onReload)
	require.NoError(t, err)
	armReloader(t, r)
	runReloader(t, r)
	logs.waitFor(t, "config reloader started") // the recheck ticker runs

	require.NoError(t, os.Rename(parent, filepath.Join(root, "old")))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	configtest.WriteFile(t, file, "port: 2\n")
	clk.Advance(filewatch.MinRecheck)
	ev := clocktest.Receive(t, clk, reloads, "the recheck to reload the replaced tree")
	assert.Equal(t, 2, ev.New.Port)
}

// A directory link removed from the path makes the file unreadable; Run
// reports the failed reload instead of keeping quiet.
func TestReloader_LostDirectoryLinkIsReported(t *testing.T) {
	root := configtest.RealTempDir(t)
	configtest.WriteFile(t, filepath.Join(root, "config.yaml"), "port: 1\n")
	link := filepath.Join(root, "current")
	require.NoError(t, os.Symlink(".", link))
	clk := clocktest.New()
	failed := make(chan error, 16)
	loader := config.NewLoader[configtest.PortConfig](config.WithRequiredFile(filepath.Join(link, "config.yaml")), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithFileWatch(5*time.Millisecond), withClock(clk), WithOnError(func(_ context.Context, _ string, err error) { failed <- err }))
	require.NoError(t, err)
	armReloader(t, r)
	runReloader(t, r)

	require.NoError(t, os.Remove(link))
	err = clocktest.Receive(t, clk, failed, "the failed reload to be reported")
	require.ErrorIs(t, err, config.ErrFileRead)
	assert.Equal(t, 1, r.Config().Port, "the previous config stays live")
}

// The plural file options own their paths: a caller reusing or changing the
// slice it passed, before or after the reloader is built, changes neither
// which files load, nor their order, nor which the watch covers. Precedence
// and an optional file's absence behave as they do for each file alone.
func TestFileOptions_OwnTheirPaths(t *testing.T) {
	for name, files := range map[string]func(...string) config.Option{"WithFiles": config.WithFiles, "WithRequiredFiles": config.WithRequiredFiles} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			a, b, other := filepath.Join(dir, "a.yaml"), filepath.Join(dir, "b.yaml"), filepath.Join(dir, "other.yaml")
			configtest.WriteFile(t, a, "host: from-a\nport: 1\n")
			configtest.WriteFile(t, b, "host: from-b\n")
			configtest.WriteFile(t, other, "host: from-other\nport: 3\n")

			paths := []string{a, b}
			opt := files(paths...)
			paths[0], paths[1] = b, other // reused before construction
			var env []string
			loader := config.NewLoader[configtest.ListenConfig](
				opt,
				config.WithSkipValidation(),
				config.WithEnvPrefix("APP"),
				config.WithEnviron(func() []string { return env }),
			)
			r, err := New(t.Context(), loader, configtest.DiscardLogger())
			require.NoError(t, err)
			assert.Equal(t, configtest.ListenConfig{Host: "from-b", Port: 1}, *r.Config(), "b wins on host, a sets port")

			paths[0], paths[1] = other, a // and between reloads
			env = []string{"APP_PORT=7"}
			_, err = r.Reload(t.Context())
			require.NoError(t, err)
			assert.Equal(t, configtest.ListenConfig{Host: "from-b", Port: 7}, *r.Config(), "the files stay put; the environment is read afresh")

			watched := []string{a, b}
			clk, reloads := watchedReloader(t, files(watched...))
			watched[1] = other
			configtest.WriteFile(t, b, "host: edited-b\n")
			ev := clocktest.Receive(t, clk, reloads, "the reload editing b triggers")
			assert.Equal(t, configtest.ListenConfig{Host: "edited-b", Port: 1}, *ev.New)
		})
	}
	t.Run("WithWatchedFiles", func(t *testing.T) {
		dir := t.TempDir()
		read, other := filepath.Join(dir, "read.yaml"), filepath.Join(dir, "other.yaml")
		configtest.WriteFile(t, read, "host: before\n")
		watched := []string{read}
		opt := WithWatchedFiles(watched...)
		watched[0] = other
		clk := clocktest.New()
		onReload, reloads := reloadEvents[configtest.ListenConfig]()
		r, err := NewFunc(t.Context(), func(ctx context.Context) (*configtest.ListenConfig, error) {
			cfg, err := config.Load[configtest.ListenConfig](ctx, config.WithRequiredFile(read), config.WithSkipValidation())
			return cfg, err
		}, configtest.DiscardLogger(), opt, WithFileWatch(50*time.Millisecond), withClock(clk), onReload)
		require.NoError(t, err)
		armReloader(t, r)
		runReloader(t, r)
		configtest.WriteFile(t, read, "host: after\n")
		awaitHost(t, clk, reloads, "after")
	})

	_, err := config.Load[configtest.ListenConfig](t.Context(), config.WithRequiredFiles(filepath.Join(t.TempDir(), "missing.yaml")))
	require.ErrorIs(t, err, config.ErrFileRead)
	got, err := config.Load[configtest.ListenConfig](t.Context(), config.WithFiles(filepath.Join(t.TempDir(), "missing.yaml")))
	require.NoError(t, err)
	assert.Equal(t, "localhost", got.Host)
}
