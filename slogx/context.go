package slogx

import (
	"context"
	"log/slog"
	"slices"
)

type attrsKey struct{}

// WithAttrs returns a context whose records have attrs as well as the
// attributes ctx already has. An attribute takes the place of an earlier one
// with the same key. Put an id in where the program first learns it, and log
// with the methods that take a context, such as [slog.Logger.InfoContext].
//
// The handler of a logger from [New] adds the attributes, and so does one from
// [NewContextHandler]. Other handlers ignore them.
func WithAttrs(ctx context.Context, attrs ...slog.Attr) context.Context {
	held := contextAttrs(ctx)
	merged := make([]slog.Attr, len(held), len(held)+len(attrs))
	copy(merged, held)
	for _, attr := range attrs {
		at := slices.IndexFunc(merged, func(earlier slog.Attr) bool {
			// A group without a key is a list of attributes, not one.
			isSame := attr.Key != "" && earlier.Key == attr.Key
			return isSame
		})
		if at < 0 {
			merged = append(merged, attr)
			continue
		}
		merged[at] = attr
	}
	extended := context.WithValue(ctx, attrsKey{}, merged)
	return extended
}

func contextAttrs(ctx context.Context) []slog.Attr {
	attrs, _ := ctx.Value(attrsKey{}).([]slog.Attr)
	return attrs
}

// NewContextHandler returns a handler that adds to each record the attributes
// its context got from [WithAttrs], and passes it to next. [New] has one
// already; use this for a handler of your own.
//
// The attributes are always at the top level of the record, so an id has the
// same place in every entry, also from a logger with a group open.
func NewContextHandler(next slog.Handler) slog.Handler {
	handler := contextHandler{next: next}
	return handler
}

// contextHandler keeps the groups that are open instead of opening them in
// next, where nothing could be added outside them any more.
type contextHandler struct {
	next   slog.Handler
	groups []openGroup // outermost first
}

// openGroup is a group and the attributes added to the logger inside it.
type openGroup struct {
	name  string
	attrs []slog.Attr
}

func (h contextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	isEnabled := h.next.Enabled(ctx, level)
	return isEnabled
}

func (h contextHandler) Handle(ctx context.Context, record slog.Record) error {
	if len(h.groups) > 0 {
		record = h.grouped(record)
	}
	attrs := contextAttrs(ctx)
	if len(attrs) > 0 {
		record = record.Clone() // another handler can hold the same one
		record.AddAttrs(attrs...)
	}
	err := h.next.Handle(ctx, record)
	return err
}

// grouped returns record with its attributes inside the open groups.
func (h contextHandler) grouped(record slog.Record) slog.Record {
	inner := make([]slog.Attr, 0, record.NumAttrs())
	record.Attrs(func(attr slog.Attr) bool {
		inner = append(inner, attr)
		return true
	})
	for _, group := range slices.Backward(h.groups) {
		members := slices.Concat(group.attrs, inner)
		inner = []slog.Attr{slog.GroupAttrs(group.name, members...)}
	}
	outer := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
	outer.AddAttrs(inner...)
	return outer
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	if len(h.groups) == 0 {
		h.next = h.next.WithAttrs(attrs)
		return h
	}
	// A logger made from the same one has the same groups, so copy them.
	h.groups = slices.Clone(h.groups)
	innermost := &h.groups[len(h.groups)-1]
	innermost.attrs = slices.Concat(innermost.attrs, attrs)
	return h
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	h.groups = append(slices.Clip(h.groups), openGroup{name: name})
	return h
}
