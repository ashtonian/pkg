package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"time"
)

// levelTrace is the level below debug: request and response bodies, and
// schema discovery, which clients poll.
const levelTrace = slog.Level(-12)

// parseLevel reads a log_level setting: trace, or a level slog names.
func parseLevel(name string) (slog.Level, error) {
	if name == "trace" {
		return levelTrace, nil
	}
	var level slog.Level
	err := level.UnmarshalText([]byte(name))
	if err != nil {
		err = fmt.Errorf("reading log level %q: %w", name, err)
		return 0, err
	}
	return level, nil
}

// levelName is how the log writes a level: slog's name, and TRACE for
// levelTrace, which slog would write DEBUG-8.
func levelName(level slog.Level) string {
	if level == levelTrace {
		return "TRACE"
	}
	name := level.String()
	return name
}

// newLogger writes JSON entries to w at level. Each entry carries what its
// context holds of the request it is logged under, its ID and principal,
// so a call site inside a request names them without adding them itself.
func newLogger(w io.Writer, level slog.Leveler) *slog.Logger {
	opts := &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) > 0 || a.Key != slog.LevelKey {
				return a
			}
			l, ok := a.Value.Any().(slog.Level)
			if ok {
				a.Value = slog.StringValue(levelName(l))
			}
			return a
		},
	}
	h := contextHandler{slog.NewJSONHandler(w, opts)}
	logger := slog.New(h)
	return logger
}

// requestFacts are what every entry logged under one request names: its
// ID from the start, and its principal once authentication has verified
// it. Authentication runs inside the request log, so it notes the principal
// here rather than deriving a context the request's own entry would not see.
type requestFacts struct {
	id string
	// principal is set once, by authentication; read by every entry after.
	principal atomic.Pointer[principal]
}

type requestFactsKey struct{}

// withRequest returns ctx carrying a request's facts, starting with its
// ID, for every entry logged under it.
func withRequest(ctx context.Context, id string) context.Context {
	requestCtx := context.WithValue(ctx, requestFactsKey{}, &requestFacts{id: id})
	return requestCtx
}

// noteAuthenticated notes p on the facts of the request ctx belongs to:
// every entry logged under it after names p's tenant, user and role.
func noteAuthenticated(ctx context.Context, p principal) {
	facts, ok := ctx.Value(requestFactsKey{}).(*requestFacts)
	if ok {
		facts.principal.Store(&p)
	}
}

// contextHandler adds to each entry the facts of the request it is logged
// under.
type contextHandler struct{ slog.Handler }

func (h contextHandler) Handle(ctx context.Context, r slog.Record) error {
	facts, ok := ctx.Value(requestFactsKey{}).(*requestFacts)
	if !ok {
		err := h.Handler.Handle(ctx, r)
		return err
	}
	r.AddAttrs(slog.String("request_id", facts.id))
	p := facts.principal.Load()
	if p != nil {
		r.AddAttrs(slog.String("tenant", p.Tenant), slog.String("user_id", p.User), slog.String("role", string(p.Role)))
	}
	err := h.Handler.Handle(ctx, r)
	return err
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := contextHandler{h.Handler.WithAttrs(attrs)}
	return next
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	next := contextHandler{h.Handler.WithGroup(name)}
	return next
}

// logAlways writes an entry at Info straight to the handler, past the level
// gate: the startup entry and a level change, so that at any level the log
// says what runs and at what level.
func logAlways(ctx context.Context, log *slog.Logger, msg string, attrs ...slog.Attr) {
	r := slog.NewRecord(time.Now(), slog.LevelInfo, msg, 0)
	r.AddAttrs(attrs...)
	// An entry that cannot reach stderr has nowhere else to go.
	_ = log.Handler().Handle(ctx, r)
}
