//go:build unit

package httpx

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

func cacheQuery(t *testing.T, rt http.RoundTripper, body, directives string, status int) string {
	t.Helper()
	req := must(http.NewRequestWithContext(t.Context(), methodQuery, itemsURL, strings.NewReader(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "identity")
	if directives != "" {
		req.Header.Set("Cache-Control", directives)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status {
		t.Fatalf("QUERY %q %q returned %d %q, %v, want %d", body, directives, resp.StatusCode, b, err, status)
	}
	got := string(b)
	return got
}

func TestQueryCacheRevalidation(t *testing.T) {
	for _, tt := range []struct{ name, policy string }{
		{"synchronous", "max-age=0"},
		{"background", "max-age=0, stale-while-revalidate=60"},
		{"fallback", "max-age=0, stale-if-error=60"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := &origin{respond: func(n int, req *http.Request) *http.Response {
					body, err := io.ReadAll(req.Body)
					_ = req.Body.Close()
					media := req.Header.Get("Content-Type")
					encoding := req.Header.Get("Content-Encoding")
					if err != nil || req.Method != methodQuery || string(body) != "{}" || media != "application/json" || encoding != "identity" {
						t.Errorf("request %d: %s %q %v, %v", n, req.Method, body, req.Header, err)
					}
					if n == 1 {
						resp := reply(200, "result", "Cache-Control", tt.policy, "ETag", `"v1"`)
						return resp
					}
					tag := req.Header.Get("If-None-Match")
					if tag != `"v1"` {
						t.Errorf("If-None-Match = %q", tag)
					}
					if tt.name == "fallback" {
						resp := reply(503, "busy")
						return resp
					}
					resp := reply(304, "", "Cache-Control", "max-age=60", "ETag", `"v1"`)
					return resp
				}}
				cache := must(NewCacheTransport(o, nil, WithQueryCache(2)))
				defer func() { _ = cache.Close() }()
				for range 2 {
					got := cacheQuery(t, cache, "{}", "", 200)
					if got != "result" {
						t.Fatalf("response = %q", got)
					}
				}
				synctest.Wait()
				if tt.name == "fallback" {
					cacheQuery(t, cache, "{}", "only-if-cached", 504)
					cacheQuery(t, cache, "{}", "no-cache", 503)
				} else {
					got := cacheQuery(t, cache, "{}", "only-if-cached", 200)
					if got != "result" {
						t.Fatalf("after 304 got %q", got)
					}
				}
				cacheQuery(t, cache, "[]", "only-if-cached", 504)
			})
		})
	}
}

func TestQueryCacheDoesNotPublishAcrossWrite(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	o := &origin{respond: func(_ int, req *http.Request) *http.Response {
		closeRequestBody(req)
		if req.Method == http.MethodPost {
			resp := reply(204, "")
			return resp
		}
		close(started)
		<-release
		resp := reply(200, "before", "Cache-Control", "max-age=60")
		return resp
	}}
	cache := newCache(t, o, WithQueryCache(2))
	done := make(chan struct{})
	go func() {
		defer close(done)
		cacheQuery(t, cache, "{}", "", 200)
	}()
	<-started
	sendUnsafe(t, cache, http.MethodPost, itemsURL)
	close(release)
	<-done
	cacheQuery(t, cache, "{}", "only-if-cached", 504)
}

func TestQueryCacheUnkeyableContent(t *testing.T) {
	for _, tt := range []struct {
		name    string
		length  int64
		stream  bool
		media   string
		data    string
		readErr error
	}{
		{"known oversize", 3, false, "application/json", "123", nil},
		{"unknown oversize", -1, false, "application/json", "123456", nil},
		{"short", 2, false, "application/json", "1", nil},
		{"read failure", 2, false, "application/json", "1", io.ErrUnexpectedEOF},
		{"failure with over-limit byte", -1, false, "application/json", "123", io.ErrUnexpectedEOF},
		{"invalid type", 2, false, "invalid", "12", nil},
		{"stream", -1, true, "application/json", "12", nil},
		{"no type", 2, false, "", "12", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := &origin{respond: func(_ int, req *http.Request) *http.Response {
				got, err := io.ReadAll(req.Body)
				_ = req.Body.Close()
				if string(got) != tt.data || !errors.Is(err, tt.readErr) {
					t.Errorf("forwarded %q, %v", got, err)
				}
				resp := reply(200, "result", "Cache-Control", "max-age=60")
				return resp
			}}
			cache := newCache(t, o, WithQueryCache(2))
			for range 2 {
				req := must(http.NewRequestWithContext(t.Context(), methodQuery, itemsURL, strings.NewReader(tt.data)))
				if tt.media != "" {
					req.Header.Set("Content-Type", tt.media)
				}
				req.ContentLength = tt.length
				if tt.stream {
					req.GetBody = nil
				}
				body := &trackedBody{Reader: req.Body}
				if tt.readErr != nil {
					body.Reader = iotest.DataErrReader(io.MultiReader(req.Body, errReader{tt.readErr}))
				}
				req.Body = body
				resp, err := cache.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if !body.wasClosed() {
					t.Error("request body left open")
				}
			}
			n := o.count()
			if n != 2 {
				t.Fatalf("unkeyable requests sent = %d", n)
			}
		})
	}
}

func TestQueryCacheCancellationDuringRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		reader, writer := io.Pipe()
		defer func() { _ = writer.Close() }()
		req := must(http.NewRequestWithContext(ctx, methodQuery, itemsURL, strings.NewReader("12")))
		req.Body = reader
		req.Header.Set("Content-Type", "application/json")
		o := &origin{respond: func(_ int, _ *http.Request) *http.Response {
			t.Error("forwarded canceled request")
			resp := reply(200, "")
			return resp
		}}
		cache := must(NewCacheTransport(o, nil, WithQueryCache(2)))
		defer func() { _ = cache.Close() }()
		done := make(chan error, 1)
		go func() {
			resp, err := cache.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			done <- err
		}()
		_, err := writer.Write([]byte("1"))
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		err = <-done
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation returned %v", err)
		}
	})
}

func TestQueryCacheBoundsAndStore(t *testing.T) {
	store := must(NewMemoryCache(WithMaxEntries(2)))
	_, err := NewCacheTransport(http.DefaultTransport, store, WithQueryCache(-1))
	if !errors.Is(err, errInvalidConfig) {
		t.Fatalf("negative bound: %v", err)
	}
	_, err = NewCacheTransport(http.DefaultTransport, &controlledCacheStore{CacheStore: store}, WithQueryCache(2))
	if !errors.Is(err, errInvalidConfig) {
		t.Fatalf("store without target invalidation: %v", err)
	}

	o := &origin{respond: func(_ int, req *http.Request) *http.Response {
		closeRequestBody(req)
		resp := reply(200, "result", "Cache-Control", "max-age=60")
		return resp
	}}
	cache := must(NewCacheTransport(o, store, WithQueryCache(2)))
	defer func() { _ = cache.Close() }()
	for _, body := range []string{"1", "2", "3"} {
		cacheQuery(t, cache, body, "", 200)
	}
	cacheQuery(t, cache, "1", "only-if-cached", 504)
	cacheQuery(t, cache, "2", "only-if-cached", 200)
	cacheQuery(t, cache, "3", "only-if-cached", 200)
	cacheQuery(t, cache, "4", "no-store", 200)
	cacheQuery(t, cache, "4", "only-if-cached", 504)
	sendUnsafe(t, cache, http.MethodPut, itemsURL)
	n, size := store.Len(), store.Bytes()
	if n != 0 || size != 0 {
		t.Fatalf("after write: %d entries, %d bytes", n, size)
	}
}

func TestQueryReplayLimits(t *testing.T) {
	for _, tt := range []struct {
		name     string
		method   string
		body     string
		length   int64
		attempts int
	}{
		{"over limit", methodQuery, "123", 0, 1},
		{"at limit", methodQuery, "12", 0, 2},
		{"known length", methodQuery, "12", 2, 2},
		{"short", methodQuery, "1", 2, 1},
		{"excess", methodQuery, "12", 1, 1},
		{"lowercase", "query", "12", 0, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				up := &scriptedUpstream{statuses: []int{503}}
				retrying := must(NewRetryTransport(up,
					WithBackoff(time.Millisecond, 10*time.Millisecond, 2), WithMaxReplayBytes(2), WithMaxAttempts(2)))
				req := must(http.NewRequestWithContext(t.Context(), tt.method, itemsURL, opaqueBody(tt.body)))
				req.ContentLength = tt.length
				resp, err := retrying.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				n := up.attempts()
				if n != tt.attempts {
					t.Fatalf("got %d attempts, want %d", n, tt.attempts)
				}
			})
		})
	}
}

func TestQueryHedgesOnlyByOptIn(t *testing.T) {
	for _, optIn := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			up := newHedgedUpstream(func(int) time.Duration { return time.Second })
			var opts []HedgingOption
			want := 1
			if optIn {
				opts = append(opts, WithHedgeIf(func(req *http.Request) bool {
					ok := req.Method == methodQuery
					return ok
				}))
				want = 2
			}
			transport := must(NewHedgingTransport(up, time.Millisecond, opts...))
			req := must(http.NewRequestWithContext(t.Context(), methodQuery, itemsURL, strings.NewReader("{}")))
			resp, err := transport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			launches := up.launches()
			if len(launches) != want {
				t.Fatalf("opt-in %t: %d launches, want %d", optIn, len(launches), want)
			}
		})
	}
}

func TestQueryCacheKeysTheSentBody(t *testing.T) {
	o := &origin{respond: func(_ int, req *http.Request) *http.Response {
		body, err := io.ReadAll(req.Body)
		closeRequestBody(req)
		if err != nil {
			t.Error(err)
		}
		resp := reply(200, string(body), "Cache-Control", "max-age=60")
		return resp
	}}
	cache := newCache(t, o, WithQueryCache(2))
	for _, data := range []string{"{}", "[]", "{}"} {
		req := must(http.NewRequestWithContext(t.Context(), methodQuery, itemsURL, strings.NewReader("{}")))
		req.Header.Set("Content-Type", "application/json")
		// A caller replaced Body but left GetBody pointing to the original.
		body := &trackedBody{Reader: strings.NewReader(data)}
		req.Body = body
		resp, err := cache.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || string(got) != data || !body.wasClosed() {
			t.Fatalf("sent %s, received %s, closed=%t, %v", data, got, body.wasClosed(), err)
		}
	}
	n := o.count()
	if n != 2 {
		t.Fatalf("got %d origin calls, want one per body", n)
	}
}
