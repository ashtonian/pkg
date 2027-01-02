package slogx

import (
	"fmt"
	"log/slog"
	"strings"
)

// LevelTrace is the level below [slog.LevelDebug], for what would drown
// everything else: payloads, each turn of a loop, health checks.
const LevelTrace = slog.Level(-12)

const traceName = "TRACE"

// Level is a [slog.Level] whose text can be trace. Use it for the level in a
// configuration struct or a flag: [slog.Level] refuses the name and writes
// LevelTrace as DEBUG-8.
//
// It reads and writes every other level as slog.Level does, and it is a
// [slog.Leveler].
type Level slog.Level

// Level returns l as a [slog.Level], such as for [slog.LevelVar.Set].
func (l Level) Level() slog.Level {
	level := slog.Level(l)
	return level
}

// String returns TRACE for [LevelTrace], and what [slog.Level.String] returns
// for any other level.
func (l Level) String() string {
	if slog.Level(l) == LevelTrace {
		return traceName
	}
	name := slog.Level(l).String()
	return name
}

// MarshalText returns what [Level.String] does.
func (l Level) MarshalText() ([]byte, error) {
	text := []byte(l.String())
	return text, nil
}

// UnmarshalText reads trace, debug, info, warn or error in any case, and the
// offsets [slog.Level.UnmarshalText] reads, such as info+2. An error leaves l
// as it was.
func (l *Level) UnmarshalText(text []byte) error {
	if strings.EqualFold(string(text), traceName) {
		*l = Level(LevelTrace)
		return nil
	}
	var level slog.Level
	err := level.UnmarshalText(text)
	if err != nil {
		err = fmt.Errorf("want trace, debug, info, warn or error: %w", err)
		return err
	}
	*l = Level(level)
	return nil
}

// nameTrace is the ReplaceAttr that writes a level as [Level] does.
func nameTrace(_ []string, attr slog.Attr) slog.Attr {
	if attr.Key != slog.LevelKey {
		return attr
	}
	level, ok := attr.Value.Any().(slog.Level)
	if !ok || level != LevelTrace {
		return attr
	}
	named := slog.String(slog.LevelKey, traceName)
	return named
}
