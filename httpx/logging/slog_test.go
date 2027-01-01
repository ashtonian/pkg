//go:build unit

package logging

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

const slogSecret = "credential-marker"

type slogRequestIDKey struct{}

// requestIDHandler adds the request ID in the entry's context, the way a
// service's handler adds the ids of the work an entry belongs to.
type requestIDHandler struct {
	slog.Handler
}

func (h requestIDHandler) Handle(ctx context.Context, record slog.Record) error {
	id, ok := ctx.Value(slogRequestIDKey{}).(string)
	if ok {
		record.AddAttrs(slog.String("request_id", id))
	}
	err := h.Handler.Handle(ctx, record)
	return err
}

// slogRoundTrip sends one credential-bearing request through a
// Transport whose hook writes JSON at level, and returns the output
// and its entries.
func slogRoundTrip(t *testing.T, level slog.Level, base httpxtest.RoundTripFunc) (string, []map[string]any) {
	t.Helper()
	var out bytes.Buffer
	handler := requestIDHandler{Handler: slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: level})}
	logger := slog.New(handler)
	lt := httpxtest.Must(New(base, NewSlogHook(logger)))

	ctx := context.WithValue(t.Context(), slogRequestIDKey{}, "req-1")
	target := "https://api.example.com/items?access_token=" + slogSecret
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+slogSecret)
	req.Header.Set("Accept", "application/json")
	resp, err := lt.RoundTrip(req)
	if err == nil {
		closeErr := resp.Body.Close()
		if closeErr != nil {
			t.Error(closeErr)
		}
	}

	var entries []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(out.Bytes()))
	for scanner.Scan() {
		var entry map[string]any
		decodeErr := json.Unmarshal(scanner.Bytes(), &entry)
		if decodeErr != nil {
			t.Fatalf("entry is not JSON: %v: %s", decodeErr, scanner.Text())
		}
		entries = append(entries, entry)
	}
	written := out.String()
	return written, entries
}

func slogResponder(status int) httpxtest.RoundTripFunc {
	responder := func(*http.Request) (*http.Response, error) {
		resp := &http.Response{
			StatusCode: status,
			Header:     http.Header{"Set-Cookie": {"session=" + slogSecret}, "Content-Type": {"application/json"}},
			Body:       http.NoBody,
		}
		return resp, nil
	}
	return responder
}

func slogFailer(req *http.Request) (*http.Response, error) {
	err := &url.Error{Op: "Get", URL: req.URL.String(), Err: errors.New("dial failed")}
	return nil, err
}

func TestSlogLoggingHookWritesOneEntryPerRoundTrip(t *testing.T) {
	tests := []struct {
		name       string
		base       httpxtest.RoundTripFunc
		wantLevel  string
		wantStatus any
		wantError  bool
	}{
		{name: "response", base: slogResponder(http.StatusOK), wantLevel: "INFO", wantStatus: float64(200)},
		{name: "client error status", base: slogResponder(http.StatusNotFound), wantLevel: "INFO", wantStatus: float64(404)},
		{name: "server error status", base: slogResponder(http.StatusServiceUnavailable), wantLevel: "WARN", wantStatus: float64(503)},
		{name: "transport error", base: slogFailer, wantLevel: "WARN", wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, entries := slogRoundTrip(t, slog.LevelInfo, tt.base)
			if strings.Contains(out, slogSecret) {
				t.Fatalf("output carries the credential: %s", out)
			}
			if len(entries) != 1 {
				t.Fatalf("got %d entries, want 1: %s", len(entries), out)
			}
			entry := entries[0]
			if entry["msg"] != slogResponseMessage || entry["level"] != tt.wantLevel {
				t.Errorf("msg=%v level=%v, want %q at %s", entry["msg"], entry["level"], slogResponseMessage, tt.wantLevel)
			}
			if entry["method"] != http.MethodGet || entry["request_id"] != "req-1" {
				t.Errorf("method=%v request_id=%v", entry["method"], entry["request_id"])
			}
			loggedURL, _ := entry["url"].(string)
			if !strings.HasPrefix(loggedURL, "https://api.example.com/items?access_token=") {
				t.Errorf("url=%q", loggedURL)
			}
			if entry["status"] != tt.wantStatus {
				t.Errorf("status=%v, want %v", entry["status"], tt.wantStatus)
			}
			loggedError, hasError := entry["error"].(string)
			if hasError != tt.wantError {
				t.Errorf("error=%v, want one: %t", entry["error"], tt.wantError)
			}
			if tt.wantError && !strings.Contains(loggedError, "dial failed") {
				t.Errorf("error=%q does not name the cause", loggedError)
			}
			_, hasDuration := entry["duration"].(float64)
			if !hasDuration {
				t.Errorf("duration=%v", entry["duration"])
			}
			_, hasHeaders := entry["headers"]
			if hasHeaders {
				t.Errorf("headers logged above Debug: %v", entry["headers"])
			}
		})
	}
}

func TestSlogLoggingHookAddsRequestAndHeadersAtDebug(t *testing.T) {
	out, entries := slogRoundTrip(t, slog.LevelDebug, slogResponder(http.StatusOK))
	if strings.Contains(out, slogSecret) {
		t.Fatalf("output carries the credential: %s", out)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want a request and a response: %s", len(entries), out)
	}
	request, response := entries[0], entries[1]
	if request["msg"] != slogRequestMessage || request["level"] != "DEBUG" {
		t.Errorf("request entry: msg=%v level=%v", request["msg"], request["level"])
	}
	if response["msg"] != slogResponseMessage || response["level"] != "INFO" {
		t.Errorf("response entry: msg=%v level=%v", response["msg"], response["level"])
	}
	tests := []struct {
		name   string
		entry  map[string]any
		header string
		want   string
	}{
		{name: "request credential", entry: request, header: "Authorization", want: Redacted},
		{name: "request header", entry: request, header: "Accept", want: "application/json"},
		{name: "response credential", entry: response, header: "Set-Cookie", want: Redacted},
		{name: "response header", entry: response, header: "Content-Type", want: "application/json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			headers, _ := tt.entry["headers"].(map[string]any)
			values, _ := headers[tt.header].([]any)
			if len(values) != 1 || values[0] != tt.want {
				t.Errorf("%s=%v, want [%s]", tt.header, headers[tt.header], tt.want)
			}
		})
	}
}

func TestSlogLoggingHookWritesNothingBelowTheLoggersLevel(t *testing.T) {
	out, _ := slogRoundTrip(t, slog.LevelWarn, slogResponder(http.StatusOK))
	if out != "" {
		t.Errorf("a response at Info was written to a Warn logger: %s", out)
	}
}

// The redactor sees every URL a snapshot holds, so its calls show whether the
// transport built one.
func TestARecordNobodyWritesBuildsNoSnapshot(t *testing.T) {
	at := func(level slog.Level) Hook {
		var out bytes.Buffer
		handler := slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: level})
		hook := NewSlogHook(slog.New(handler))
		return hook
	}
	tests := []struct {
		name  string
		hook  Hook
		base  httpxtest.RoundTripFunc
		built bool
	}{
		{name: "a success at Warn", hook: at(slog.LevelWarn), base: slogResponder(http.StatusOK)},
		{name: "a server error at Warn", hook: at(slog.LevelWarn), base: slogResponder(http.StatusBadGateway), built: true},
		{name: "a failure at Warn", hook: at(slog.LevelWarn), base: slogFailer, built: true},
		{name: "a failure above Warn", hook: at(slog.LevelError), base: slogFailer},
		{name: "a success at Info", hook: at(slog.LevelInfo), base: slogResponder(http.StatusOK), built: true},
		{name: "no hook", base: slogResponder(http.StatusOK)},
		{name: "a hook of the caller's", hook: &StructuredHook{}, base: slogResponder(http.StatusOK), built: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			built := false
			transport, err := New(tt.base, tt.hook, WithURLRedactor(func(u url.URL) (url.URL, error) {
				built = true
				return u, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/items", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := transport.RoundTrip(req)
			if err == nil {
				closeErr := resp.Body.Close()
				if closeErr != nil {
					t.Error(closeErr)
				}
			}
			if built != tt.built {
				t.Errorf("built a snapshot: %t, want %t", built, tt.built)
			}
		})
	}
}

func TestSlogLoggingHookWithoutLogger(t *testing.T) {
	lt := httpxtest.Must(New(slogResponder(http.StatusOK), NewSlogHook(nil)))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := lt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	closeErr := resp.Body.Close()
	if closeErr != nil {
		t.Error(closeErr)
	}
}

// The URL redactor sees the response's Location only when its headers are
// copied, so its calls show whether they were.
func TestHeadersAreCopiedOnlyForAnEntryThatHasThem(t *testing.T) {
	const moved = "https://api.example.com/moved"
	tests := []struct {
		name        string
		level       slog.Level // when the request is sent
		answered    slog.Level // when the response arrives
		wantHeaders bool
	}{
		{"at Info", slog.LevelInfo, slog.LevelInfo, false},
		{"at Debug", slog.LevelDebug, slog.LevelDebug, true},
		{"lowered to Debug during the request", slog.LevelInfo, slog.LevelDebug, true},
		{"raised to Info during the request", slog.LevelDebug, slog.LevelInfo, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var level slog.LevelVar
			level.Set(tt.level)
			var out bytes.Buffer
			hook := NewSlogHook(slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: &level})))
			base := httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
				out.Reset()
				level.Set(tt.answered)
				resp := httpxtest.Reply(http.StatusCreated, "", "Location", moved)
				return resp, nil
			})
			copied := false
			transport := httpxtest.Must(New(base, hook, WithURLRedactor(func(u url.URL) (url.URL, error) {
				if u.Path == "/moved" {
					copied = true
				}
				return u, nil
			})))
			err := httpxtest.Send(t, transport, "https://api.example.com/items")
			if err != nil {
				t.Fatal(err)
			}
			if copied != tt.wantHeaders {
				t.Errorf("copied the headers: %t, want %t", copied, tt.wantHeaders)
			}
			written := strings.Contains(out.String(), moved)
			if written != tt.wantHeaders {
				t.Errorf("wrote the headers: %t, want %t: %s", written, tt.wantHeaders, out.String())
			}
		})
	}
}
