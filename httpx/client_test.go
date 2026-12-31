//go:build unit

package httpx

import (
	"context"
	"errors"
	"math"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/compress"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/limit"
	"github.com/ashtonian/pkg/httpx/logging"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
)

func TestClientBudgetNeedsRetryOrHedging(t *testing.T) {
	budget := httpxtest.Must(retry.NewBudget(0.2, 10))
	client, err := NewClient(WithBudget(budget))
	if !errors.Is(err, ErrInvalidConfig) || client != nil {
		t.Fatalf("got %v, %v, want ErrInvalidConfig", client, err)
	}
}

func TestConstructorsRejectInvalidConfig(t *testing.T) {
	base := http.DefaultTransport
	tests := []struct {
		name  string
		build func() error
	}{
		{"client negative timeout", func() error { _, err := NewClient(WithTimeout(-time.Second)); return err }},
		{"client nil transport", func() error { _, err := NewClient(WithTransport(nil)); return err }},
		{"standard invalid override", func() error { _, err := NewStandard(WithRetry(retry.WithMaxAttempts(0))); return err }},

		{"base nil dialer", func() error { _, err := transport.New(transport.WithDialer(nil)); return err }},
		{"base negative idle conns", func() error { _, err := transport.New(transport.WithMaxIdleConns(-1)); return err }},
		{"base negative header timeout", func() error {
			_, err := transport.New(transport.WithResponseHeaderTimeout(-time.Second))
			return err
		}},

		{"retry nil base", func() error { _, err := retry.New(nil); return err }},
		{"retry zero attempts", func() error { _, err := retry.New(base, retry.WithMaxAttempts(0)); return err }},
		{"retry zero initial wait", func() error {
			_, err := retry.New(base, retry.WithBackoff(0, time.Second, 2))
			return err
		}},
		{"retry max below initial", func() error {
			_, err := retry.New(base, retry.WithBackoff(time.Second, time.Millisecond, 2))
			return err
		}},
		{"retry multiplier below one", func() error {
			_, err := retry.New(base, retry.WithBackoff(time.Millisecond, time.Second, 0.5))
			return err
		}},
		{"retry NaN multiplier", func() error {
			_, err := retry.New(base, retry.WithBackoff(time.Millisecond, time.Second, math.NaN()))
			return err
		}},
		{"retry jitter above one", func() error { _, err := retry.New(base, retry.WithJitter(2)); return err }},
		{"retry negative attempt timeout", func() error {
			_, err := retry.New(base, retry.WithAttemptTimeout(-time.Second))
			return err
		}},
		{"retry nil condition", func() error { _, err := retry.New(base, retry.WithRetryIf(nil)); return err }},
		{"retry non-status code", func() error { _, err := retry.New(base, retry.WithRetryOn(42)); return err }},

		{"hedging nil base", func() error { _, err := retry.NewHedging(nil, time.Millisecond); return err }},
		{"hedging zero delay", func() error { _, err := retry.NewHedging(base, 0); return err }},
		{"hedging single request", func() error {
			_, err := retry.NewHedging(base, time.Millisecond, retry.WithMaxHedgedRequests(1))
			return err
		}},
		{"adaptive hedging negative percentile", func() error {
			_, err := retry.NewAdaptiveHedging(base, -0.1)
			return err
		}},
		{"adaptive hedging percentile above one", func() error {
			_, err := retry.NewAdaptiveHedging(base, 1.5)
			return err
		}},

		{"limiter nil base", func() error { _, err := limit.NewConcurrency(nil, 1); return err }},
		{"limiter zero capacity", func() error { _, err := limit.NewConcurrency(base, 0); return err }},
		{"limiter negative timeout", func() error {
			_, err := limit.NewConcurrency(base, 1, limit.WithAcquireTimeout(-time.Second))
			return err
		}},

		{"rate limit nil base", func() error { _, err := limit.NewRate(nil, 10, 1); return err }},
		{"rate limit zero rps", func() error { _, err := limit.NewRate(base, 0, 1); return err }},
		{"rate limit NaN rps", func() error { _, err := limit.NewRate(base, math.NaN(), 1); return err }},
		{"rate limit zero burst", func() error { _, err := limit.NewRate(base, 10, 0); return err }},
		{"rate limit zero buckets", func() error { _, err := limit.NewRate(base, 10, 1, limit.WithMaxBuckets(0)); return err }},
		{"rate limit negative server pause", func() error {
			_, err := limit.NewRate(base, 10, 1, limit.WithServerPause(-time.Second))
			return err
		}},

		{"circuit nil base", func() error { _, err := breaker.New(nil); return err }},
		{"circuit zero failure threshold", func() error {
			_, err := breaker.New(base, breaker.WithFailureThreshold(0))
			return err
		}},
		{"circuit zero success threshold", func() error {
			_, err := breaker.New(base, breaker.WithSuccessThreshold(0))
			return err
		}},
		{"circuit zero open timeout", func() error { _, err := breaker.New(base, breaker.WithOpenTimeout(0)); return err }},
		{"circuit nil classifier", func() error { _, err := breaker.New(base, breaker.WithIsFailure(nil)); return err }},
		{"circuit zero breakers", func() error { _, err := breaker.New(base, breaker.WithMaxBreakers(0)); return err }},

		{"compression nil base", func() error { _, err := compress.New(nil); return err }},
		{"compression gzip level too high", func() error {
			_, err := compress.New(base, compress.WithGzipLevel(10))
			return err
		}},
		{"compression deflate level too low", func() error {
			_, err := compress.New(base, compress.WithDeflateLevel(-3))
			return err
		}},
		{"compression encoding without a compressor", func() error {
			_, err := compress.New(base, compress.WithEncodings("not-an-encoding"))
			return err
		}},
		{"compression nil compressor", func() error {
			_, err := compress.New(base, compress.WithCompressor("x-custom", nil))
			return err
		}},
		{"compression nil pool", func() error {
			_, err := compress.New(base, compress.WithPool(nil))
			return err
		}},

		{"cache nil base", func() error { _, err := cache.New(nil, nil); return err }},
		{"cache negative stale-if-error", func() error {
			_, err := cache.New(base, nil, cache.WithStaleIfError(-time.Second))
			return err
		}},
		{"cache zero body limit", func() error {
			_, err := cache.New(base, nil, cache.WithMaxBodyBytes(0))
			return err
		}},
		{"cache zero retention", func() error { _, err := cache.New(base, nil, cache.WithMaxRetention(0)); return err }},
		{"cache zero revalidation concurrency", func() error {
			_, err := cache.New(base, nil, cache.WithRevalidation(time.Second, 0))
			return err
		}},
		{"cache empty identity header", func() error {
			_, err := cache.New(base, nil, cache.WithIdentityHeaders(""))
			return err
		}},
		{"memory cache zero entries", func() error { _, err := cache.NewMemory(cache.WithMaxEntries(0)); return err }},
		{"memory cache zero bytes", func() error { _, err := cache.NewMemory(cache.WithMaxBytes(0)); return err }},

		{"auth nil base", func() error {
			_, err := auth.New(nil, auth.Binding{URL: "https://h", Provider: auth.NewBearer("t")})
			return err
		}},
		{"auth no bindings", func() error { _, err := auth.New(base); return err }},
		{"auth nil provider", func() error { _, err := auth.New(base, auth.Binding{URL: "https://h"}); return err }},
		{"auth relative origin", func() error {
			_, err := auth.New(base, auth.Binding{URL: "/api", Provider: auth.NewBearer("t")})
			return err
		}},
		{"auth non-http origin", func() error {
			_, err := auth.New(base, auth.Binding{URL: "ftp://h", Provider: auth.NewBearer("t")})
			return err
		}},
		{"auth origin with userinfo", func() error {
			_, err := auth.New(base, auth.Binding{URL: "https://u:p@h", Provider: auth.NewBearer("t")})
			return err
		}},
		{"auth duplicate origin", func() error {
			_, err := auth.New(base,
				auth.Binding{URL: "https://h/a", Provider: auth.NewBearer("a")},
				auth.Binding{URL: "https://H:443/b", Provider: auth.NewBearer("b")})
			return err
		}},
		{"client auth bad origin", func() error {
			_, err := NewClient(WithAuth("not a url", auth.NewBearer("t")))
			return err
		}},
		{"metrics nil base", func() error { _, err := metrics.New(nil, nil); return err }},
		{"logging nil base", func() error { _, err := logging.New(nil, nil); return err }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.build()
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("expected ErrInvalidConfig, got %v", err)
			}
		})
	}
}

func TestNewClientNamesInvalidLayer(t *testing.T) {
	_, err := NewClient(WithRetry(retry.WithMaxAttempts(0)))
	if err == nil {
		t.Fatal("expected an error")
	}
	got := err.Error()
	if got != "httpx: retry: httpx: invalid configuration: retry: WithMaxAttempts must be >= 1, got 0" {
		t.Errorf("unexpected error text: %q", got)
	}
}

func TestDefaultsValidate(t *testing.T) {
	_, err := NewStandard()
	if err != nil {
		t.Fatalf("NewStandard defaults: %v", err)
	}
}

// A wrapper of the caller's that returns a nil *T hands the next constructor
// an interface that is not nil. Every constructor refuses it at the build,
// where the caller can see which layer is missing, not at the first request.
func TestConstructorsRefuseATypedNilBase(t *testing.T) {
	var missing http.RoundTripper = (*retry.Transport)(nil)
	provider := auth.NewBearer("t")
	source := httpxtest.Must(auth.NewTokenSource("t", time.Time{}, func(context.Context) (string, time.Time, error) {
		return "t", time.Time{}, nil
	}))
	defer func() { httpxtest.Must(0, source.Close()) }()

	for _, tt := range []struct {
		name  string
		build func() error
	}{
		{"compression", func() error { _, err := compress.New(missing); return err }},
		{"circuit breaker", func() error { _, err := breaker.New(missing); return err }},
		{"limiter", func() error { _, err := limit.NewConcurrency(missing, 1); return err }},
		{"rate limit", func() error { _, err := limit.NewRate(missing, 1, 1); return err }},
		{"retry", func() error { _, err := retry.New(missing); return err }},
		{"hedging", func() error { _, err := retry.NewHedging(missing, time.Second); return err }},
		{"adaptive hedging", func() error { _, err := retry.NewAdaptiveHedging(missing, 0.95); return err }},
		{"cache", func() error { _, err := cache.New(missing, nil); return err }},
		{"token auth", func() error {
			_, err := auth.NewTokenTransport(missing, auth.TokenBinding{URL: "https://h", Source: source})
			return err
		}},
		{"auth", func() error {
			_, err := auth.New(missing, auth.Binding{URL: "https://h", Provider: provider})
			return err
		}},
		{"metrics", func() error { _, err := metrics.New(missing, nil); return err }},
		{"logging", func() error { _, err := logging.New(missing, nil); return err }},
		{"client", func() error { _, err := NewClient(WithTransport(missing)); return err }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.build()
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("error %v, want ErrInvalidConfig", err)
			}
		})
	}
}

// A later WithConcurrencyLimit sets the limit and keeps the options given before it.
func TestClientComposesLimiterOptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		held := &httpxtest.SlowUpstream{Latency: time.Hour}
		client := httpxtest.Must(NewClient(
			WithTransport(held),
			WithConcurrencyLimit(1, limit.WithAcquireTimeout(time.Second)),
			WithConcurrencyLimit(2),
		))
		first := httpxtest.SendAsync(t.Context(), client.Transport, httpxtest.ItemsURL)
		second := httpxtest.SendAsync(t.Context(), client.Transport, httpxtest.ItemsURL)
		synctest.Wait()
		inFlight := held.Active.Load()
		if inFlight != 2 {
			t.Fatalf("%d requests in flight, want the later limit of 2", inFlight)
		}

		start := time.Now()
		err := httpxtest.Send(t, client.Transport, httpxtest.ItemsURL)
		waited := time.Since(start)
		if !errors.Is(err, limit.ErrAcquireTimeout) || waited != time.Second {
			t.Errorf("third request: %v after %s, want limit.ErrAcquireTimeout after the earlier 1s", err, waited)
		}

		time.Sleep(time.Hour)
		for _, done := range []<-chan error{first, second} {
			err = <-done
			if err != nil {
				t.Error(err)
			}
		}
	})
}

// A client given its own transport cannot also guard it: the policy would
// be dropped unseen.
func TestClientRefusesAnEgressPolicyOverItsOwnTransport(t *testing.T) {
	_, err := NewClient(WithTransport(http.DefaultTransport), WithBaseTransport(transport.WithEgressPolicy(transport.NewEgressPolicy())))
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("ignored egress: %v", err)
	}
}
