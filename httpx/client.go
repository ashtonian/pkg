package httpx

import (
	"fmt"
	"net/http"
	"slices"
	"time"
)

// NewClient creates a new http.Client with the configured transport stack.
//
// The stack order is fixed (see [NewClient]'s build order below), independent
// of the order options are passed. Every enabled layer validates its
// configuration. Repeated options for the same layer apply their nested options
// in call order. Positional arguments such as the cache store or limiter size
// use the last value supplied. The first invalid layer's error is returned, wrapping
// [ErrInvalidConfig].
//
// Example:
//
//	client, err := httpx.NewClient(
//	    httpx.WithBaseTransport(httpx.WithHTTP2()),
//	    httpx.WithCompression(),
//	    httpx.WithRetry(httpx.WithMaxAttempts(3)),
//	    httpx.WithCircuitBreaker(),
//	)
func NewClient(opts ...Option) (*http.Client, error) {
	cfg := &clientConfig{}

	for _, opt := range opts {
		opt(cfg)
	}

	client, err := cfg.build()
	return client, err
}

// Option configures a client.
type Option func(*clientConfig)

// clientConfig holds configuration for building an http.Client.
type clientConfig struct {
	transport    http.RoundTripper
	transportSet bool // true when WithTransport() was applied
	timeout      time.Duration
	timeoutSet   bool // true when WithTimeout() was applied; zero means "default"
	jar          http.CookieJar

	// Transport stack configuration
	baseOpts        []BaseOption
	compressionOpts []CompressionOption
	cacheStore      CacheStore
	cacheOpts       []CacheOption
	retryOpts       []RetryOption
	metricsHook     MetricsHook
	loggingHook     LoggingHook
	loggingOpts     []LoggingOption
	limiterMax      int
	limiterOpts     []LimiterOption
	rateLimitRPS    float64
	rateLimitBurst  int
	rateLimitOpts   []RateLimitOption
	circuitOpts     []CircuitOption
	hedgingDelay    time.Duration
	hedgingOpts     []HedgingOption
	budget          *RetryBudget
	authBindings    []AuthBinding
	tokenBindings   []TokenBinding
	lifecycle       *Lifecycle
	lifecycleSet    bool // true when WithLifecycle() was applied, even with nil

	// Feature flags
	useCompression    bool
	useCache          bool
	useRetry          bool
	useMetrics        bool
	useLogging        bool
	useLimiter        bool
	useRateLimit      bool
	useCircuitBreaker bool
	useHedging        bool
}

// clientLayer is one optional decorator in the fixed NewClient stack.
type clientLayer struct {
	name    string
	enabled bool
	wrap    func(http.RoundTripper) (http.RoundTripper, error)
}

func (cfg *clientConfig) build() (_ *http.Client, err error) {
	if cfg.timeoutSet && cfg.timeout < 0 {
		err = invalidConfig("WithTimeout must be >= 0, got %s", cfg.timeout)
		return nil, err
	}
	if cfg.lifecycleSet && cfg.lifecycle == nil {
		err = invalidConfig("WithLifecycle requires a non-nil lifecycle")
		return nil, err
	}
	if cfg.budget != nil && !cfg.useRetry && !cfg.useHedging {
		err = invalidConfig("WithBudget bounds retries and hedges: it needs WithRetry or WithHedging")
		return nil, err
	}

	owner := &buildOwner{}
	defer owner.stopOnError(&err)
	transport, err := cfg.baseTransport()
	if err != nil {
		return nil, err
	}
	if !cfg.transportSet {
		owner.ownBase(transport)
	}

	// Layers are listed innermost to outermost:
	//   base -> compression -> circuit -> limiter -> ratelimit -> retry ->
	//   hedging -> cache -> token auth -> auth -> metrics -> logging
	//
	// Every network attempt passes the breaker and both admission budgets:
	// the breaker is innermost so it tracks each attempt's outcome, and the
	// limiter and rate limit sit inside retry and hedging so a retried or
	// hedged attempt spends a slot and a token like the first — but outside
	// the breaker, so a local rejection (ErrRateLimited, ErrLimiterTimeout)
	// never counts as an origin failure. Neither error is retried: a retry
	// beyond the budget fails with it, or waits under WithWait.
	// The cache sits outside all of that, so a hit needs no slot or token
	// and is served even while the breaker is open (stale-if-error included),
	// while its refreshes take the protected path below it. Auth is outside
	// the cache so the cache partitions by the credential the request
	// actually carries, whatever header an API key provider sends it in.
	// A client-level metrics hook also receives every layer's own events. A
	// hook passed to one layer (WithRetryHook, WithCacheHook, WithCircuitHook,
	// WithLimiterHook, WithRateLimitHook, WithHedgingHook) is applied after
	// it and takes precedence there.
	retryOpts, cacheOpts := cfg.retryOpts, cfg.cacheOpts
	circuitOpts, limiterOpts := cfg.circuitOpts, cfg.limiterOpts
	rateLimitOpts, hedgingOpts := cfg.rateLimitOpts, cfg.hedgingOpts
	if cfg.useMetrics && cfg.metricsHook != nil {
		retryOpts = append([]RetryOption{WithRetryHook(cfg.metricsHook)}, retryOpts...)
		cacheOpts = append([]CacheOption{WithCacheHook(cfg.metricsHook)}, cacheOpts...)
		circuitOpts = append([]CircuitOption{WithCircuitHook(cfg.metricsHook)}, circuitOpts...)
		limiterOpts = append([]LimiterOption{WithLimiterHook(cfg.metricsHook)}, limiterOpts...)
		rateLimitOpts = append([]RateLimitOption{WithRateLimitHook(cfg.metricsHook)}, rateLimitOpts...)
		hedgingOpts = append([]HedgingOption{WithHedgingHook(cfg.metricsHook)}, hedgingOpts...)
	}
	// A client-level budget is shared by retries and hedges; a budget passed
	// to one layer (WithRetryBudget, WithHedgingBudget) takes precedence
	// there.
	if cfg.budget != nil {
		retryOpts = append([]RetryOption{WithRetryBudget(cfg.budget)}, retryOpts...)
		hedgingOpts = append([]HedgingOption{WithHedgingBudget(cfg.budget)}, hedgingOpts...)
	}
	var keyHeaders []string
	for _, binding := range cfg.authBindings {
		keyHeaders = append(keyHeaders, apiKeyHeaders(binding.Provider)...)
	}
	cacheOpts = slices.Concat(cacheOpts, []CacheOption{WithCacheIdentityHeaders(keyHeaders...)})
	layers := []clientLayer{
		{"compression", cfg.useCompression, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(NewCompressionTransport(rt, cfg.compressionOpts...))
			return roundTripper, asRoundTripperErr
		}},
		{"circuit breaker", cfg.useCircuitBreaker, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(NewCircuitTransport(rt, circuitOpts...))
			return roundTripper, asRoundTripperErr
		}},
		{"limiter", cfg.useLimiter, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(NewLimiterTransport(rt, cfg.limiterMax, limiterOpts...))
			return roundTripper, asRoundTripperErr
		}},
		{"rate limit", cfg.useRateLimit, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(NewRateLimitTransport(rt, cfg.rateLimitRPS, cfg.rateLimitBurst, rateLimitOpts...))
			return roundTripper, asRoundTripperErr
		}},
		{"retry", cfg.useRetry, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(NewRetryTransport(rt, retryOpts...))
			return roundTripper, asRoundTripperErr
		}},
		{"hedging", cfg.useHedging, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(NewHedgingTransport(rt, cfg.hedgingDelay, hedgingOpts...))
			return roundTripper, asRoundTripperErr
		}},
		{"cache", cfg.useCache, func(rt http.RoundTripper) (http.RoundTripper, error) {
			cacheTransport, cacheErr := NewCacheTransport(rt, cfg.cacheStore, cacheOpts...)
			if cacheErr != nil {
				return nil, cacheErr
			}
			owner.cache = cacheTransport
			return cacheTransport, nil
		}},
		{"token auth", len(cfg.tokenBindings) > 0, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(NewTokenTransport(rt, cfg.tokenBindings...))
			return roundTripper, asRoundTripperErr
		}},
		{"auth", len(cfg.authBindings) > 0, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(NewAuthTransport(rt, cfg.authBindings...))
			return roundTripper, asRoundTripperErr
		}},
		{"metrics", cfg.useMetrics, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(NewMetricsTransport(rt, cfg.metricsHook))
			return roundTripper, asRoundTripperErr
		}},
		{"logging", cfg.useLogging, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(NewLoggingTransport(rt, cfg.loggingHook, cfg.loggingOpts...))
			return roundTripper, asRoundTripperErr
		}},
	}
	for _, l := range layers {
		if !l.enabled {
			continue
		}
		next, err := l.wrap(transport)
		if err != nil {
			err = fmt.Errorf("httpx: %s: %w", l.name, err)
			return nil, err
		}
		transport = next
	}
	finishErr := owner.finish(cfg.lifecycle)
	if finishErr != nil {
		return nil, finishErr
	}

	timeout := cfg.timeout
	if !cfg.timeoutSet {
		timeout = DefaultTimeout
	}

	client := &http.Client{
		CheckRedirect: CheckQueryRedirect,
		Transport:     transport,
		Timeout:       timeout,
		Jar:           cfg.jar,
	}
	return client, nil
}

func (cfg *clientConfig) baseTransport() (http.RoundTripper, error) {
	if cfg.transportSet {
		base := defaultBaseConfig()
		for _, opt := range cfg.baseOpts {
			opt(base)
		}
		if base.egressSet {
			err := invalidConfig("WithEgressPolicy cannot be combined with WithTransport; construct the guarded base explicitly")
			return nil, err
		}
		if isNil(cfg.transport) {
			err := invalidConfig("WithTransport requires a non-nil transport")
			return nil, err
		}
		return cfg.transport, nil
	}
	t, err := NewBaseTransport(cfg.baseOpts...)
	if err != nil {
		return nil, err
	}
	return t, nil
}

// asRoundTripper adapts a typed constructor result to the RoundTripper
// interface without turning a nil *T into a non-nil interface.
func asRoundTripper[T http.RoundTripper](t T, err error) (http.RoundTripper, error) {
	if err != nil {
		return nil, err
	}
	return t, nil
}

// WithTransport sets a custom base transport. The configured base
// transport options (WithBaseTransport) are ignored when this is set.
func WithTransport(t http.RoundTripper) Option {
	option := func(cfg *clientConfig) {
		cfg.transport = t
		cfg.transportSet = true
	}
	return option
}

// WithBaseTransport configures the base http.Transport.
func WithBaseTransport(opts ...BaseOption) Option {
	option := func(cfg *clientConfig) {
		cfg.baseOpts = append(cfg.baseOpts, opts...)
	}
	return option
}

// WithCompression enables response compression negotiation and lazy decoding.
// It does not compress request bodies.
func WithCompression(opts ...CompressionOption) Option {
	option := func(cfg *clientConfig) {
		cfg.useCompression = true
		cfg.compressionOpts = append(cfg.compressionOpts, opts...)
	}
	return option
}

// WithCache enables the RFC 9111 private cache (see CacheTransport). A nil
// store uses a default NewMemoryCache. The client owns the cache: pass
// WithLifecycle to stop its background revalidations at shutdown.
func WithCache(store CacheStore, opts ...CacheOption) Option {
	option := func(cfg *clientConfig) {
		cfg.useCache = true
		cfg.cacheStore = store
		cfg.cacheOpts = append(cfg.cacheOpts, opts...)
	}
	return option
}

// WithRetry enables retry with exponential backoff.
func WithRetry(opts ...RetryOption) Option {
	option := func(cfg *clientConfig) {
		cfg.useRetry = true
		cfg.retryOpts = append(cfg.retryOpts, opts...)
	}
	return option
}

// WithBudget makes the client's retries and hedges spend from one budget,
// so together they add at most the budget's ratio to what the caller sends
// each origin. It needs WithRetry or WithHedging. A nil budget is none.
func WithBudget(budget *RetryBudget) Option {
	option := func(cfg *clientConfig) {
		cfg.budget = budget
	}
	return option
}

// WithMetrics adds a MetricsTransport that reports each request to hook, and
// hands hook to every other layer the client builds, so it receives their
// events too.
func WithMetrics(hook MetricsHook) Option {
	option := func(cfg *clientConfig) {
		cfg.useMetrics = true
		cfg.metricsHook = hook
	}
	return option
}

// WithLogging enables request/response logging.
func WithLogging(hook LoggingHook, opts ...LoggingOption) Option {
	option := func(cfg *clientConfig) {
		cfg.useLogging = true
		cfg.loggingHook = hook
		cfg.loggingOpts = append(cfg.loggingOpts, opts...)
	}
	return option
}

// WithLimiter enables concurrency limiting.
func WithLimiter(maxConcurrent int, opts ...LimiterOption) Option {
	option := func(cfg *clientConfig) {
		cfg.useLimiter = true
		cfg.limiterMax = maxConcurrent
		cfg.limiterOpts = append(cfg.limiterOpts, opts...)
	}
	return option
}

// WithRateLimit enables rate limiting.
func WithRateLimit(rps float64, burst int, opts ...RateLimitOption) Option {
	option := func(cfg *clientConfig) {
		cfg.useRateLimit = true
		cfg.rateLimitRPS = rps
		cfg.rateLimitBurst = burst
		cfg.rateLimitOpts = append(cfg.rateLimitOpts, opts...)
	}
	return option
}

// WithCircuitBreaker enables circuit breaker.
func WithCircuitBreaker(opts ...CircuitOption) Option {
	option := func(cfg *clientConfig) {
		cfg.useCircuitBreaker = true
		cfg.circuitOpts = append(cfg.circuitOpts, opts...)
	}
	return option
}

// WithHedging enables request hedging.
func WithHedging(delay time.Duration, opts ...HedgingOption) Option {
	option := func(cfg *clientConfig) {
		cfg.useHedging = true
		cfg.hedgingDelay = delay
		cfg.hedgingOpts = append(cfg.hedgingOpts, opts...)
	}
	return option
}

// WithAuth binds provider to the origin (scheme, host and port) of
// originURL; any path is ignored. Credentials are added only to requests for
// that origin — never to another host, port or scheme, including redirect
// hops the client follows. Repeat WithAuth to bind further origins.
//
// WithCache keeps callers apart by the header an [APIKeyProvider] sends, alone
// or in a [ChainAuthProvider]. A header another provider sets needs
// [WithCacheIdentityHeaders] unless its name says credential.
func WithAuth(originURL string, provider AuthProvider) Option {
	option := func(cfg *clientConfig) {
		cfg.authBindings = append(cfg.authBindings, AuthBinding{URL: originURL, Provider: provider})
	}
	return option
}

// WithTokenAuth attaches credentials before cache lookup and replays a 401 once.
func WithTokenAuth(originURL string, src TokenSource) Option {
	option := func(cfg *clientConfig) {
		cfg.tokenBindings = append(cfg.tokenBindings, TokenBinding{URL: originURL, Source: src})
	}
	return option
}

// DefaultTimeout is the overall request timeout applied by NewClient when
// the caller passes no WithTimeout option. Set WithTimeout(0) to disable it
// (e.g., for long-poll endpoints); base transport timeouts still apply.
const DefaultTimeout = 30 * time.Second

// WithTimeout sets the overall client timeout (applied to the whole
// request including body read). Pass 0 to disable; default is
// [DefaultTimeout].
func WithTimeout(d time.Duration) Option {
	option := func(cfg *clientConfig) {
		cfg.timeout = d
		cfg.timeoutSet = true
	}
	return option
}

// WithJar sets the cookie jar.
func WithJar(jar http.CookieJar) Option {
	option := func(cfg *clientConfig) {
		cfg.jar = jar
	}
	return option
}

// TransportStack returns the transport stack for inspection.
func TransportStack(client *http.Client) []http.RoundTripper {
	var stack []http.RoundTripper
	t := client.Transport

	for t != nil {
		stack = append(stack, t)
		t = unwrapTransport(t)
	}

	return stack
}

// unwrapTransport gets the wrapped transport if there is one.
func unwrapTransport(t http.RoundTripper) http.RoundTripper {
	w, ok := t.(wrappedTransport)
	if ok {
		transport := w.Unwrap()
		return transport
	}
	return nil
}
