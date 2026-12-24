// Package runtest runs a recipe as its main does.
package runtest

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Until calls run with a JSON logger until it logs message, stops it as a
// signal would, and returns everything it logged. A run that fails, or has
// not logged message within 30 seconds, fails the test.
func Until(t testing.TB, message string, run func(ctx context.Context, logger *slog.Logger) error) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	logs := &logWatch{message: `"msg":"` + message + `"`, seen: cancel}
	err := run(ctx, slog.New(slog.NewJSONHandler(logs, nil)))
	logged := logs.String()
	if err != nil {
		t.Fatalf("runtest: run: %v\n%s", err, logged)
	}
	if !strings.Contains(logged, logs.message) {
		t.Fatalf("runtest: run ended without logging %q\n%s", message, logged)
	}
	return logged
}

// ClearEnv unsets every variable of the process's under prefix, for a
// recipe's TestMain: one the machine or its image happens to set, as .NET's
// images set APP_UID, is one no key reads, which fails the recipe's load.
func ClearEnv(prefix string) error {
	for _, variable := range os.Environ() {
		name, _, _ := strings.Cut(variable, "=")
		if !strings.HasPrefix(name, prefix+"_") {
			continue
		}
		err := os.Unsetenv(name)
		if err != nil {
			return err
		}
	}
	return nil
}

// logWatch keeps a JSON log and calls seen at each entry holding message.
type logWatch struct {
	message string
	seen    func()

	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logWatch) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.buf.Write(p)
	if bytes.Contains(p, []byte(l.message)) {
		l.seen()
	}
	return n, err
}

func (l *logWatch) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	logged := l.buf.String()
	return logged
}
