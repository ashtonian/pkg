//go:build unit

package httpx

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/retry"
)

// recordingLayer notes in seen each request that passes it, and whether the
// request had credentials by then.
type recordingLayer struct {
	name string
	next http.RoundTripper
	seen *[]string
}

func (l *recordingLayer) RoundTrip(req *http.Request) (*http.Response, error) {
	note := l.name
	credential := req.Header.Get("Authorization")
	if credential != "" {
		note += "+auth"
	}
	*l.seen = append(*l.seen, note)
	resp, err := l.next.RoundTrip(req)
	return resp, err
}

func (l *recordingLayer) Unwrap() http.RoundTripper { return l.next }

func recordAt(position Position, name string, seen *[]string) Option {
	option := WithLayer(position, func(next http.RoundTripper) (http.RoundTripper, error) {
		layer := &recordingLayer{name: name, next: next, seen: seen}
		return layer, nil
	})
	return option
}

// Each position sees the requests that reach it: all of them outside the cache,
// one for each miss inside it, one for each attempt inside the retry.
func TestWithLayerPositions(t *testing.T) {
	var seen []string
	upstream := &httpxtest.Upstream{Respond: func(n int, _ *http.Request) *http.Response {
		if n == 1 {
			failed := httpxtest.Reply(http.StatusServiceUnavailable, "")
			return failed
		}
		fresh := httpxtest.Reply(http.StatusOK, "ok", "Cache-Control", "max-age=60")
		return fresh
	}}
	lifecycle := &Lifecycle{}
	defer func() { _ = lifecycle.Close() }()
	// Given out of order: the position decides, not the order of the options.
	client := httpxtest.Must(NewClient(
		recordAt(Outermost, "outermost", &seen),
		recordAt(InsideCompression, "compression", &seen),
		recordAt(InsideRetry, "retry 1", &seen),
		recordAt(InsideRetry, "retry 2", &seen),
		recordAt(InsideMetrics, "metrics", &seen),
		recordAt(InsideAuth, "auth", &seen),
		recordAt(InsideCache, "cache", &seen),
		recordAt(InsideBreaker, "breaker", &seen),
		WithTransport(upstream),
		WithLifecycle(lifecycle),
		WithRetry(retry.WithBackoff(time.Nanosecond, time.Nanosecond, 1)),
		WithCache(nil),
		WithCompression(),
		WithCircuitBreaker(),
		WithMetrics(&metrics.CountingHook{}),
		WithAuth(httpxtest.ItemsURL, auth.NewBearer("token")),
	))

	httpxtest.Get(t, client.Transport, httpxtest.ItemsURL)
	attempt := []string{"retry 2+auth", "retry 1+auth", "breaker+auth", "compression+auth"}
	call := []string{"outermost", "metrics", "auth+auth"}
	want := slices.Concat(call, []string{"cache+auth"}, attempt, attempt)
	if !slices.Equal(seen, want) {
		t.Errorf("a miss retried once passed %q, want %q", seen, want)
	}

	seen = nil
	httpxtest.Get(t, client.Transport, httpxtest.ItemsURL)
	if !slices.Equal(seen, call) {
		t.Errorf("a hit passed %q, want %q", seen, call)
	}
}

// A position is there for a client that enables no layer around it, and a
// Lifecycle still releases the base beneath the caller's layer.
func TestWithLayerOwnsNothing(t *testing.T) {
	var seen []string
	lifecycle := &Lifecycle{}
	client := httpxtest.Must(NewClient(recordAt(InsideCache, "layer", &seen), WithLifecycle(lifecycle)))
	stack := TransportStack(client)
	if len(stack) != 2 {
		t.Fatalf("stack = %d transports, want the layer and the base", len(stack))
	}
	base := lifecycle.builds[0].base
	if base != stack[1].(*http.Transport) {
		t.Errorf("the lifecycle owns %T, want the base transport", base)
	}
	err := lifecycle.Close()
	if err != nil {
		t.Error(err)
	}
}

func TestWithLayerRefusals(t *testing.T) {
	refused := errors.New("refused")
	forward := func(rt http.RoundTripper) (http.RoundTripper, error) { return rt, nil }
	tests := []struct {
		name    string
		option  Option
		want    string
		invalid bool
	}{
		{"no such position", WithLayer(0, forward), "WithLayer: Position(0) is not a position", true},
		{"past the last position", WithLayer(Outermost+1, forward), "WithLayer: Position(8) is not a position", true},
		{"nil constructor", WithLayer(InsideRetry, nil), "the constructor at InsideRetry is nil", true},
		{"nil transport", WithLayer(InsideCache, func(http.RoundTripper) (http.RoundTripper, error) {
			var layer *recordingLayer
			return layer, nil
		}), "layer at InsideCache: ", true},
		{"failed constructor", WithLayer(Outermost, func(http.RoundTripper) (http.RoundTripper, error) {
			return nil, refused
		}), "httpx: layer at Outermost: refused", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewClient(tt.option)
			if client != nil || err == nil {
				t.Fatalf("NewClient = %v, %v; want an error", client, err)
			}
			text := err.Error()
			if !strings.Contains(text, tt.want) {
				t.Fatalf("NewClient = %v, %v; want an error holding %q", client, err, tt.want)
			}
			invalid := errors.Is(err, ErrInvalidConfig)
			own := errors.Is(err, refused)
			if invalid != tt.invalid || own == tt.invalid {
				t.Errorf("error %v: wraps ErrInvalidConfig = %v and the constructor's error = %v, want %v and %v", err, invalid, own, tt.invalid, !tt.invalid)
			}
		})
	}
}
