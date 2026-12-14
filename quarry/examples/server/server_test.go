//go:build unit

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

// Every request is served under the configured request timeout.
func TestServer_RequestsCarryTheRequestTimeout(t *testing.T) {
	const timeout = time.Hour
	var deadline time.Time
	var ok bool
	s := &server{requestTimeout: timeout}
	h := s.withDeadline(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		deadline, ok = r.Context().Deadline()
	}))
	before := time.Now()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/products", nil))
	after := time.Now()
	assert.True(t, ok, "the request has a deadline")
	assert.False(t, deadline.Before(before.Add(timeout)), "the deadline is the request timeout from when the request is served")
	assert.False(t, deadline.After(after.Add(timeout)))
}

func TestLogger_NamesTheTraceLevel(t *testing.T) {
	level, err := parseLevel("trace")
	require.NoError(t, err)
	assert.Equal(t, levelTrace, level)
	var logs bytes.Buffer
	newLogger(&logs, levelTrace).Log(t.Context(), levelTrace, "detail")
	assert.Contains(t, logs.String(), `"level":"TRACE"`)
}

// logEntries are the JSON entries of logs, one per line.
func logEntries(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var entries []map[string]any
	for line := range strings.Lines(logs.String()) {
		var entry map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &entry), line)
		entries = append(entries, entry)
	}
	return entries
}

// requestLogged serves one request through a requestLog at level and
// returns the answer and the entries logged.
func requestLogged(t *testing.T, level slog.Level, req *http.Request) (*httptest.ResponseRecorder, []map[string]any) {
	t.Helper()
	var logs bytes.Buffer
	log := newLogger(&logs, level)
	mux := http.NewServeMux()
	mux.HandleFunc("PATCH /api/items/{id}", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		log.WarnContext(r.Context(), "inside the handler")
		w.WriteHeader(http.StatusAccepted)
		_, err = w.Write(append([]byte("got "), body...))
		assert.NoError(t, err)
	})
	mux.HandleFunc(schemasRoute, func(w http.ResponseWriter, _ *http.Request) {
		_, err := io.WriteString(w, "{}")
		assert.NoError(t, err)
	})
	l := requestLog{log: log, newID: func() string { return "minted" }, routes: mux, traceRoutes: map[string]bool{schemasRoute: true}}
	rec := httptest.NewRecorder()
	l.wrap(mux).ServeHTTP(rec, req)
	entries := logEntries(t, &logs)
	return rec, entries
}

// Each request has an ID, in its answer and on every entry logged under
// it, and one Info entry once answered with its method, route template,
// status and duration.
func TestRequestLog_OneEntryPerRequest(t *testing.T) {
	for _, tt := range []struct{ name, header, want string }{
		{"an ID is minted", "", "minted"},
		{"a proxy's ID is kept", "proxy-7.a_b", "proxy-7.a_b"},
		{"an ID the log should not repeat is replaced", "a b\nc", "minted"},
		{"an ID past its bound is replaced", strings.Repeat("a", maxRequestIDLen+1), "minted"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/items/7?b=1&a=2", strings.NewReader(`{"x":1}`))
			if tt.header != "" {
				req.Header.Set(requestIDHeader, tt.header)
			}
			rec, entries := requestLogged(t, slog.LevelInfo, req)
			assert.Equal(t, tt.want, rec.Header().Get(requestIDHeader))
			require.Len(t, entries, 2)
			assert.Equal(t, "inside the handler", entries[0]["msg"])
			assert.Equal(t, tt.want, entries[0]["request_id"], "an entry inside the request names it")
			entry := entries[1]
			assert.Equal(t, "request", entry["msg"])
			assert.Equal(t, "INFO", entry["level"])
			assert.Equal(t, tt.want, entry["request_id"])
			assert.Equal(t, "PATCH", entry["method"])
			assert.Equal(t, "PATCH /api/items/{id}", entry["route"])
			assert.InDelta(t, http.StatusAccepted, entry["status"], 0)
			assert.Contains(t, entry, "duration_seconds")
			assert.NotContains(t, entry, "request_bytes", "sizes are debug detail")
		})
	}
}

// Debug adds the sizes, the client address and the query parameter names;
// trace adds the bodies, capped.
func TestRequestLog_LowerLevelsAddDetail(t *testing.T) {
	body := `{"x":"` + strings.Repeat("y", maxLoggedBody) + `"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/items/7?b=1&a=2", strings.NewReader(body))
	_, entries := requestLogged(t, slog.LevelDebug, req)
	entry := entries[len(entries)-1]
	assert.InDelta(t, len(body), entry["request_bytes"], 0)
	assert.InDelta(t, len("got ")+len(body), entry["response_bytes"], 0)
	assert.Equal(t, req.RemoteAddr, entry["client_addr"])
	assert.Equal(t, []any{"a", "b"}, entry["query_params"])
	assert.NotContains(t, entry, "request_body", "bodies are trace detail")

	req = httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/items/7", strings.NewReader(body))
	_, entries = requestLogged(t, levelTrace, req)
	entry = entries[len(entries)-1]
	assert.Equal(t, body[:maxLoggedBody], entry["request_body"])
	assert.Equal(t, ("got " + body)[:maxLoggedBody], entry["response_body"])
	for _, key := range []string{"request_body_truncated", "response_body_truncated"} {
		truncated, ok := entry[key].(bool)
		assert.True(t, ok && truncated, key)
	}
}

// Schema discovery, which clients poll, logs at trace.
func TestRequestLog_SchemaRoutesLogAtTrace(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/schemas", nil)
	_, entries := requestLogged(t, slog.LevelDebug, req)
	assert.Empty(t, entries)
	_, entries = requestLogged(t, levelTrace, req)
	require.Len(t, entries, 1)
	assert.Equal(t, "TRACE", entries[0]["level"])
	assert.Equal(t, schemasRoute, entries[0]["route"])
}

// testSettings are the defaults.
func testSettings(t *testing.T) *serverSettings {
	t.Helper()
	settings, err := settingsFrom(t)
	require.NoError(t, err)
	return settings
}

// The server logs each endpoint's address once it has bound them all,
// serves each one's handler there, and once its context ends releases the
// signals, logs its shutdown and returns.
func TestServe_ListensThenShutsDown(t *testing.T) {
	out, in := io.Pipe()
	log := newLogger(in, slog.LevelInfo)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan struct{})
	answering := func(status int) http.Handler {
		h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
		return h
	}
	endpoints := []endpoint{
		{name: endpointAPI, addr: "127.0.0.1:0", handler: answering(http.StatusNoContent)},
		{name: endpointMetrics, addr: "127.0.0.1:0", handler: answering(http.StatusAccepted)},
	}
	settings := testSettings(t)
	served := make(chan error, 1)
	go func() {
		served <- serve(ctx, func() { close(stopped) }, settings, log, endpoints...)
		assert.NoError(t, in.Close())
	}()
	lines := bufio.NewScanner(out)
	next := func() map[string]any {
		require.True(t, lines.Scan(), "another entry")
		var entry map[string]any
		require.NoError(t, json.Unmarshal(lines.Bytes(), &entry), lines.Text())
		return entry
	}

	for _, want := range []struct {
		endpoint string
		status   int
	}{{endpointAPI, http.StatusNoContent}, {endpointMetrics, http.StatusAccepted}} {
		listening := next()
		assert.Equal(t, "listening", listening["msg"])
		assert.Equal(t, want.endpoint, listening["endpoint"])
		addr, ok := listening["addr"].(string)
		require.True(t, ok)
		_, port, err := net.SplitHostPort(addr)
		require.NoError(t, err)
		assert.NotEqual(t, "0", port, "the entry names the port bound")
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/", nil)
		require.NoError(t, err)
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
		assert.Equal(t, want.status, res.StatusCode, want.endpoint)
	}

	cancel()
	assert.Equal(t, "shutting down", next()["msg"])
	<-stopped
	require.NoError(t, <-served)
}

// freeAddr is a loopback address nothing listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	return addr
}

// An address it cannot bind, the API's or the metrics', fails the server
// before it says it listens on either, and releases the one it bound.
func TestServe_AnAddressInUseIsNoListening(t *testing.T) {
	var lc net.ListenConfig
	taken, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { assert.NoError(t, taken.Close()) }()
	inUse := taken.Addr().String()
	for _, tt := range []struct {
		name  string
		taken int // the endpoint whose address is in use
	}{
		{"the API's", 0},
		{"the metrics'", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			addrs := []string{freeAddr(t), freeAddr(t)}
			addrs[tt.taken] = inUse
			endpoints := []endpoint{
				{name: endpointAPI, addr: addrs[0], handler: http.NotFoundHandler()},
				{name: endpointMetrics, addr: addrs[1], handler: http.NotFoundHandler()},
			}
			var logs bytes.Buffer
			err := serve(t.Context(), func() {}, testSettings(t), newLogger(&logs, slog.LevelInfo), endpoints...)
			require.ErrorContains(t, err, "listening on "+inUse)
			assert.Empty(t, logs.String())
			for i, addr := range addrs {
				if i == tt.taken {
					continue
				}
				rebound, err := lc.Listen(t.Context(), "tcp", addr)
				require.NoError(t, err, "%s is released", addr)
				assert.NoError(t, rebound.Close())
			}
		})
	}
}

// A failure no route codes is answered by what the database said of the
// request's transaction, whatever the request's context says: an abort to
// keep transactions serializable kept nothing, so it may be sent again
// (503 with Retry-After, WARN); an unanswered COMMIT may have been applied
// (500 of its own code, ERROR). Each verdict is counted, and logged even
// when an unanswered COMMIT's settle outran the request's deadline or the
// client left. Only then does the context
// decide: a deadline that passed is 504, a client that left gets no
// answer. Anything else is a server fault. No answer carries the cause's
// text.
func TestServer_FailAnswersTheDatabasesVerdict(t *testing.T) {
	serialization := fmt.Errorf("quarry: products: owner: %w: ERROR: could not serialize access (SQLSTATE 40001)", quarry.ErrSerialization)
	commitUnknown := fmt.Errorf("quarry: products: commit: %w: unexpected EOF", quarry.ErrCommitUnknown)
	fault := errors.New("quarry: products: owner: SQLSTATE XX000")
	live := func(ctx context.Context) context.Context { return ctx }
	expired := func(ctx context.Context) context.Context {
		ctx, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
		t.Cleanup(cancel)
		return ctx
	}
	left := func(ctx context.Context) context.Context {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		return ctx
	}
	for _, tc := range []struct {
		name       string
		ctx        func(context.Context) context.Context
		err        error
		status     int // 0: no answer is written
		code       string
		retryAfter string
		level, msg string
		verdict    string // the verdict counted; none when empty
	}{
		{"serialization", live, serialization, http.StatusServiceUnavailable, codeSerialization, serializationRetryAfter, "WARN", "transaction aborted to keep transactions serializable", verdictSerialization},
		{"commit unknown", live, commitUnknown, http.StatusInternalServerError, codeCommitUnknown, "", "ERROR", "commit outcome unknown", verdictCommitUnknown},
		{"server fault", live, fault, http.StatusInternalServerError, codeInternal, "", "ERROR", "request failed", ""},
		{"serialization past the deadline", expired, serialization, http.StatusServiceUnavailable, codeSerialization, serializationRetryAfter, "WARN", "transaction aborted to keep transactions serializable", verdictSerialization},
		{"commit unknown past the deadline", expired, commitUnknown, http.StatusInternalServerError, codeCommitUnknown, "", "ERROR", "commit outcome unknown", verdictCommitUnknown},
		{"server fault past the deadline", expired, fault, http.StatusGatewayTimeout, codeTimeout, "", "WARN", "request deadline exceeded", ""},
		{"serialization after the client left", left, serialization, 0, "", "", "WARN", "transaction aborted to keep transactions serializable", verdictSerialization},
		{"commit unknown after the client left", left, commitUnknown, 0, "", "", "ERROR", "commit outcome unknown", verdictCommitUnknown},
		{"server fault after the client left", left, fault, 0, "", "", "DEBUG", "request cancelled", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			m, _ := testMetrics(t)
			s := &server{log: newLogger(&logs, slog.LevelDebug), metrics: m}
			binding, err := quarryhttp.New(quarryhttp.WithErrorHandler(s.fail))
			require.NoError(t, err)
			s.binding = binding
			rec := httptest.NewRecorder()
			ctx := tc.ctx(t.Context())
			s.fail(rec, httptest.NewRequestWithContext(ctx, http.MethodPatch, "/api/products/p03", nil), tc.err)
			for _, verdict := range []string{verdictSerialization, verdictCommitUnknown} {
				want := 0.0
				if verdict == tc.verdict {
					want = 1
				}
				counted := testutil.ToFloat64(m.verdicts.WithLabelValues(verdict))
				assert.InDelta(t, want, counted, 0, verdict)
			}
			entries := logEntries(t, &logs)
			require.Len(t, entries, 1)
			assert.Equal(t, tc.level, entries[0]["level"])
			assert.Equal(t, tc.msg, entries[0]["msg"])
			if tc.status == 0 {
				assert.Equal(t, true, entries[0]["client_left"])
				assert.Empty(t, rec.Header(), "no answer to a client that left")
				assert.Empty(t, rec.Body.Bytes())
				return
			}
			assert.Equal(t, tc.status, rec.Code)
			assert.Equal(t, tc.retryAfter, rec.Header().Get("Retry-After"))
			var answer map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &answer), rec.Body.String())
			assert.Equal(t, tc.code, answer["code"])
			assert.NotContains(t, rec.Body.String(), "SQLSTATE", "no internals")
		})
	}
}
