//go:build unit

package httpx_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/logging"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/retry"
)

const benchURL = "https://api.example.com/v1/users/42?expand=team&fields=name"

// benchUser is the document a benchmarked origin answers with.
type benchUser struct {
	ID      int      `json:"id"`
	Name    string   `json:"name"`
	Email   string   `json:"email"`
	Active  bool     `json:"active"`
	Created string   `json:"created"`
	Roles   []string `json:"roles"`
}

func newBenchUser(id int) benchUser {
	user := benchUser{ID: id, Name: "Ada Lovelace", Email: "ada@example.com", Active: true, Created: "2026-01-02T15:04:05Z", Roles: []string{"admin", "author"}}
	return user
}

// benchOrigin answers every request at once with status, body and the headers a
// JSON API sends, kv among them, and a conditional request with a 304. It opens
// no connection, so what a benchmark over it measures beyond the "none" case is
// the layers' own cost.
func benchOrigin(status int, body []byte, kv ...string) http.RoundTripper {
	header := http.Header{
		"Content-Type":  {"application/json"},
		"Date":          {time.Now().UTC().Format(http.TimeFormat)},
		"Server":        {"origin"},
		"X-Request-Id":  {"0197f0a2c5d07d4f"},
		"Cache-Control": {"no-store"},
	}
	for i := 0; i+1 < len(kv); i += 2 {
		header.Set(kv[i], kv[i+1])
	}
	answer := func(req *http.Request) (*http.Response, error) {
		resp := &http.Response{
			Status: "200 OK", StatusCode: status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
			Header: header.Clone(), Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: req,
		}
		validator := req.Header.Get("If-None-Match")
		if validator != "" {
			resp.Status, resp.StatusCode = "304 Not Modified", http.StatusNotModified
			resp.Body, resp.ContentLength = http.NoBody, 0
		}
		return resp, nil
	}
	origin := httpxtest.RoundTripFunc(answer)
	return origin
}

func benchRequest(tb testing.TB, url string) *http.Request {
	tb.Helper()
	req := httpxtest.NewGet(tb, url)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "bench/1.0")
	req.Header.Set("Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	return req
}

// roundTrip sends req through rt and reads the response to its end.
func roundTrip(b *testing.B, rt http.RoundTripper, req *http.Request) {
	b.Helper()
	resp, err := rt.RoundTrip(req)
	if err != nil {
		b.Fatal(err)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	if err != nil {
		b.Fatal(err)
	}
	err = resp.Body.Close()
	if err != nil {
		b.Fatal(err)
	}
}

func gzipped(tb testing.TB, data []byte) []byte {
	tb.Helper()
	var out bytes.Buffer
	zip := gzip.NewWriter(&out)
	_, err := zip.Write(data)
	if err != nil {
		tb.Fatal(err)
	}
	err = zip.Close()
	if err != nil {
		tb.Fatal(err)
	}
	compressed := out.Bytes()
	return compressed
}

// writtenNowhere formats each entry and drops it. slog.DiscardHandler is never
// enabled, so a hook would skip the work these benchmarks measure.
func writtenNowhere() *slog.Logger {
	handler := slog.NewJSONHandler(io.Discard, nil) //nolint:sloglint // see above
	logger := slog.New(handler)
	return logger
}

// BenchmarkLayer sends one request through each layer alone, and through the
// stacks a client builds, over an origin that costs no I/O. Take "none" from a
// case for the layer's own cost.
func BenchmarkLayer(b *testing.B) {
	document := httpxtest.Must(json.Marshal(newBenchUser(42)))
	plain := benchOrigin(http.StatusOK, document)
	compressed := benchOrigin(http.StatusOK, gzipped(b, document), "Content-Encoding", "gzip")
	fresh := benchOrigin(http.StatusOK, document, "Cache-Control", "max-age=3600")
	varying := benchOrigin(http.StatusOK, document, "Cache-Control", "max-age=3600", "Vary", "Accept-Encoding, Accept")
	stale := benchOrigin(http.StatusOK, document, "Cache-Control", "no-cache", "ETag", `"v1"`)
	bearer := auth.NewBearer("token")
	source := httpxtest.Must(auth.NewTokenSource("token", time.Time{}, func(context.Context) (string, time.Time, error) {
		return "token", time.Time{}, nil
	}))
	discarded := writtenNowhere()

	for _, bm := range []struct {
		name   string
		origin http.RoundTripper
		opts   []httpx.Option
	}{
		{"none", plain, nil},
		{"compression/identity", plain, []httpx.Option{httpx.WithCompression()}},
		{"compression/gzip", compressed, []httpx.Option{httpx.WithCompression()}},
		{"breaker", plain, []httpx.Option{httpx.WithCircuitBreaker()}},
		{"breaker/ratio", plain, []httpx.Option{httpx.WithCircuitBreaker(breaker.WithFailureRatio(0.5, 20))}},
		{"concurrency", plain, []httpx.Option{httpx.WithConcurrencyLimit(100)}},
		{"rate", plain, []httpx.Option{httpx.WithRateLimit(1e9, 1e9)}},
		{"retry", plain, []httpx.Option{httpx.WithRetry()}},
		{"retry/timeout", plain, []httpx.Option{httpx.WithRetry(retry.WithAttemptTimeout(9 * time.Second))}},
		{"retry/budget", plain, []httpx.Option{httpx.WithRetry(), httpx.WithBudget(httpxtest.Must(retry.NewBudget(0.2, 10)))}},
		{"hedging", plain, []httpx.Option{httpx.WithHedging(time.Hour)}},
		{"cache/bypass", plain, []httpx.Option{httpx.WithCache(nil)}},
		{"cache/hit", fresh, []httpx.Option{httpx.WithCache(nil)}},
		{"cache/hit-vary", varying, []httpx.Option{httpx.WithCache(nil)}},
		{"cache/validated", stale, []httpx.Option{httpx.WithCache(nil)}},
		{"auth", plain, []httpx.Option{httpx.WithAuth("https://api.example.com", bearer)}},
		{"auth/other-origin", plain, []httpx.Option{httpx.WithAuth("https://other.example.com", bearer)}},
		{"token", plain, []httpx.Option{httpx.WithTokenAuth("https://api.example.com", source)}},
		{"metrics", plain, []httpx.Option{httpx.WithMetrics(&metrics.CountingHook{})}},
		{"logging/noop", plain, []httpx.Option{httpx.WithLogging(nil)}},
		{"logging/slog", plain, []httpx.Option{httpx.WithLogging(logging.NewSlogHook(discarded))}},
		{"logging/structured", plain, []httpx.Option{httpx.WithLogging(&logging.StructuredHook{LogFunc: func(logging.Entry) {}})}},
	} {
		b.Run(bm.name, func(b *testing.B) {
			opts := append([]httpx.Option{httpx.WithTransport(bm.origin)}, bm.opts...)
			client := httpxtest.Must(httpx.NewClient(opts...))
			req := benchRequest(b, benchURL)
			roundTrip(b, client.Transport, req)
			b.ReportAllocs()
			for b.Loop() {
				roundTrip(b, client.Transport, req)
			}
		})
	}

	b.Run("cache/miss", func(b *testing.B) {
		client := httpxtest.Must(httpx.NewClient(httpx.WithTransport(fresh), httpx.WithCache(nil)))
		b.ReportAllocs()
		n := 0
		for b.Loop() {
			n++
			req := benchRequest(b, fmt.Sprintf("https://api.example.com/v1/users/%d", n))
			roundTrip(b, client.Transport, req)
		}
	})
}

// BenchmarkStack sends one request through the clients callers build: the
// standard one, and one with every layer, whose cache answers or does not.
func BenchmarkStack(b *testing.B) {
	document := httpxtest.Must(json.Marshal(newBenchUser(42)))
	plain := benchOrigin(http.StatusOK, document)
	fresh := benchOrigin(http.StatusOK, document, "Cache-Control", "max-age=3600")
	every := []httpx.Option{
		httpx.WithCompression(),
		httpx.WithCircuitBreaker(),
		httpx.WithConcurrencyLimit(100),
		httpx.WithRateLimit(1e9, 1e9),
		httpx.WithRetry(),
		httpx.WithHedging(time.Hour),
		httpx.WithCache(nil),
		httpx.WithAuth("https://api.example.com", auth.NewBearer("token")),
		httpx.WithMetrics(&metrics.CountingHook{}),
		httpx.WithLogging(logging.NewSlogHook(writtenNowhere())),
	}
	for _, bm := range []struct {
		name   string
		client *http.Client
	}{
		{"bare", &http.Client{Transport: plain}},
		{"standard", httpxtest.Must(httpx.NewStandard(httpx.WithTransport(plain)))},
		{"every/origin", httpxtest.Must(httpx.NewClient(append([]httpx.Option{httpx.WithTransport(plain)}, every...)...))},
		{"every/cached", httpxtest.Must(httpx.NewClient(append([]httpx.Option{httpx.WithTransport(fresh)}, every...)...))},
	} {
		b.Run(bm.name, func(b *testing.B) {
			req := benchRequest(b, benchURL)
			do := httpxtest.RoundTripFunc(bm.client.Do)
			roundTrip(b, do, req)
			b.ReportAllocs()
			for b.Loop() {
				roundTrip(b, do, req)
			}
		})
	}
}

// BenchmarkHelper calls the typed helpers over an origin that costs no I/O, with
// a small document and one of about 200 kB.
func BenchmarkHelper(b *testing.B) {
	users := make([]benchUser, 2000)
	for i := range users {
		users[i] = newBenchUser(i)
	}
	small := &http.Client{Transport: benchOrigin(http.StatusOK, httpxtest.Must(json.Marshal(users[0])))}
	large := &http.Client{Transport: benchOrigin(http.StatusOK, httpxtest.Must(json.Marshal(users)))}
	problem := &http.Client{Transport: benchOrigin(http.StatusNotFound, []byte(`{"type":"about:blank","title":"Not Found","status":404}`), "Content-Type", "application/problem+json")}
	ctx := b.Context()

	b.Run("get/small", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _, err := httpx.Get[benchUser](ctx, small, benchURL)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("get/large", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _, err := httpx.Get[[]benchUser](ctx, large, benchURL)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("get/raw", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _, err := httpx.Get[json.RawMessage](ctx, large, benchURL)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("get/options", func(b *testing.B) {
		opts := []httpx.DecodeOption{httpx.WithResponseCodecs(httpx.JSON), httpx.WithProblemErrors()}
		b.ReportAllocs()
		for b.Loop() {
			_, _, err := httpx.Get[benchUser](ctx, small, benchURL, opts...)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("get/problem", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _, err := httpx.Get[benchUser](ctx, problem, benchURL, httpx.WithProblemErrors())
			_, refused := errors.AsType[*httpx.StatusError](err)
			if !refused {
				b.Fatal(err)
			}
		}
	})
	b.Run("post/small", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _, err := httpx.Post[benchUser](ctx, small, benchURL, users[0])
			if err != nil {
				b.Fatal(err)
			}
		}
	})
}
