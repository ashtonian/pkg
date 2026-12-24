// Package prometheus reports an httpx client's events to Prometheus.
//
// [New] builds a [Hook] and registers it on the Registerer it is given. The
// hook is an [httpx.MetricsHook]: hand it to [httpx.WithMetrics] and the
// client's requests, retries, cache results, breaker changes, limiter waits,
// rate-limit refusals and hedges reach the registry. It is also a Prometheus
// Collector, so the Registerer that took it can unregister it. Nothing is
// registered on the default registry.
//
// Every label value comes from a fixed set. The client label is the name
// given to New; the method label is a standard method or "other"; the rest
// are a status class, an error reason, a retry cause, a cache result, a
// breaker state or a budget kind. A request's URL, path, query and headers
// never become a label. Its origin does only through [WithOriginLabel],
// whose function maps origins to a set the caller bounds.
//
// One hook can serve several clients, which then share its client label.
// Hooks on one registry need different client names and the same choice of
// origin label, since Prometheus wants one set of label names per metric.
package prometheus

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/httpx"
	prom "github.com/prometheus/client_golang/prometheus"
)

const namespace = "httpx"

const (
	labelClient      = "client"
	labelOrigin      = "origin"
	labelMethod      = "method"
	labelStatusClass = "status_class"
	labelReason      = "reason"
	labelCause       = "cause"
	labelResult      = "result"
	labelFrom        = "from"
	labelTo          = "to"
	labelState       = "state"
	labelKind        = "kind"
)

const (
	valueOther = "other"

	classError = "error"

	reasonCircuitOpen        = "circuit_open"
	reasonRateLimited        = "rate_limited"
	reasonLimiterTimeout     = "limiter_timeout"
	reasonAttemptTimeout     = "attempt_timeout"
	reasonDestinationRefused = "destination_refused"
	reasonAuthRefresh        = "auth_refresh"
	reasonCanceled           = "canceled"
	reasonDeadlineExceeded   = "deadline_exceeded"
	reasonTimeout            = "timeout"

	resultFresh = "fresh"
	resultStale = "stale"
	resultMiss  = "miss"

	kindRetry = "retry"
	kindHedge = "hedge"
)

// Option configures a Hook.
type Option func(*config)

type config struct {
	originLabel    func(httpx.Origin) string
	originLabelSet bool
	buckets        []float64
}

// WithOriginLabel adds an origin label to every metric. Its value is what
// label returns for the origin of the request's URL, or of the breaker for a
// circuit metric; a request without an http or https URL has the zero
// Origin. label runs on every event, so it must be cheap, must return the
// same value for the same origin, and must return values from a set the
// caller bounds: name the origins the service knows and give every other one
// a single value. Returning the host of an arbitrary URL gives the registry
// a series per host.
func WithOriginLabel(label func(httpx.Origin) string) Option {
	option := func(cfg *config) {
		cfg.originLabel = label
		cfg.originLabelSet = true
	}
	return option
}

// WithDurationBuckets sets the upper bounds, in seconds, of the request
// duration histogram's buckets. They must increase. The default is the
// Prometheus client's DefBuckets, 5 ms to 10 s.
func WithDurationBuckets(bounds ...float64) Option {
	option := func(cfg *config) { cfg.buckets = slices.Clone(bounds) }
	return option
}

func (cfg config) validate(reg prom.Registerer, client string) error {
	var errs []error
	if reg == nil {
		errs = append(errs, invalidConfig("New requires a Registerer"))
	}
	if client == "" {
		errs = append(errs, invalidConfig("New requires a client name"))
	}
	if cfg.originLabelSet && cfg.originLabel == nil {
		errs = append(errs, invalidConfig("WithOriginLabel requires a non-nil function"))
	}
	if !increasing(cfg.buckets) {
		errs = append(errs, invalidConfig("WithDurationBuckets requires increasing bounds, got %v", cfg.buckets))
	}
	err := errors.Join(errs...)
	return err
}

func invalidConfig(format string, args ...any) error {
	detail := fmt.Sprintf(format, args...)
	err := fmt.Errorf("%w: prometheus: %s", httpx.ErrInvalidConfig, detail)
	return err
}

func increasing(bounds []float64) bool {
	if len(bounds) == 0 {
		return false
	}
	previous := math.Inf(-1)
	for _, bound := range bounds {
		if math.IsNaN(bound) || bound <= previous {
			return false
		}
		previous = bound
	}
	return true
}

// Hook feeds a client's events to the metrics it collects. It is safe for
// concurrent use. Build one with New.
type Hook struct {
	// Embedded so an event httpx adds later is ignored, not a compile error.
	httpx.BaseMetricsHook

	originLabel func(httpx.Origin) string
	collectors  []prom.Collector

	inFlight        *prom.GaugeVec
	duration        *prom.HistogramVec
	failures        *prom.CounterVec
	retries         *prom.CounterVec
	cache           *prom.CounterVec
	transitions     *prom.CounterVec
	tripped         *prom.GaugeVec
	limiterBlocked  *prom.CounterVec
	rateLimited     *prom.CounterVec
	hedges          *prom.CounterVec
	hedgesWon       *prom.CounterVec
	budgetExhausted *prom.CounterVec
}

var (
	_ httpx.MetricsHook = (*Hook)(nil)
	_ prom.Collector    = (*Hook)(nil)
)

// New registers a hook's metrics on reg and returns the hook. client names
// the client, or the group of clients, the hook is given to; it is the value
// of every metric's client label. The error matches httpx.ErrInvalidConfig
// for a nil reg, an empty client or an invalid option, and is the
// Registerer's own when it refuses the metrics: a second hook with the same
// client name on one registry is the Prometheus client's
// AlreadyRegisteredError.
func New(reg prom.Registerer, client string, opts ...Option) (*Hook, error) {
	cfg := config{buckets: prom.DefBuckets}
	for _, opt := range opts {
		opt(&cfg)
	}
	err := cfg.validate(reg, client)
	if err != nil {
		return nil, err
	}
	hook := newHook(client, cfg)
	err = reg.Register(hook)
	if err != nil {
		err = fmt.Errorf("registering httpx metrics for client %q: %w", client, err)
		return nil, err
	}
	if hook.originLabel == nil {
		hook.exportZeros()
	}
	return hook, nil
}

// vectors builds a hook's metrics with the labels they all share.
type vectors struct {
	constLabels prom.Labels
	origin      bool
}

func (v vectors) labelNames(names []string) []string {
	if v.origin {
		names = append(names, labelOrigin)
	}
	return names
}

func (v vectors) counter(name, help string, names ...string) *prom.CounterVec {
	opts := prom.CounterOpts{Namespace: namespace, Name: name, Help: help, ConstLabels: v.constLabels}
	labelNames := v.labelNames(names)
	vec := prom.NewCounterVec(opts, labelNames)
	return vec
}

func (v vectors) gauge(name, help string, names ...string) *prom.GaugeVec {
	opts := prom.GaugeOpts{Namespace: namespace, Name: name, Help: help, ConstLabels: v.constLabels}
	labelNames := v.labelNames(names)
	vec := prom.NewGaugeVec(opts, labelNames)
	return vec
}

func (v vectors) histogram(name, help string, buckets []float64, names ...string) *prom.HistogramVec {
	opts := prom.HistogramOpts{Namespace: namespace, Name: name, Help: help, ConstLabels: v.constLabels, Buckets: buckets}
	labelNames := v.labelNames(names)
	vec := prom.NewHistogramVec(opts, labelNames)
	return vec
}

func newHook(client string, cfg config) *Hook {
	v := vectors{
		constLabels: prom.Labels{labelClient: client},
		origin:      cfg.originLabel != nil,
	}
	h := &Hook{originLabel: cfg.originLabel}
	h.inFlight = v.gauge("requests_in_flight",
		"Round trips in progress: requests sent whose response headers or error have not returned.")
	h.duration = v.histogram("request_duration_seconds",
		"Time from a request entering the client to its response headers or error, with retries, hedges and waits.",
		cfg.buckets, labelMethod, labelStatusClass)
	h.failures = v.counter("request_errors_total",
		"Round trips that returned an error and no response.",
		labelMethod, labelReason)
	h.retries = v.counter("retries_total",
		"Attempts that failed and were sent again.",
		labelMethod, labelCause)
	h.cache = v.counter("cache_requests_total",
		"Requests the cache answered from storage, fresh or stale, or could not.",
		labelResult)
	h.transitions = v.counter("circuit_transitions_total",
		"Circuit breaker state changes.",
		labelFrom, labelTo)
	h.tripped = v.gauge("circuit_breakers_tripped",
		"Origins whose circuit breaker is open or half-open.",
		labelState)
	h.limiterBlocked = v.counter("limiter_blocked_total",
		"Requests that found every concurrency slot taken and waited for one.")
	h.rateLimited = v.counter("rate_limited_total",
		"Requests the rate limiter refused.")
	h.hedges = v.counter("hedges_total",
		"Hedge attempts sent.")
	h.hedgesWon = v.counter("hedges_won_total",
		"Responses that came from a hedge attempt and not from the first.")
	h.budgetExhausted = v.counter("budget_exhausted_total",
		"Retries and hedges the retry budget did not allow.",
		labelKind)
	h.collectors = []prom.Collector{
		h.inFlight, h.duration, h.failures, h.retries, h.cache, h.transitions, h.tripped,
		h.limiterBlocked, h.rateLimited, h.hedges, h.hedgesWon, h.budgetExhausted,
	}
	return h
}

// exportZeros creates the series whose labels are known before any event, so
// a scrape shows them at zero and a rate or an alert on them has a start.
func (h *Hook) exportZeros() {
	h.inFlight.WithLabelValues()
	h.limiterBlocked.WithLabelValues()
	h.rateLimited.WithLabelValues()
	h.hedges.WithLabelValues()
	h.hedgesWon.WithLabelValues()
	for _, result := range []string{resultFresh, resultStale, resultMiss} {
		h.cache.WithLabelValues(result)
	}
	for _, state := range []httpx.State{httpx.StateOpen, httpx.StateHalfOpen} {
		label := state.String()
		h.tripped.WithLabelValues(label)
	}
	// The changes an httpx breaker reports: it opens, probes, and from a
	// probe opens again or closes, and a reset or dropped breaker goes
	// straight to closed.
	changes := []struct{ from, to httpx.State }{
		{from: httpx.StateClosed, to: httpx.StateOpen},
		{from: httpx.StateOpen, to: httpx.StateHalfOpen},
		{from: httpx.StateHalfOpen, to: httpx.StateOpen},
		{from: httpx.StateHalfOpen, to: httpx.StateClosed},
		{from: httpx.StateOpen, to: httpx.StateClosed},
	}
	for _, change := range changes {
		from := change.from.String()
		to := change.to.String()
		h.transitions.WithLabelValues(from, to)
	}
	for _, kind := range []string{kindRetry, kindHedge} {
		h.budgetExhausted.WithLabelValues(kind)
	}
}

// Describe implements the Prometheus Collector.
func (h *Hook) Describe(ch chan<- *prom.Desc) {
	for _, c := range h.collectors {
		c.Describe(ch)
	}
}

// Collect implements the Prometheus Collector.
func (h *Hook) Collect(ch chan<- prom.Metric) {
	for _, c := range h.collectors {
		c.Collect(ch)
	}
}

// labels returns values, followed by the origin label when the hook has one.
func (h *Hook) labels(origin httpx.Origin, values ...string) []string {
	if h.originLabel == nil {
		return values
	}
	label := h.originLabel(origin)
	// The client panics on a label value that is not UTF-8, and a host can
	// carry percent-decoded bytes that are not.
	label = strings.ToValidUTF8(label, "\uFFFD")
	values = append(values, label)
	return values
}

// OnRequest counts a round trip as in flight.
func (h *Hook) OnRequest(req *http.Request) {
	origin := requestOrigin(req)
	labels := h.labels(origin)
	h.inFlight.WithLabelValues(labels...).Inc()
}

// OnResponse records the round trip's duration under its method and status
// class and, when it returned an error, counts the error under its reason.
func (h *Hook) OnResponse(req *http.Request, resp *http.Response, duration time.Duration, err error) {
	origin := requestOrigin(req)
	method := methodLabel(req)
	class := statusClass(resp, err)
	inFlightLabels := h.labels(origin)
	h.inFlight.WithLabelValues(inFlightLabels...).Dec()
	durationLabels := h.labels(origin, method, class)
	seconds := duration.Seconds()
	h.duration.WithLabelValues(durationLabels...).Observe(seconds)
	if err == nil {
		return
	}
	reason := errorReason(req, err)
	failureLabels := h.labels(origin, method, reason)
	h.failures.WithLabelValues(failureLabels...).Inc()
}

// OnRetry counts a retried attempt under its cause.
func (h *Hook) OnRetry(req *http.Request, _ int, cause httpx.RetryCause, _ error) {
	origin := requestOrigin(req)
	method := methodLabel(req)
	label := causeLabel(cause)
	labels := h.labels(origin, method, label)
	h.retries.WithLabelValues(labels...).Inc()
}

// OnCacheHit counts a response served from the cache as fresh or stale.
func (h *Hook) OnCacheHit(req *http.Request, fresh bool) {
	origin := requestOrigin(req)
	result := resultStale
	if fresh {
		result = resultFresh
	}
	labels := h.labels(origin, result)
	h.cache.WithLabelValues(labels...).Inc()
}

// OnCacheMiss counts a request the cache could not answer from storage.
func (h *Hook) OnCacheMiss(req *http.Request) {
	origin := requestOrigin(req)
	labels := h.labels(origin, resultMiss)
	h.cache.WithLabelValues(labels...).Inc()
}

// OnCircuitStateChange counts the change and moves the origin's breaker
// between the tripped gauge's states. httpx reports a dropped or reset
// breaker as a change to closed, so the gauge returns to zero with it.
func (h *Hook) OnCircuitStateChange(origin httpx.Origin, from, to httpx.State) {
	fromLabel := from.String()
	toLabel := to.String()
	changeLabels := h.labels(origin, fromLabel, toLabel)
	h.transitions.WithLabelValues(changeLabels...).Inc()
	if from != httpx.StateClosed {
		leftLabels := h.labels(origin, fromLabel)
		h.tripped.WithLabelValues(leftLabels...).Dec()
	}
	if to != httpx.StateClosed {
		enteredLabels := h.labels(origin, toLabel)
		h.tripped.WithLabelValues(enteredLabels...).Inc()
	}
}

// OnLimiterBlocked counts a request that waited for a concurrency slot.
func (h *Hook) OnLimiterBlocked(req *http.Request) {
	origin := requestOrigin(req)
	labels := h.labels(origin)
	h.limiterBlocked.WithLabelValues(labels...).Inc()
}

// OnRateLimited counts a request the rate limiter refused.
func (h *Hook) OnRateLimited(req *http.Request) {
	origin := requestOrigin(req)
	labels := h.labels(origin)
	h.rateLimited.WithLabelValues(labels...).Inc()
}

// OnHedge counts a hedge attempt sent.
func (h *Hook) OnHedge(req *http.Request, _ int) {
	origin := requestOrigin(req)
	labels := h.labels(origin)
	h.hedges.WithLabelValues(labels...).Inc()
}

// OnHedgeWon counts a response that came from a hedge attempt.
func (h *Hook) OnHedgeWon(req *http.Request, _ int) {
	origin := requestOrigin(req)
	labels := h.labels(origin)
	h.hedgesWon.WithLabelValues(labels...).Inc()
}

// OnRetryBudgetExhausted counts a retry the retry budget did not allow.
func (h *Hook) OnRetryBudgetExhausted(req *http.Request) {
	origin := requestOrigin(req)
	labels := h.labels(origin, kindRetry)
	h.budgetExhausted.WithLabelValues(labels...).Inc()
}

// OnHedgeBudgetExhausted counts a hedge the retry budget did not allow.
func (h *Hook) OnHedgeBudgetExhausted(req *http.Request) {
	origin := requestOrigin(req)
	labels := h.labels(origin, kindHedge)
	h.budgetExhausted.WithLabelValues(labels...).Inc()
}

func requestOrigin(req *http.Request) httpx.Origin {
	if req == nil {
		return httpx.Origin{}
	}
	origin := httpx.OriginOf(req.URL)
	return origin
}

// methodLabel bounds the method label: a caller can send any token as a
// method.
func methodLabel(req *http.Request) string {
	if req == nil {
		return valueOther
	}
	switch req.Method {
	case "":
		return http.MethodGet
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace, httpx.MethodQuery:
		return req.Method
	default:
		return valueOther
	}
}

func statusClass(resp *http.Response, err error) string {
	if err != nil || resp == nil {
		return classError
	}
	switch resp.StatusCode / 100 {
	case 1:
		return "1xx"
	case 2:
		return "2xx"
	case 3:
		return "3xx"
	case 4:
		return "4xx"
	case 5:
		return "5xx"
	default:
		return valueOther
	}
}

// errorReason names what refused or ended req's round trip. httpx's own
// refusals come first: an attempt timeout also matches the deadline it wraps.
func errorReason(req *http.Request, err error) string {
	switch {
	case errors.Is(err, httpx.ErrCircuitOpen):
		return reasonCircuitOpen
	case errors.Is(err, httpx.ErrRateLimited):
		return reasonRateLimited
	case errors.Is(err, httpx.ErrLimiterTimeout):
		return reasonLimiterTimeout
	case errors.Is(err, httpx.ErrAttemptTimeout):
		return reasonAttemptTimeout
	case errors.Is(err, httpx.ErrDestinationRefused):
		return reasonDestinationRefused
	case errors.Is(err, httpx.ErrAuthRefresh):
		return reasonAuthRefresh
	case errors.Is(err, context.Canceled):
		return reasonCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return reasonDeadlineExceeded
	}
	if req != nil {
		reason := contextReason(req.Context())
		if reason != "" {
			return reason
		}
	}
	netErr, ok := errors.AsType[net.Error](err)
	if ok && netErr.Timeout() {
		return reasonTimeout
	}
	return valueOther
}

// contextReason reports how ctx ended, or "" while it has not. A round trip
// that http.Client.Timeout ends can return an error that matches no context
// error: net/http stops the transport and expires the request's context at
// the same instant, and the transport's own error can come first. So a
// deadline that has passed counts before the context reports it, which is
// also how net/http decides the request timed out.
func contextReason(ctx context.Context) string {
	err := ctx.Err()
	switch {
	case errors.Is(err, context.Canceled):
		return reasonCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return reasonDeadlineExceeded
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return ""
	}
	now := time.Now()
	if now.Before(deadline) {
		return ""
	}
	return reasonDeadlineExceeded
}

// causeLabel bounds the cause label to the causes this version knows.
func causeLabel(cause httpx.RetryCause) string {
	switch cause {
	case httpx.RetryCauseStatus, httpx.RetryCauseNetwork, httpx.RetryCauseTimeout:
		label := string(cause)
		return label
	default:
		return string(httpx.RetryCauseUnknown)
	}
}
