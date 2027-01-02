//go:build unit

package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/limit"
)

// A cache hit or stale fallback must not turn a caller's cancelled operation
// into success. Exercise http.Client as a consumer, including error wrapping.
func TestCachePreservesCallerContextErrors(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		for _, duringRevalidation := range []bool{false, true} {
			t.Run(fmt.Sprintf("deadline=%t/revalidating=%t", deadline, duringRevalidation), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var cancel context.CancelFunc
					calls := 0
					base := httpxtest.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
						calls++
						if calls == 1 {
							cc := "max-age=60"
							if duringRevalidation {
								cc = "max-age=0, stale-if-error=60"
							}
							response := httpxtest.Reply(200, "cached", "Cache-Control", cc, "ETag", `"v1"`)
							return response, nil
						}
						if deadline {
							<-req.Context().Done()
						} else {
							cancel()
						}
						err := fmt.Errorf("upstream: %w", req.Context().Err())
						return nil, err
					})
					cache := httpxtest.Must(New(base, nil))
					defer httpxtest.Close(t, cache)
					httpxtest.Get(t, cache, httpxtest.ItemsURL)

					var ctx context.Context
					want := context.Canceled
					if deadline {
						ctx, cancel = context.WithTimeout(context.Background(), time.Second)
						want = context.DeadlineExceeded
					} else {
						ctx, cancel = context.WithCancel(context.Background())
					}
					defer cancel()
					if !duringRevalidation {
						if deadline {
							<-ctx.Done()
						} else {
							cancel()
						}
					}
					req, err := http.NewRequestWithContext(ctx, http.MethodGet, httpxtest.ItemsURL, nil)
					if err != nil {
						t.Fatal(err)
					}
					client := &http.Client{Transport: cache}
					resp, err := client.Do(req)
					if resp != nil {
						_ = resp.Body.Close()
					}
					if !errors.Is(err, want) || resp != nil {
						t.Fatalf("response=%v error=%v; want no response and %v", resp, err, want)
					}
					wantCalls := 1
					if duringRevalidation {
						wantCalls = 2
					}
					if calls != wantCalls {
						t.Fatalf("origin calls=%d; want %d", calls, wantCalls)
					}
				})
			})
		}
	}
}

func TestCacheStaleFallbackForLocalRefusal(t *testing.T) {
	for _, refusal := range []error{breaker.ErrOpen, limit.ErrRateLimited, limit.ErrAcquireTimeout} {
		t.Run(refusal.Error(), func(t *testing.T) {
			calls := 0
			base := httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					response := httpxtest.Reply(200, "cached", "Cache-Control", "max-age=0, stale-if-error=60", "ETag", `"v1"`)
					return response, nil
				}
				return nil, refusal
			})
			cache := httpxtest.Must(New(base, nil))
			defer httpxtest.Close(t, cache)
			httpxtest.Get(t, cache, httpxtest.ItemsURL)
			status, body, headers := httpxtest.Get(t, cache, httpxtest.ItemsURL)
			unexpected := status != 200 || body != "cached" || headers.Get("Cache-Status") != "httpx; hit; detail=stale-if-error"
			if unexpected {
				t.Fatalf("fallback: status=%d body=%q headers=%v", status, body, headers)
			}
		})
	}
}

// only-if-cached forbids origin I/O (RFC 9111 §5.2.1.7) whatever else the
// request carries: the cache answers from storage or with a synthetic 504.
func TestCacheOnlyIfCachedNeverForwards(t *testing.T) {
	tests := []struct {
		name        string
		method      string
		header      []string
		body        bool
		wantStored  int    // status once a fresh response is stored
		wantForward string // Cache-Status fwd reason of the 504
	}{
		{"plain", http.MethodGet, nil, false, 200, "miss"},
		{"no-store", http.MethodGet, []string{"Cache-Control", "no-store"}, false, 200, "miss"},
		{"range", http.MethodGet, []string{"Range", "bytes=0-1"}, false, 504, "bypass"},
		{"if-none-match", http.MethodGet, []string{"If-None-Match", `"v1"`}, false, 504, "bypass"},
		{"if-modified-since", http.MethodGet, []string{"If-Modified-Since", "Mon, 02 Jan 2006 15:04:05 GMT"}, false, 504, "bypass"},
		{"if-match", http.MethodGet, []string{"If-Match", `"v1"`}, false, 504, "bypass"},
		{"get with body", http.MethodGet, nil, true, 504, "bypass"},
		{"head", http.MethodHead, nil, false, 504, "method"},
		{"post", http.MethodPost, nil, true, 504, "method"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
				respond := httpxtest.Reply(200, "stored", "Cache-Control", "max-age=600", "ETag", `"v1"`)
				return respond
			}}
			ct := newCache(t, o)
			probe := func(stage string, wantStatus int) {
				t.Helper()
				var body *httpxtest.TrackedBody
				var reqBody io.Reader
				if tt.body {
					body = &httpxtest.TrackedBody{Reader: strings.NewReader("{}")}
					reqBody = body
				}
				req, _ := http.NewRequestWithContext(t.Context(), tt.method, httpxtest.ItemsURL, reqBody)
				req.Header.Set("Cache-Control", "only-if-cached")
				for i := 0; i+1 < len(tt.header); i += 2 {
					req.Header.Add(tt.header[i], tt.header[i+1])
				}
				before := o.Count()
				resp, err := ct.RoundTrip(req)
				if err != nil {
					t.Fatalf("%s: %v", stage, err)
				}
				got, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				count := o.Count()
				if count != before {
					t.Errorf("%s: only-if-cached reached the origin", stage)
				}
				if resp.StatusCode != wantStatus {
					t.Errorf("%s: status %d, want %d", stage, resp.StatusCode, wantStatus)
				}
				if wantStatus == 200 && string(got) != "stored" {
					t.Errorf("%s: body %q, want the stored response", stage, got)
				}
				want := "httpx; fwd=" + tt.wantForward + "; detail=only-if-cached"
				cs := resp.Header.Get("Cache-Status")
				if wantStatus == http.StatusGatewayTimeout && cs != want {
					t.Errorf("%s: Cache-Status %q, want %q", stage, cs, want)
				}
				if body != nil && !body.WasClosed() {
					t.Errorf("%s: request body left open", stage)
				}
			}

			probe("empty", http.StatusGatewayTimeout)
			httpxtest.Get(t, ct, httpxtest.ItemsURL)
			probe("stored", tt.wantStored)
			count := o.Count()
			if count != 1 {
				t.Errorf("origin requests = %d, want only the storing GET", o.Count())
			}
		})
	}
}

// Without only-if-cached, range and caller-conditional requests still reach
// the origin with their headers intact.
func TestCacheForwardsRangeAndConditionalsUnchanged(t *testing.T) {
	o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
		respond := httpxtest.Reply(200, "full", "Cache-Control", "max-age=600", "ETag", `"v1"`)
		return respond
	}}
	ct := newCache(t, o)
	httpxtest.Get(t, ct, httpxtest.ItemsURL)
	for _, header := range [][]string{
		{"Range", "bytes=0-1"},
		{"If-None-Match", `"v1"`},
		{"If-Modified-Since", "Mon, 02 Jan 2006 15:04:05 GMT"},
	} {
		before := o.Count()
		httpxtest.Get(t, ct, httpxtest.ItemsURL, header...)
		count := o.Count()
		if count != before+1 {
			t.Fatalf("%s request was not forwarded", header[0])
		}
		got := o.Last().Header.Get(header[0])
		if got != header[1] {
			t.Errorf("%s forwarded as %q, want %q", header[0], got, header[1])
		}
	}
}

func TestCacheFullValidationRetiresPreviousRepresentation(t *testing.T) {
	for _, policy := range []string{"no-store", "vary-star", "oversized"} {
		t.Run(policy, func(t *testing.T) {
			o := &httpxtest.Upstream{Respond: func(n int, _ *http.Request) *http.Response {
				if n == 1 {
					respond := httpxtest.Reply(200, "old", "Cache-Control", "max-age=3600", "ETag", `"v1"`)
					return respond
				}
				switch policy {
				case "no-store":
					respond := httpxtest.Reply(200, "replacement", "Cache-Control", "no-store")
					return respond
				case "vary-star":
					respond := httpxtest.Reply(200, "replacement", "Cache-Control", "max-age=60", "Vary", "*")
					return respond
				default:
					respond := httpxtest.Reply(200, "replacement", "Cache-Control", "max-age=60")
					return respond
				}
			}}
			ct := newCache(t, o, WithMaxBodyBytes(3))
			httpxtest.Get(t, ct, httpxtest.ItemsURL)
			httpxtest.Get(t, ct, httpxtest.ItemsURL, "Cache-Control", "no-cache")
			_, got, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL)
			unexpected := got != "replacement" || o.Count() != 3
			if unexpected {
				t.Fatalf("superseded representation reused: body=%q origin calls=%d", got, o.Count())
			}
		})
	}
}

func TestCacheBackgroundFullValidationRetiresPreviousRepresentation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(n int, _ *http.Request) *http.Response {
			if n == 1 {
				respond := httpxtest.Reply(200, "old", "Cache-Control", "max-age=0, stale-while-revalidate=60", "ETag", `"v1"`)
				return respond
			}
			respond := httpxtest.Reply(200, "replacement", "Cache-Control", "no-store")
			return respond
		}}
		ct := newCache(t, o)
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		synctest.Wait()
		_, got, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL)
		unexpected := got != "replacement" || o.Count() != 3
		if unexpected {
			t.Fatalf("background refresh left superseded response: body=%q origin calls=%d", got, o.Count())
		}
	})
}

// A custom store observes every publication, including a value removed
// immediately afterwards. An invalidated fetch must never reach Set.
type publicationStore struct {
	Store
	mu        sync.Mutex
	published []string
}

func (s *publicationStore) Set(ctx context.Context, key string, value *Response, ttl time.Duration) error {
	s.mu.Lock()
	s.published = append(s.published, string(value.Body))
	s.mu.Unlock()
	err := s.Store.Set(ctx, key, value, ttl)
	return err
}

func TestCacheInvalidatedFetchNeverPublishes(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	o := &httpxtest.Upstream{Respond: func(n int, r *http.Request) *http.Response {
		if r.Method == http.MethodPost {
			respond := httpxtest.Reply(204, "")
			return respond
		}
		if n == 1 {
			close(started)
			<-release
			respond := httpxtest.Reply(200, "old", "Cache-Control", "max-age=60")
			return respond
		}
		respond := httpxtest.Reply(200, "new", "Cache-Control", "max-age=60")
		return respond
	}}
	store := &publicationStore{Store: httpxtest.Must(NewMemory())}
	ct := httpxtest.Must(New(o, store))
	defer httpxtest.Close(t, ct)
	done := make(chan struct{})
	go func() { defer close(done); httpxtest.Get(t, ct, httpxtest.ItemsURL) }()
	<-started
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, httpxtest.ItemsURL, nil)
	resp, err := ct.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	close(release)
	<-done
	store.mu.Lock()
	published := append([]string(nil), store.published...)
	store.mu.Unlock()
	if len(published) != 0 {
		t.Errorf("invalidated fetch published %q before deletion", published)
	}
	_, got, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL)
	if got != "new" {
		t.Fatalf("post-invalidation body=%q", got)
	}
}

func TestCacheIdentityIncludesNonCanonicalHeaderKeys(t *testing.T) {
	for _, name := range []string{"Authorization", "Cookie", "X-Tenant-ID"} {
		t.Run(name, func(t *testing.T) {
			o := &httpxtest.Upstream{Respond: func(_ int, r *http.Request) *http.Response {
				respond := httpxtest.Reply(200, r.Header[strings.ToLower(name)][0], "Cache-Control", "max-age=60")
				return respond
			}}
			ct := newCache(t, o, WithIdentityHeaders("X-Tenant-ID"))
			for _, identity := range []string{"first", "second", "first"} {
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil)
				req.Header[strings.ToLower(name)] = []string{identity}
				resp, err := ct.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil || string(body) != identity {
					t.Fatalf("%s=%q received %q: %v", name, identity, body, err)
				}
			}
			count := o.Count()
			if count != 2 {
				t.Fatalf("origin calls=%d, want one per identity", o.Count())
			}
		})
	}
}

func TestCacheNonCanonicalRequestDirectivesAndVary(t *testing.T) {
	o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
		respond := httpxtest.Reply(200, "body", "Cache-Control", "max-age=60", "Vary", "Accept-Language")
		return respond
	}}
	ct := newCache(t, o)
	for _, headers := range []http.Header{
		{"accept-language": {"en"}},
		{"accept-language": {"fr"}},
		{"accept-language": {"fr"}, "cache-control": {"no-store"}},
	} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil)
		req.Header = headers
		resp, err := ct.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	count := o.Count()
	if count != 3 {
		t.Fatalf("non-canonical request fields bypassed policy: origin calls=%d", o.Count())
	}
}

func newCache(t *testing.T, o *httpxtest.Upstream, opts ...Option) *Transport {
	t.Helper()
	ct := httpxtest.Must(New(o, nil, opts...))
	t.Cleanup(func() { _ = ct.Close() })
	return ct
}

func TestCacheFreshHitAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(n int, r *http.Request) *http.Response {
			ifNoneMatch := r.Header.Get("If-None-Match")
			if ifNoneMatch == `"v1"` {
				respond := httpxtest.Reply(http.StatusNotModified, "", "Cache-Control", "max-age=60", "ETag", `"v1"`)
				return respond
			}
			respond := httpxtest.Reply(200, "body-v1", "Cache-Control", "max-age=60", "ETag", `"v1"`)
			return respond
		}}
		ct := newCache(t, o)

		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		time.Sleep(30 * time.Second)
		status, body, h := httpxtest.Get(t, ct, httpxtest.ItemsURL)
		count := o.Count()
		if count != 1 || status != 200 || body != "body-v1" {
			t.Fatalf("fresh hit expected, origin saw %d requests", o.Count())
		}
		unexpected := h.Get("Age") != "30" || h.Get("Cache-Status") != "httpx; hit"
		if unexpected {
			t.Errorf("Age=%q Cache-Status=%q", h.Get("Age"), h.Get("Cache-Status"))
		}

		time.Sleep(31 * time.Second) // now stale
		status, body, _ = httpxtest.Get(t, ct, httpxtest.ItemsURL)
		unexpected = o.Count() != 2 || o.Last().Header.Get("If-None-Match") != `"v1"`
		if unexpected {
			t.Fatalf("stale entry should be revalidated with its validator")
		}
		if status != 200 || body != "body-v1" {
			t.Fatalf("304 should serve the stored response, got %d %q", status, body)
		}
	})
}

func TestCacheValidatorOnlyResponsesRevalidateEveryTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(_ int, r *http.Request) *http.Response {
			ifNoneMatch := r.Header.Get("If-None-Match")
			if ifNoneMatch == `"e"` {
				respond := httpxtest.Reply(http.StatusNotModified, "", "ETag", `"e"`)
				return respond
			}
			respond := httpxtest.Reply(200, "payload", "ETag", `"e"`)
			return respond
		}}
		ct := newCache(t, o)
		for range 3 {
			_, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL)
			if body != "payload" {
				t.Fatalf("body = %q", body)
			}
		}
		count := o.Count()
		if count != 3 {
			t.Fatalf("each use must revalidate, origin saw %d", o.Count())
		}
	})
}

func TestCacheNotModifiedMergesHeaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(n int, r *http.Request) *http.Response {
			ifNoneMatch := r.Header.Get("If-None-Match")
			if ifNoneMatch == `"e"` {
				respond := httpxtest.Reply(http.StatusNotModified, "", "Cache-Control", "max-age=100", "ETag", `"e"`,
					"X-Version", "2", "Content-Length", "0")
				return respond
			}
			respond := httpxtest.Reply(200, "payload", "Cache-Control", "max-age=10", "ETag", `"e"`,
				"X-Version", "1", "Content-Length", "7")
			return respond
		}}
		ct := newCache(t, o)

		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		time.Sleep(11 * time.Second)
		_, body, h := httpxtest.Get(t, ct, httpxtest.ItemsURL)
		count := o.Count()
		if count != 2 || body != "payload" {
			t.Fatalf("stale entry should revalidate and keep its body, origin saw %d, body %q", o.Count(), body)
		}
		unexpected := h.Get("X-Version") != "2" || h.Get("Content-Length") != "7"
		if unexpected {
			t.Errorf("304 fields must replace stored ones except framing: X-Version=%q Content-Length=%q",
				h.Get("X-Version"), h.Get("Content-Length"))
		}
		cacheStatus := h.Get("Cache-Status")
		if cacheStatus != "httpx; fwd=stale; fwd-status=304" {
			t.Errorf("Cache-Status = %q", h.Get("Cache-Status"))
		}

		time.Sleep(50 * time.Second) // fresh again under the 304's max-age=100
		_, _, h = httpxtest.Get(t, ct, httpxtest.ItemsURL)
		unexpected = o.Count() != 2 || h.Get("Cache-Status") != "httpx; hit"
		if unexpected {
			t.Fatalf("the 304's freshness should apply, origin saw %d, Cache-Status %q", o.Count(), h.Get("Cache-Status"))
		}
	})
}

func TestCacheResponseDirectives(t *testing.T) {
	tests := []struct {
		name      string
		headers   []string
		wantCalls int // origin requests for two GETs
	}{
		{"no-store is not stored", []string{"Cache-Control", "no-store, max-age=60"}, 2},
		{"no-cache is revalidated", []string{"Cache-Control", "no-cache, max-age=60", "ETag", `"x"`}, 2},
		{"Vary star is not stored", []string{"Cache-Control", "max-age=60", "Vary", "*"}, 2},
		{"no freshness and no validator is not stored", nil, 2},
		{"Expires gives freshness", []string{"Expires", "FUTURE"}, 1},
		{"s-maxage is ignored by a private cache", []string{"Cache-Control", "s-maxage=60"}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
					kv := append([]string(nil), tt.headers...)
					for i := range kv {
						if kv[i] == "FUTURE" {
							kv[i] = time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
						}
					}
					respond := httpxtest.Reply(200, "b", kv...)
					return respond
				}}
				ct := newCache(t, o)
				httpxtest.Get(t, ct, httpxtest.ItemsURL)
				httpxtest.Get(t, ct, httpxtest.ItemsURL)
				count := o.Count()
				if count != tt.wantCalls {
					t.Fatalf("origin requests = %d, want %d", o.Count(), tt.wantCalls)
				}
			})
		})
	}
}

func TestCacheRequestDirectives(t *testing.T) {
	tests := []struct {
		name      string
		after     time.Duration // between the storing GET and the probe
		probe     []string
		wantCalls int
	}{
		{"no-cache forces validation", 0, []string{"Cache-Control", "no-cache"}, 2},
		{"max-age=0 rejects any aged response", time.Second, []string{"Cache-Control", "max-age=0"}, 2},
		{"max-age above the age is a hit", 10 * time.Second, []string{"Cache-Control", "max-age=30"}, 1},
		{"min-fresh beyond the remaining lifetime validates", 50 * time.Second, []string{"Cache-Control", "min-fresh=30"}, 2},
		{"max-stale accepts a stale response", 70 * time.Second, []string{"Cache-Control", "max-stale=30"}, 1},
		{"max-stale too small validates", 100 * time.Second, []string{"Cache-Control", "max-stale=30"}, 2},
		{"no-store bypasses the cache", 0, []string{"Cache-Control", "no-store"}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
					respond := httpxtest.Reply(200, "b", "Cache-Control", "max-age=60", "ETag", `"v"`)
					return respond
				}}
				ct := newCache(t, o)
				httpxtest.Get(t, ct, httpxtest.ItemsURL)
				time.Sleep(tt.after)
				httpxtest.Get(t, ct, httpxtest.ItemsURL, tt.probe...)
				count := o.Count()
				if count != tt.wantCalls {
					t.Fatalf("origin requests = %d, want %d", o.Count(), tt.wantCalls)
				}
			})
		})
	}
}

func TestCacheMustRevalidateForbidsStale(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
			respond := httpxtest.Reply(200, "b", "Cache-Control", "max-age=10, must-revalidate", "ETag", `"v"`)
			return respond
		}}
		ct := newCache(t, o)
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		time.Sleep(20 * time.Second)
		httpxtest.Get(t, ct, httpxtest.ItemsURL, "Cache-Control", "max-stale=3600")
		count := o.Count()
		if count != 2 {
			t.Fatal("must-revalidate must win over max-stale")
		}
	})
}

func TestCacheOnlyIfCached(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
			respond := httpxtest.Reply(200, "b", "Cache-Control", "max-age=60")
			return respond
		}}
		ct := newCache(t, o)
		n, _, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL, "Cache-Control", "only-if-cached")
		if n != http.StatusGatewayTimeout {
			t.Fatalf("empty cache: status %d, want 504", n)
		}
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		count, _, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL, "Cache-Control", "only-if-cached")
		if count != 200 {
			t.Fatalf("stored: status %d, want 200", count)
		}
		oCount := o.Count()
		if oCount != 1 {
			t.Fatalf("only-if-cached must never reach the origin, saw %d", o.Count())
		}
	})
}

func TestCacheAgeHeaderShortensFreshness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
			respond := httpxtest.Reply(200, "b", "Cache-Control", "max-age=60", "Age", "60")
			return respond
		}}
		ct := newCache(t, o)
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		count := o.Count()
		if count != 2 {
			t.Fatal("a response already 60s old with max-age=60 is stale on arrival")
		}
	})
}

func TestCacheBypassesRangeHeadAndConditionalRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(_ int, r *http.Request) *http.Response {
			header := r.Header.Get("Range")
			if header != "" {
				respond := httpxtest.Reply(http.StatusPartialContent, "par", "Cache-Control", "max-age=60", "Content-Range", "bytes 0-2/9")
				return respond
			}
			respond := httpxtest.Reply(200, "full-body", "Cache-Control", "max-age=60", "ETag", `"full"`)
			return respond
		}}
		ct := newCache(t, o)

		n, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL, "Range", "bytes=0-2")
		if n != 206 || body != "par" {
			t.Fatalf("range request: %d %q", n, body)
		}
		count, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL)
		if count != 200 || body != "full-body" {
			t.Fatalf("a full request after a range must not see the partial body: %d %q", count, body)
		}
		status, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL, "Range", "bytes=0-2")
		if status != 206 || body != "par" {
			t.Fatalf("a range request must not be answered with the stored full body: %d %q", status, body)
		}
		httpxtest.Get(t, ct, httpxtest.ItemsURL, "If-None-Match", `"caller"`)
		got := o.Last().Header.Get("If-None-Match")
		if got != `"caller"` {
			t.Fatalf("caller precondition replaced: %q", got)
		}
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodHead, httpxtest.ItemsURL, nil)
		resp, err := ct.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		oCount := o.Count()
		if oCount != 5 {
			t.Fatalf("range, conditional and HEAD requests all go to the origin; saw %d", o.Count())
		}
	})
}

func TestCacheVary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(_ int, r *http.Request) *http.Response {
			respond := httpxtest.Reply(200, "lang="+r.Header.Get("Accept-Language"), "Cache-Control", "max-age=60", "Vary", "Accept-Language")
			return respond
		}}
		ct := newCache(t, o)
		httpxtest.Get(t, ct, httpxtest.ItemsURL, "Accept-Language", "en")
		_, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL, "Accept-Language", "fr")
		if body != "lang=fr" {
			t.Fatalf("a French request received %q", body)
		}
		_, body, _ = httpxtest.Get(t, ct, httpxtest.ItemsURL, "Accept-Language", "fr")
		unexpected := body != "lang=fr" || o.Count() != 2
		if unexpected {
			t.Fatalf("the French variant should now be stored: %q after %d requests", body, o.Count())
		}
	})
}

// A header reaches the origin however the caller spells its key.
func TestCacheBypassesAConditionalHeaderInAnySpelling(t *testing.T) {
	tests := []struct {
		name   string
		header http.Header
		want   string
	}{
		{"none", http.Header{"Accept": {"text/html"}}, ""},
		{"canonical", http.Header{"If-None-Match": {`"a"`}}, "bypass"},
		{"lower case", http.Header{"accept": {"text/html"}, "if-range": {`"a"`}}, "bypass"},
		{"upper case", http.Header{"RANGE": {"bytes=0-2"}}, "bypass"},
		{"a key without a value", http.Header{"Range": nil, "If-Match": {}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httpxtest.NewGet(t, httpxtest.ItemsURL)
			req.Header = tt.header
			got := storageBypass(req)
			if got != tt.want {
				t.Fatalf("storageBypass = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCachePartitionsByIdentity(t *testing.T) {
	tests := []struct {
		name   string
		header string
		opts   []Option
	}{
		{"authorization", "Authorization", nil},
		{"cookie", "Cookie", nil},
		{"configured identity header", "X-Tenant-Id", []Option{WithIdentityHeaders("x-tenant-id")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := &httpxtest.Upstream{Respond: func(_ int, r *http.Request) *http.Response {
					respond := httpxtest.Reply(200, "for "+r.Header.Get(tt.header), "Cache-Control", "private, max-age=60")
					return respond
				}}
				ct := newCache(t, o, tt.opts...)
				httpxtest.Get(t, ct, httpxtest.ItemsURL, tt.header, "alice")
				_, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL, tt.header, "bob")
				if body != "for bob" {
					t.Fatalf("bob received %q", body)
				}
				_, body, _ = httpxtest.Get(t, ct, httpxtest.ItemsURL, tt.header, "alice")
				unexpected := body != "for alice" || o.Count() != 2
				if unexpected {
					t.Fatalf("alice's stored response: %q after %d requests", body, o.Count())
				}
			})
		})
	}
}

func TestCachePreservesStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
			respond := httpxtest.Reply(http.StatusNotFound, "missing", "Cache-Control", "max-age=60")
			return respond
		}}
		ct := newCache(t, o)
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil)
		resp, err := ct.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		unexpected := resp.StatusCode != 404 || resp.Status != "404 Not Found" || o.Count() != 1
		if unexpected {
			t.Fatalf("stored 404 served as %d %q", resp.StatusCode, resp.Status)
		}
	})
}

// failingBody yields some bytes and then an error.
type failingBody struct{ r io.Reader }

func (b *failingBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == io.EOF {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func (b *failingBody) Close() error { return nil }

func TestCacheSurfacesBodyReadErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
			r := httpxtest.Reply(200, "", "Cache-Control", "max-age=60")
			r.Body = &failingBody{r: strings.NewReader("abc")}
			return r
		}}
		ct := newCache(t, o)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil)
		resp, err := ct.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(b) != "abc" || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("truncated body must surface its error: %q, %v", b, err)
		}
		again, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil)
		resp, err = ct.RoundTrip(again)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		count := o.Count()
		if count != 2 {
			t.Fatal("a truncated response must not be stored")
		}
	})
}

func TestCacheOversizedBodyPassesThrough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
			respond := httpxtest.Reply(200, "0123456789", "Cache-Control", "max-age=60")
			return respond
		}}
		ct := newCache(t, o, WithMaxBodyBytes(4))
		_, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL)
		if body != "0123456789" {
			t.Fatalf("oversized body altered: %q", body)
		}
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		count := o.Count()
		if count != 2 {
			t.Fatal("a body over the limit must not be stored")
		}
	})
}

func TestCacheUnsafeMethodsInvalidate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(_ int, r *http.Request) *http.Response {
			if r.Method == http.MethodPost {
				respond := httpxtest.Reply(http.StatusCreated, "", "Location", "/items/7")
				return respond
			}
			respond := httpxtest.Reply(200, "b", "Cache-Control", "max-age=60")
			return respond
		}}
		ct := newCache(t, o)
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		httpxtest.Get(t, ct, httpxtest.ItemsURL+"/7")

		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, httpxtest.ItemsURL, strings.NewReader("{}"))
		resp, err := ct.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()

		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		httpxtest.Get(t, ct, httpxtest.ItemsURL+"/7")
		count := o.Count()
		if count != 5 {
			t.Fatalf("POST must invalidate the target and its Location; origin saw %d", o.Count())
		}
	})
}

func TestCacheStaleIfError(t *testing.T) {
	tests := []struct {
		name      string
		cc        string
		opts      []Option
		wantStale bool
	}{
		{"client permission", "max-age=10", []Option{WithStaleIfError(time.Minute)}, true},
		{"origin permission", "max-age=10, stale-if-error=60", nil, true},
		{"must-revalidate forbids it", "max-age=10, must-revalidate", []Option{WithStaleIfError(time.Minute)}, false},
		{"outside the window", "max-age=10", []Option{WithStaleIfError(time.Second)}, false},
		{"entry without a validator", "max-age=10", []Option{WithStaleIfError(time.Minute)}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := &httpxtest.Upstream{Respond: func(n int, _ *http.Request) *http.Response {
					if n == 1 {
						if tt.name == "entry without a validator" {
							respond := httpxtest.Reply(200, "good", "Cache-Control", tt.cc)
							return respond
						}
						respond := httpxtest.Reply(200, "good", "Cache-Control", tt.cc, "ETag", `"g"`)
						return respond
					}
					respond := httpxtest.Reply(http.StatusServiceUnavailable, "down")
					return respond
				}}
				ct := newCache(t, o, tt.opts...)
				httpxtest.Get(t, ct, httpxtest.ItemsURL)
				time.Sleep(20 * time.Second)
				status, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL)
				if tt.wantStale != (status == 200 && body == "good") {
					t.Fatalf("got %d %q, want stale=%v", status, body, tt.wantStale)
				}
			})
		})
	}
}

func TestCacheStaleWhileRevalidateCoalesces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		o := &httpxtest.Upstream{Respond: func(n int, _ *http.Request) *http.Response {
			if n == 1 {
				respond := httpxtest.Reply(200, "v1", "Cache-Control", "max-age=10, stale-while-revalidate=60", "ETag", `"1"`)
				return respond
			}
			<-release // background revalidations stay in flight
			respond := httpxtest.Reply(200, "v2", "Cache-Control", "max-age=10, stale-while-revalidate=60", "ETag", `"2"`)
			return respond
		}}
		ct := newCache(t, o)
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		time.Sleep(20 * time.Second)

		for range 5 {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil)
			resp, err := ct.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if string(b) != "v1" {
				t.Fatalf("stale body expected while revalidating, got %q", b)
			}
			req.Header.Set("X-Reused", "yes") // callers may reuse a request once it returns
		}
		synctest.Wait()
		count := o.Count()
		if count != 2 {
			t.Fatalf("5 stale hits must share one revalidation; origin saw %d", o.Count())
		}
		close(release)
		synctest.Wait()
		_, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL)
		if body != "v2" {
			t.Fatalf("revalidated response not stored: %q", body)
		}
	})
}

func TestCacheCloseStopsRevalidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(n int, r *http.Request) *http.Response {
			if n == 1 {
				respond := httpxtest.Reply(200, "v1", "Cache-Control", "max-age=1, stale-while-revalidate=60", "ETag", `"1"`)
				return respond
			}
			<-r.Context().Done()
			respond := httpxtest.Reply(http.StatusServiceUnavailable, "")
			return respond
		}}
		ct := httpxtest.Must(New(o, nil))
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		time.Sleep(5 * time.Second)
		httpxtest.Get(t, ct, httpxtest.ItemsURL) // starts a revalidation that blocks until cancelled
		err := ct.Close()
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestCacheStaleWhileRevalidateWithoutValidator(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(n int, _ *http.Request) *http.Response {
			respond := httpxtest.Reply(200, fmt.Sprintf("v%d", n), "Cache-Control", "max-age=10, stale-while-revalidate=60")
			return respond
		}}
		ct := newCache(t, o)
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		time.Sleep(20 * time.Second)
		_, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL)
		if body != "v1" {
			t.Fatalf("stale body expected, got %q", body)
		}
		synctest.Wait()
		_, body, _ = httpxtest.Get(t, ct, httpxtest.ItemsURL)
		unexpected := body != "v2" || o.Count() != 2
		if unexpected {
			t.Fatalf("background refresh should store v2: %q after %d requests", body, o.Count())
		}
	})
}

// A 304 whose header fields now forbid storing (no-store, Vary: *) answers
// the request but leaves nothing reusable.
func TestCacheRevalidationReappliesStoragePolicy(t *testing.T) {
	for _, policy := range []string{"no-store", "vary-star"} {
		t.Run(policy, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := &httpxtest.Upstream{Respond: func(n int, _ *http.Request) *http.Response {
					if n != 2 {
						respond := httpxtest.Reply(200, "old", "Cache-Control", "max-age=0", "ETag", `"v1"`)
						return respond
					}
					if policy == "no-store" {
						respond := httpxtest.Reply(304, "", "Cache-Control", "no-store, max-age=60", "ETag", `"v1"`)
						return respond
					}
					respond := httpxtest.Reply(304, "", "Cache-Control", "max-age=60", "Vary", "*", "ETag", `"v1"`)
					return respond
				}}
				ct := newCache(t, o)
				for range 3 {
					httpxtest.Get(t, ct, httpxtest.ItemsURL)
				}
				count := o.Count()
				if count != 3 {
					t.Errorf("a response the 304 made unstorable was reused: %d origin calls, want 3", o.Count())
				}
			})
		})
	}
}

// A * anywhere in a Vary list makes the response unstorable.
func TestCacheVaryListWithWildcardIsNotStored(t *testing.T) {
	o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
		respond := httpxtest.Reply(200, "one", "Cache-Control", "max-age=60", "Vary", "Accept, *")
		return respond
	}}
	ct := newCache(t, o)
	httpxtest.Get(t, ct, httpxtest.ItemsURL)
	httpxtest.Get(t, ct, httpxtest.ItemsURL)
	count := o.Count()
	if count != 2 {
		t.Errorf("Vary: Accept, * was reused: %d origin calls, want 2", o.Count())
	}
}

// A revalidation in flight when an unsafe request invalidates the URI does
// not restore what it read.
func TestCacheRefreshDoesNotOutliveAnInvalidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		o := &httpxtest.Upstream{Respond: func(n int, r *http.Request) *http.Response {
			if r.Method == http.MethodPost {
				respond := httpxtest.Reply(204, "")
				return respond
			}
			if n == 2 {
				close(started)
				<-release
				respond := httpxtest.Reply(304, "", "Cache-Control", "max-age=60", "ETag", `"v1"`)
				return respond
			}
			body := "old"
			if n > 2 {
				body = "new"
			}
			respond := httpxtest.Reply(200, body, "Cache-Control", "max-age=1, stale-while-revalidate=60", "ETag", `"v1"`)
			return respond
		}}
		ct := newCache(t, o)
		httpxtest.Get(t, ct, httpxtest.ItemsURL)
		time.Sleep(2 * time.Second)
		httpxtest.Get(t, ct, httpxtest.ItemsURL) // serves stale, revalidates in the background
		<-started
		post, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, httpxtest.ItemsURL, nil)
		resp, err := ct.RoundTrip(post)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		close(release)
		synctest.Wait()
		_, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL)
		if body != "new" {
			t.Errorf("the revalidation restored %q after the POST invalidated it", body)
		}
	})
}

// The request's Host is its authority: virtual hosts behind one URL never
// share a response.
func TestCacheKeysOnTheEffectiveAuthority(t *testing.T) {
	o := &httpxtest.Upstream{Respond: func(_ int, r *http.Request) *http.Response {
		respond := httpxtest.Reply(200, r.Host, "Cache-Control", "max-age=60", "Vary", "Host")
		return respond
	}}
	ct := newCache(t, o)
	for _, host := range []string{"tenant-a.example", "tenant-b.example", "tenant-a.example"} {
		r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil)
		r.Host = host
		resp, err := ct.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(body) != host {
			t.Errorf("Host %q received %q", host, body)
		}
	}
	count := o.Count()
	if count != 2 {
		t.Errorf("%d origin calls, want one per host", o.Count())
	}
}

// A GET with a body goes to the origin with its body; the cache neither
// answers it nor stores the answer.
func TestCacheBypassesBodyBearingGets(t *testing.T) {
	o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
		respond := httpxtest.Reply(200, "cached", "Cache-Control", "max-age=60")
		return respond
	}}
	ct := newCache(t, o)
	httpxtest.Get(t, ct, httpxtest.ItemsURL)
	r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, strings.NewReader("query"))
	resp, err := ct.RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	count := o.Count()
	if count != 2 {
		t.Fatalf("a body-bearing GET was answered from the cache (%d origin calls)", o.Count())
	}
}

// Byte limits and ages are compared without arithmetic that can wrap.
func TestCacheArithmeticSaturates(t *testing.T) {
	t.Run("largest body limit", func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
			respond := httpxtest.Reply(200, "payload", "Cache-Control", "max-age=60")
			return respond
		}}
		ct := newCache(t, o, WithMaxBodyBytes(math.MaxInt64))
		_, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL)
		if body != "payload" {
			t.Errorf("body = %q", body)
		}
		_, body, _ = httpxtest.Get(t, ct, httpxtest.ItemsURL)
		unexpected := body != "payload" || o.Count() != 1
		if unexpected {
			t.Errorf("stored body = %q after %d origin calls", body, o.Count())
		}
	})
	t.Run("ancient age", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
				time.Sleep(time.Nanosecond)
				respond := httpxtest.Reply(200, "ancient", "Cache-Control", "max-age=60", "Age", "9223372037")
				return respond
			}}
			ct := newCache(t, o)
			httpxtest.Get(t, ct, httpxtest.ItemsURL)
			httpxtest.Get(t, ct, httpxtest.ItemsURL)
			count := o.Count()
			if count != 2 {
				t.Errorf("a saturated Age read as fresh: %d origin calls, want 2", o.Count())
			}
		})
	})
}

// cacheEvents counts what a Transport reports.
type cacheEvents struct {
	CacheHits   atomic.Int64
	CacheMisses atomic.Int64
}

func (e *cacheEvents) OnCacheHit(*http.Request, bool) { e.CacheHits.Add(1) }

func (e *cacheEvents) OnCacheMiss(*http.Request) { e.CacheMisses.Add(1) }
