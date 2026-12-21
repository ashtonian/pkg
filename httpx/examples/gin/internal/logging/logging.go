// Package logging builds the JSON logger the example server and client share.
//
// The level lives in a slog.LevelVar so it can change at runtime, a Trace level
// sits below Debug, and every record carries the request ID of the context it
// was logged with.
package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"
)

// LevelTrace is the most detailed level: health checks and per-iteration work.
const LevelTrace = slog.Level(-12)

// New returns a logger that writes JSON to w at the level level holds.
func New(w io.Writer, level *slog.LevelVar) *slog.Logger {
	options := &slog.HandlerOptions{Level: level, ReplaceAttr: renameTrace}
	jsonHandler := slog.NewJSONHandler(w, options)
	logger := slog.New(contextHandler{Handler: jsonHandler})
	return logger
}

// ParseLevel reads trace, debug, info, warn or error in any case.
func ParseLevel(text string) (slog.Level, error) {
	if strings.EqualFold(text, "trace") {
		return LevelTrace, nil
	}
	var level slog.Level
	err := level.UnmarshalText([]byte(text))
	if err != nil {
		err = fmt.Errorf("parsing log level %q: %w", text, err)
		return 0, err
	}
	return level, nil
}

// Starting writes the process's startup entry at Info straight to the
// handler, so the level gate cannot drop it.
func Starting(ctx context.Context, logger *slog.Logger, service string, level slog.Level, config ...slog.Attr) error {
	version := "unknown"
	info, ok := debug.ReadBuildInfo()
	if ok {
		version = info.Main.Version
	}
	record := slog.NewRecord(time.Now(), slog.LevelInfo, "starting", 0)
	record.AddAttrs(
		slog.String("service", service),
		slog.String("version", version),
		slog.String("log_level", levelName(level)),
	)
	record.AddAttrs(config...)
	err := logger.Handler().Handle(ctx, record)
	return err
}

func levelName(level slog.Level) string {
	if level == LevelTrace {
		return "TRACE"
	}
	name := level.String()
	return name
}

// renameTrace keeps slog from printing LevelTrace as DEBUG-8.
func renameTrace(groups []string, attr slog.Attr) slog.Attr {
	if len(groups) > 0 || attr.Key != slog.LevelKey {
		return attr
	}
	level, ok := attr.Value.Any().(slog.Level)
	if !ok {
		return attr
	}
	renamed := slog.String(slog.LevelKey, levelName(level))
	return renamed
}

type requestIDKey struct{}

// WithRequestID returns a context whose log records carry id as request_id.
func WithRequestID(ctx context.Context, id string) context.Context {
	tagged := context.WithValue(ctx, requestIDKey{}, id)
	return tagged
}

// contextHandler adds the request ID from the record's context, so call sites
// log with the …Context methods instead of repeating the ID.
type contextHandler struct {
	slog.Handler
}

func (h contextHandler) Handle(ctx context.Context, record slog.Record) error {
	id, ok := ctx.Value(requestIDKey{}).(string)
	if ok {
		record.AddAttrs(slog.String("request_id", id))
	}
	err := h.Handler.Handle(ctx, record)
	return err
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	wrapped := contextHandler{Handler: h.Handler.WithAttrs(attrs)}
	return wrapped
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	wrapped := contextHandler{Handler: h.Handler.WithGroup(name)}
	return wrapped
}
