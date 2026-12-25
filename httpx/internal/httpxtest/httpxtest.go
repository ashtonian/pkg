// Package httpxtest holds the fixtures the httpx packages' tests share.
package httpxtest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Reply builds a response dated now with the given status, headers and body.
func Reply(status int, body string, kv ...string) *http.Response {
	h := http.Header{"Date": {time.Now().UTC().Format(http.TimeFormat)}}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Add(kv[i], kv[i+1])
	}
	response := &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
	return response
}

// Get performs a GET through rt and returns status, body and response
// headers.
func Get(t *testing.T, rt http.RoundTripper, target string, kv ...string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	for i := 0; i+1 < len(kv); i += 2 {
		req.Header.Add(kv[i], kv[i+1])
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	return resp.StatusCode, s, resp.Header
}

const ItemsURL = "https://api.example.com/items"

const (
	OriginA = "https://a.example.com"
	OriginB = "https://b.example.com"
	OriginC = "https://c.example.com"
)

// Send performs a GET of target through rt and returns its error.
func Send(t *testing.T, rt http.RoundTripper, target string) error {
	t.Helper()
	err := SendRequest(rt, NewGet(t, target))
	return err
}

// SendAsync performs a GET of target through rt on its own goroutine and
// delivers its error.
func SendAsync(ctx context.Context, rt http.RoundTripper, target string) <-chan error {
	out := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			out <- err
			return
		}
		out <- SendRequest(rt, req)
	}()
	return out
}

// SendRequest sends req through rt, closes the body of a response that
// arrives and returns the round trip's error.
func SendRequest(rt http.RoundTripper, req *http.Request) error {
	resp, err := rt.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	return err
}

// NewGet returns a GET of url that carries the test's context.
func NewGet(t testing.TB, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("building the request for %s: %v", url, err)
	}
	return req
}

// Close closes c and fails the test when that returns an error.
func Close(t testing.TB, c io.Closer) {
	t.Helper()
	err := c.Close()
	if err != nil {
		t.Errorf("closing %T: %v", c, err)
	}
}

// Must unwraps a constructor result in tests where the configuration is
// known to be valid.
func Must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type RoundTripFunc func(*http.Request) (*http.Response, error)

func (f RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	roundTrip, err := f(r)
	return roundTrip, err
}

const ExampleURL = "http://api.example.com/x"

// GetBody returns the status and body of a GET of url through c with ctx, or
// its error.
func GetBody(ctx context.Context, c *http.Client, url string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	body, readErr := io.ReadAll(resp.Body)
	err = errors.Join(readErr, resp.Body.Close())
	text := string(body)
	return resp.StatusCode, text, err
}
