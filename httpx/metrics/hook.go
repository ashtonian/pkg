package metrics

import (
	"net/http"
	"time"

	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/limit"
	"github.com/ashtonian/pkg/httpx/origin"
	"github.com/ashtonian/pkg/httpx/retry"
)

// Hook receives every layer's events for observability. A client
// from httpx.NewClient hands the hook given to httpx.WithMetrics to each layer
// it builds.
// A layer built on its own takes the hook through its own option:
// retry.WithHook, cache.WithHook, breaker.WithHook, limit.WithConcurrencyHook,
// limit.WithRateHook or retry.WithHedgingHook.
//
// Methods may be added to this interface as layers gain events. Embed
// BaseHook in an implementation so that it still compiles when one
// is.
//
// Hooks run synchronously and may be called concurrently. Blocking or
// panicking affects the caller. Each breaker transport delivers transitions
// serially on whichever caller drains the queue. A blocked hook can stall
// new requests through it; see [breaker.WithMaxBreakers].
// Methods that receive a request receive
// the live one: label by its method or a caller's own name for the client,
// never by its URL or headers.
type Hook interface {
	// OnRequest reports a request entering a Transport.
	OnRequest(req *http.Request)
	// OnResponse reports that request's round trip ending, with the
	// response or the error the layers below returned.
	OnResponse(req *http.Request, resp *http.Response, duration time.Duration, err error)

	retry.Hook
	retry.HedgingHook
	cache.Hook
	breaker.Hook
	limit.ConcurrencyHook
	limit.RateHook
}

// BaseHook implements Hook with methods that do nothing. Embed
// it and define the events an implementation counts.
type BaseHook struct{}

// OnRequest does nothing.
func (BaseHook) OnRequest(*http.Request) {}

// OnResponse does nothing.
func (BaseHook) OnResponse(*http.Request, *http.Response, time.Duration, error) {}

// OnAttempt does nothing.
func (BaseHook) OnAttempt(*http.Request, int, *http.Response, time.Duration, error) {}

// OnRetry does nothing.
func (BaseHook) OnRetry(*http.Request, int, retry.Cause, error) {}

// OnCacheHit does nothing.
func (BaseHook) OnCacheHit(*http.Request, bool) {}

// OnCacheMiss does nothing.
func (BaseHook) OnCacheMiss(*http.Request) {}

// OnCircuitStateChange does nothing.
func (BaseHook) OnCircuitStateChange(origin.Origin, breaker.State, breaker.State) {}

// OnLimiterBlocked does nothing.
func (BaseHook) OnLimiterBlocked(*http.Request) {}

// OnRateLimited does nothing.
func (BaseHook) OnRateLimited(*http.Request) {}

// OnRateWait does nothing.
func (BaseHook) OnRateWait(*http.Request, time.Duration) {}

// OnHedge does nothing.
func (BaseHook) OnHedge(*http.Request, int) {}

// OnHedgeWon does nothing.
func (BaseHook) OnHedgeWon(*http.Request, int) {}

// OnRetryBudgetExhausted does nothing.
func (BaseHook) OnRetryBudgetExhausted(*http.Request) {}

// OnHedgeBudgetExhausted does nothing.
func (BaseHook) OnHedgeBudgetExhausted(*http.Request) {}
