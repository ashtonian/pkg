package logging

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// The messages are fixed, so entries group by them; what varies is in the
// attributes.
const (
	slogRequestMessage  = "outbound http request"
	slogResponseMessage = "outbound http response"
)

// slogHook writes a Transport's snapshots to a slog.Logger.
type slogHook struct {
	logger *slog.Logger
}

// NewSlogHook returns a Hook that writes to logger. A nil
// logger logs nothing.
//
// It writes one entry when a round trip ends: at Info for a response, and
// at Warn for an error or a 5xx status. The entry has the attributes method,
// url and duration, status when there is a response, and error when there
// is one. With Debug enabled the entry also has the response's headers, and
// an entry with the request's headers is written before the request is sent.
//
// Every value comes from the snapshot the Transport hands its hook,
// so the URL, the headers and the error text are redacted by that
// transport's rules. Entries are written with the request's context, for a
// handler that takes ids from it.
func NewSlogHook(logger *slog.Logger) Hook {
	if logger == nil {
		return noopHook{}
	}
	hook := &slogHook{logger: logger}
	return hook
}

func (h *slogHook) recordsRequest(ctx context.Context) bool {
	enabled := h.logger.Enabled(ctx, slog.LevelDebug)
	return enabled
}

func (h *slogHook) recordsResponse(ctx context.Context, resp *http.Response, err error) bool {
	level := slogResponseLevel(resp, err)
	enabled := h.logger.Enabled(ctx, level)
	return enabled
}

func (h *slogHook) recordsHeaders(ctx context.Context) bool {
	enabled := h.logger.Enabled(ctx, slog.LevelDebug)
	return enabled
}

// LogRequest implements Hook.
func (h *slogHook) LogRequest(req *http.Request) {
	ctx := req.Context()
	if !h.logger.Enabled(ctx, slog.LevelDebug) {
		return
	}
	h.logger.LogAttrs(ctx, slog.LevelDebug, slogRequestMessage,
		slog.String("method", req.Method),
		slog.String("url", snapshotURL(req)),
		slog.Any("headers", req.Header),
	)
}

// LogResponse implements Hook.
func (h *slogHook) LogResponse(req *http.Request, resp *http.Response, duration time.Duration, err error) {
	ctx := req.Context()
	level := slogResponseLevel(resp, err)
	if !h.logger.Enabled(ctx, level) {
		return
	}
	attrs := make([]slog.Attr, 0, 6)
	attrs = append(attrs,
		slog.String("method", req.Method),
		slog.String("url", snapshotURL(req)),
		slog.Duration("duration", duration),
	)
	if resp != nil {
		attrs = append(attrs, slog.Int("status", resp.StatusCode))
	}
	if err != nil {
		attrs = append(attrs, slog.Any("error", err))
	}
	debug := h.logger.Enabled(ctx, slog.LevelDebug)
	if debug && resp != nil {
		attrs = append(attrs, slog.Any("headers", resp.Header))
	}
	h.logger.LogAttrs(ctx, level, slogResponseMessage, attrs...)
}

// slogResponseLevel is Warn for a round trip that failed or that the server
// could not serve, and Info for every other response.
func slogResponseLevel(resp *http.Response, err error) slog.Level {
	if err != nil {
		return slog.LevelWarn
	}
	if resp != nil && resp.StatusCode >= http.StatusInternalServerError {
		return slog.LevelWarn
	}
	return slog.LevelInfo
}

// snapshotURL is the snapshot's URL as text. A request sent to a transport
// without a URL has none.
func snapshotURL(req *http.Request) string {
	if req.URL == nil {
		return ""
	}
	text := req.URL.String()
	return text
}
