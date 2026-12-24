//go:build unit

package httpx

import (
	"io"
	"maps"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

// sendItems sends a request without a body through rt, closes the response and
// returns its headers.
func sendItems(t *testing.T, rt http.RoundTripper, method string, header http.Header) http.Header {
	t.Helper()
	req := must(http.NewRequestWithContext(t.Context(), method, itemsURL, nil))
	maps.Copy(req.Header, header)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, resp)
	return resp.Header
}

// A write invalidates what its caller read, although it carries credentials
// the read did not, and leaves another caller's entry alone.
func TestCacheInvalidationReachesTheCallersReads(t *testing.T) {
	tests := []struct {
		name  string
		read  http.Header
		write http.Header
		other http.Header
	}{
		{
			name:  "api key on both",
			read:  http.Header{"X-Api-Key": {"one"}},
			write: http.Header{"X-Api-Key": {"one"}},
			other: http.Header{"X-Api-Key": {"two"}},
		},
		{
			name:  "csrf token on the write, session in the cookie",
			read:  http.Header{"Cookie": {"sid=one"}},
			write: http.Header{"Cookie": {"sid=one"}, "X-Csrf-Token": {"t"}},
			other: http.Header{"Cookie": {"sid=two"}},
		},
		{
			name:  "csrf token on the write, session in a header",
			read:  http.Header{"X-Session-Id": {"one"}},
			write: http.Header{"X-Session-Id": {"one"}, "X-Csrf-Token": {"t"}},
			other: http.Header{"X-Session-Id": {"two"}},
		},
		{
			name:  "public read, signed write",
			read:  http.Header{},
			write: http.Header{"X-Api-Key": {"one"}, "X-Signature": {"s"}},
			other: http.Header{"X-Api-Key": {"two"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := &origin{respond: func(_ int, _ *http.Request) *http.Response {
				response := reply(http.StatusOK, "b", "Cache-Control", "max-age=60")
				return response
			}}
			ct := newCache(t, o)
			sendItems(t, ct, http.MethodGet, tt.read)
			sendItems(t, ct, http.MethodGet, tt.other)

			sendItems(t, ct, http.MethodPost, tt.write)

			got := sendItems(t, ct, http.MethodGet, tt.read).Get("Cache-Status")
			if got != "httpx; fwd=miss; stored" {
				t.Errorf("the caller's read after its write: Cache-Status = %q, want a miss", got)
			}
			got = sendItems(t, ct, http.MethodGet, tt.other).Get("Cache-Status")
			if got != "httpx; hit" {
				t.Errorf("another caller's read: Cache-Status = %q, want a hit", got)
			}
		})
	}
}

// Each caller whose request reaches the origin receives the cookie it sets,
// and nobody else does.
func TestCacheSetCookieFollowsTheOriginRequest(t *testing.T) {
	respond := func(_ int, r *http.Request) *http.Response {
		validator := r.Header.Get("If-None-Match")
		if validator == "" {
			response := reply(http.StatusOK, "b", "Cache-Control", "max-age=10", "ETag", `"e"`, "Set-Cookie", "sid=first")
			return response
		}
		response := reply(http.StatusNotModified, "", "Cache-Control", "max-age=10", "ETag", `"e"`, "Set-Cookie", "sid=second")
		return response
	}
	type step struct {
		name string
		wait time.Duration
		want string
	}
	tests := []struct {
		name  string
		opts  []CacheOption
		steps []step
	}{
		{"by default", nil, []step{
			{"miss", 0, "sid=first"},
			{"hit", 0, ""},
			{"validated", 11 * time.Second, "sid=second"},
			{"hit after the 304", 0, ""},
		}},
		{"with replay", []CacheOption{WithSetCookieReplay()}, []step{
			{"miss", 0, "sid=first"},
			{"hit", 0, "sid=first"},
			{"validated", 11 * time.Second, "sid=second"},
			{"hit after the 304", 0, "sid=second"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ct := newCache(t, &origin{respond: respond}, tt.opts...)
				for _, s := range tt.steps {
					time.Sleep(s.wait)
					got := sendItems(t, ct, http.MethodGet, nil).Get("Set-Cookie")
					if got != s.want {
						t.Errorf("%s: Set-Cookie = %q, want %q", s.name, got, s.want)
					}
				}
			})
		})
	}
}

// Transports that share a store: neither storing nor serving lets a cookie
// through unless both replay cookies.
func TestCacheSetCookieInASharedStore(t *testing.T) {
	replay := []CacheOption{WithSetCookieReplay()}
	tests := []struct {
		name    string
		storing []CacheOption
		serving []CacheOption
		want    string
	}{
		{"stored without the cookie", nil, replay, ""},
		{"stored cookie not served", replay, nil, ""},
		{"both replay", replay, replay, "sid=first"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := must(NewMemoryCache())
			o := &origin{respond: func(_ int, _ *http.Request) *http.Response {
				response := reply(http.StatusOK, "b", "Cache-Control", "max-age=60", "Set-Cookie", "sid=first")
				return response
			}}
			storing := must(NewCacheTransport(o, store, tt.storing...))
			t.Cleanup(func() { _ = storing.Close() })
			serving := must(NewCacheTransport(o, store, tt.serving...))
			t.Cleanup(func() { _ = serving.Close() })
			sendItems(t, storing, http.MethodGet, nil)

			h := sendItems(t, serving, http.MethodGet, nil)

			status, cookie := h.Get("Cache-Status"), h.Get("Set-Cookie")
			if status != "httpx; hit" || cookie != tt.want {
				t.Errorf("Cache-Status = %q, Set-Cookie = %q, want a hit with cookie %q", status, cookie, tt.want)
			}
		})
	}
}
