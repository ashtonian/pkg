// Package slogx builds the JSON logger of a service on [log/slog].
//
// [New] returns a logger whose level changes while the program runs.
// [LevelTrace] is a level below Debug, and [Level] reads and writes its name.
// [WithAttrs] puts attributes, such as the id of a request, into a context,
// and every record logged with that context has them. [Starting] writes the
// entry a process begins its log with, whatever the level.
//
// Everything it returns is a [*slog.Logger], a [slog.Handler] or a value of
// the caller's, so it works beside code that uses log/slog alone. It has no
// logger of its own and never calls [slog.SetDefault].
package slogx

import (
	"context"
	"io"
	"log/slog"
	"runtime/debug"
	"time"
)

// New returns a logger that writes each record to w as a line of JSON, when
// its level is at least the one level holds at that moment. Records have the
// attributes their context got from [WithAttrs], and LevelTrace is written as
// TRACE.
//
// The zero [slog.LevelVar] is Info. New panics if level is nil.
func New(w io.Writer, level *slog.LevelVar) *slog.Logger {
	if level == nil {
		panic("slogx: New needs a level")
	}
	options := &slog.HandlerOptions{Level: level, ReplaceAttr: nameTrace}
	jsonHandler := slog.NewJSONHandler(w, options)
	handler := NewContextHandler(jsonHandler)
	logger := slog.New(handler)
	return logger
}

// Starting writes the entry a process begins its log with: a record at Info
// with the message "starting" and the attributes service, version and
// log_level, followed by attrs. It hands the record to the logger's handler
// without asking whether Info is enabled, so the entry is there at every
// level. It returns the handler's error.
//
// Pass the configuration in attrs with its secrets already removed: Starting
// writes what it is given.
func Starting(ctx context.Context, logger *slog.Logger, level slog.Leveler, service, version string, attrs ...slog.Attr) error {
	effective := Level(level.Level())
	record := slog.NewRecord(time.Now(), slog.LevelInfo, "starting", 0)
	record.AddAttrs(
		slog.String("service", service),
		slog.String("version", version),
		slog.String("log_level", effective.String()),
	)
	record.AddAttrs(attrs...)
	err := logger.Handler().Handle(ctx, record)
	return err
}

// BuildVersion returns the version of the program's main module. go build takes
// it from the tag or commit it builds at. It is "(devel)" where there is none,
// as with go run, and "unknown" for a binary without build information.
func BuildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" {
		return "unknown"
	}
	return info.Main.Version
}
