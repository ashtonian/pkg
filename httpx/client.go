package httpx

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/compress"
	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/limit"
	"github.com/ashtonian/pkg/httpx/logging"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
)

// NewClient creates a new http.Client with the configured transport stack.
//
// The stack order is fixed, independent of the order options are passed; the
// package documentation lists it. Every enabled layer validates its
// configuration. Repeated options for the same layer apply their nested options
// in call order. Positional arguments such as the cache store or limiter size
// use the last value supplied. The first invalid layer's error is returned, wrapping
// [ErrInvalidConfig].
//
// Example:
//
//	client, err := httpx.NewClient(
//	    httpx.WithBaseTransport(transport.WithHTTP2()),
//	    httpx.WithCompression(),
//	    httpx.WithRetry(retry.WithMaxAttempts(3)),
//	    httpx.WithCircuitBreaker(),
//	)
//
// [WithLayer] puts a transport of the caller's own between two of the layers.
func NewClient(opts ...Option) (*http.Client, error) {
	cfg := &clientConfig{checkRedirect: CheckQueryRedirect}

	for _, opt := range opts {
		opt(cfg)
	}

	client, err := cfg.build()
	return client, err
}

// ErrInvalidConfig is wrapped by every construction-time validation failure:
// those NewClient and NewStandard return, and those of every layer package's
// constructors.
var ErrInvalidConfig = cfgerr.ErrInvalid

// Option configures a client.
type Option func(*clientConfig)

// clientConfig holds configuration for building an http.Client.
type clientConfig struct {
	transport    http.RoundTripper
	transportSet bool // true when WithTransport() was applied
	timeout      time.Duration
	timeoutSet   bool // true when WithTimeout() was applied; zero means "default"
	jar          http.CookieJar
	// checkRedirect is CheckQueryRedirect unless WithCheckRedirect was applied.
	checkRedirect func(*http.Request, []*http.Request) error
	layers        []callerLayer
	// standardAttempt is the attempt timeout NewStandard sets, 0 without it.
	standardAttempt time.Duration

	// Transport stack configuration
	baseOpts        []transport.Option
	compressionOpts []compress.Option
	cacheStore      cache.Store
	cacheOpts       []cache.Option
	retryOpts       []retry.Option
	metricsHook     metrics.Hook
	loggingHook     logging.Hook
	loggingOpts     []logging.Option
	limiterMax      int
	limiterOpts     []limit.ConcurrencyOption
	rateLimitRPS    float64
	rateLimitBurst  int
	rateLimitOpts   []limit.RateOption
	circuitOpts     []breaker.Option
	hedgingDelay    time.Duration
	hedgingOpts     []retry.HedgingOption
	budget          *retry.Budget
	budgetSet       bool // true when WithBudget() was applied, even with nil
	authBindings    []auth.Binding
	tokenBindings   []auth.TokenBinding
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

const (
	// defaultBudgetRatio and defaultBudgetPerSecond are the budget of a client
	// that both hedges and retries: a fifth of what the caller sends, and enough
	// for a client that sends little.
	defaultBudgetRatio     = 0.2
	defaultBudgetPerSecond = 10
)

func (cfg *clientConfig) build() (_ *http.Client, err error) {
	if cfg.timeoutSet && cfg.timeout < 0 {
		err = cfgerr.Invalid("WithTimeout must be >= 0, got %s", cfg.timeout)
		return nil, err
	}
	if cfg.lifecycleSet && cfg.lifecycle == nil {
		err = cfgerr.Invalid("WithLifecycle requires a non-nil lifecycle")
		return nil, err
	}
	if cfg.budget != nil && !cfg.useRetry && !cfg.useHedging {
		err = cfgerr.Invalid("WithBudget bounds retries and hedges: it needs WithRetry or WithHedging")
		return nil, err
	}
	if cfg.checkRedirect == nil {
		err = cfgerr.Invalid("WithCheckRedirect requires a non-nil function")
		return nil, err
	}
	err = cfg.validateLayers()
	if err != nil {
		return nil, err
	}
	err = cfg.applyDefaults()
	if err != nil {
		return nil, err
	}

	owner := &buildOwner{}
	defer owner.stopOnError(&err)
	stack, err := cfg.baseTransport()
	if err != nil {
		return nil, err
	}
	if !cfg.transportSet {
		owner.ownBase(stack)
	}

	// Layers are listed innermost to outermost:
	//   base -> compression -> circuit -> limiter -> ratelimit -> retry ->
	//   hedging -> cache -> token auth -> auth -> metrics -> logging
	//
	// Every network attempt passes the breaker and both admission budgets:
	// the breaker is innermost so it tracks each attempt's outcome, and the
	// limiter and rate limit sit inside retry and hedging so a retried or
	// hedged attempt spends a slot and a token like the first — but outside
	// the breaker, so a local rejection (limit.ErrRateLimited, limit.ErrAcquireTimeout)
	// never counts as an origin failure. Neither error is retried: a retry
	// beyond the budget fails with it, or waits under limit.WithWait.
	// The cache sits outside all of that, so a hit needs no slot or token
	// and is served even while the breaker is open (stale-if-error included),
	// while its refreshes take the protected path below it. Auth is outside
	// the cache so the cache partitions by the credential the request
	// actually carries, whatever header an API key provider sends it in.
	// A client-level metrics hook also receives every layer's own events. A
	// hook passed to one layer (retry.WithHook, cache.WithHook, breaker.WithHook,
	// limit.WithConcurrencyHook, limit.WithRateHook, retry.WithHedgingHook) is applied after
	// it and takes precedence there.
	retryOpts, cacheOpts := cfg.retryOpts, cfg.cacheOpts
	circuitOpts, limiterOpts := cfg.circuitOpts, cfg.limiterOpts
	rateLimitOpts, hedgingOpts := cfg.rateLimitOpts, cfg.hedgingOpts
	if cfg.useMetrics && cfg.metricsHook != nil {
		retryOpts = append([]retry.Option{retry.WithHook(cfg.metricsHook)}, retryOpts...)
		cacheOpts = append([]cache.Option{cache.WithHook(cfg.metricsHook)}, cacheOpts...)
		circuitOpts = append([]breaker.Option{breaker.WithHook(cfg.metricsHook)}, circuitOpts...)
		limiterOpts = append([]limit.ConcurrencyOption{limit.WithConcurrencyHook(cfg.metricsHook)}, limiterOpts...)
		rateLimitOpts = append([]limit.RateOption{limit.WithRateHook(cfg.metricsHook)}, rateLimitOpts...)
		hedgingOpts = append([]retry.HedgingOption{retry.WithHedgingHook(cfg.metricsHook)}, hedgingOpts...)
	}
	// A client-level budget is shared by retries and hedges; a budget passed
	// to one layer (retry.WithBudget, retry.WithHedgingBudget) takes precedence
	// there.
	if cfg.budget != nil {
		retryOpts = append([]retry.Option{retry.WithBudget(cfg.budget)}, retryOpts...)
		hedgingOpts = append([]retry.HedgingOption{retry.WithHedgingBudget(cfg.budget)}, hedgingOpts...)
	}
	var keyHeaders, keyParams []string
	for _, binding := range cfg.authBindings {
		keyHeaders = append(keyHeaders, auth.APIKeyHeaders(binding.Provider)...)
		keyParams = append(keyParams, auth.QueryParamNames(binding.Provider)...)
	}
	cacheOpts = slices.Concat(cacheOpts, []cache.Option{
		cache.WithIdentityHeaders(keyHeaders...),
		cache.WithSensitiveQueryParams(keyParams...),
	})
	layers := []clientLayer{
		cfg.layersAt(InsideCompression),
		{"compression", cfg.useCompression, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(compress.New(rt, cfg.compressionOpts...))
			return roundTripper, asRoundTripperErr
		}},
		cfg.layersAt(InsideBreaker),
		{"circuit breaker", cfg.useCircuitBreaker, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(breaker.New(rt, circuitOpts...))
			return roundTripper, asRoundTripperErr
		}},
		{"limiter", cfg.useLimiter, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(limit.NewConcurrency(rt, cfg.limiterMax, limiterOpts...))
			return roundTripper, asRoundTripperErr
		}},
		{"rate limit", cfg.useRateLimit, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(limit.NewRate(rt, cfg.rateLimitRPS, cfg.rateLimitBurst, rateLimitOpts...))
			return roundTripper, asRoundTripperErr
		}},
		cfg.layersAt(InsideRetry),
		{"retry", cfg.useRetry, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(retry.New(rt, retryOpts...))
			return roundTripper, asRoundTripperErr
		}},
		{"hedging", cfg.useHedging, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(retry.NewHedging(rt, cfg.hedgingDelay, hedgingOpts...))
			return roundTripper, asRoundTripperErr
		}},
		cfg.layersAt(InsideCache),
		{"cache", cfg.useCache, func(rt http.RoundTripper) (http.RoundTripper, error) {
			cacheTransport, cacheErr := cache.New(rt, cfg.cacheStore, cacheOpts...)
			if cacheErr != nil {
				return nil, cacheErr
			}
			owner.cache = cacheTransport
			return cacheTransport, nil
		}},
		cfg.layersAt(InsideAuth),
		{"token auth", len(cfg.tokenBindings) > 0, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(auth.NewTokenTransport(rt, cfg.tokenBindings...))
			return roundTripper, asRoundTripperErr
		}},
		{"auth", len(cfg.authBindings) > 0, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(auth.New(rt, cfg.authBindings...))
			return roundTripper, asRoundTripperErr
		}},
		cfg.layersAt(InsideMetrics),
		{"metrics", cfg.useMetrics, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(metrics.New(rt, cfg.metricsHook))
			return roundTripper, asRoundTripperErr
		}},
		{"logging", cfg.useLogging, func(rt http.RoundTripper) (http.RoundTripper, error) {
			roundTripper, asRoundTripperErr := asRoundTripper(logging.New(rt, cfg.loggingHook, cfg.loggingOpts...))
			return roundTripper, asRoundTripperErr
		}},
		cfg.layersAt(Outermost),
	}
	for _, l := range layers {
		if !l.enabled {
			continue
		}
		next, err := l.wrap(stack)
		if err != nil {
			err = fmt.Errorf("httpx: %s: %w", l.name, err)
			return nil, err
		}
		stack = next
	}
	finishErr := owner.finish(cfg.lifecycle)
	if finishErr != nil {
		return nil, finishErr
	}

	client := &http.Client{
		CheckRedirect: cfg.checkRedirect,
		Transport:     stack,
		Timeout:       cfg.timeout,
		Jar:           cfg.jar,
	}
	return client, nil
}

// applyDefaults adds what the build sets for the layers unless the caller did:
// each default goes before the caller's options, which therefore replace it.
func (cfg *clientConfig) applyDefaults() error {
	if !cfg.timeoutSet {
		cfg.timeout = DefaultTimeout
	}
	// The base's response header timeout and NewStandard's attempt timeout suit
	// the default. A caller that allows a request longer has said how long an
	// answer may take.
	longer := cfg.timeout > DefaultTimeout
	if longer {
		cfg.baseOpts = slices.Insert(cfg.baseOpts, 0, transport.WithResponseHeaderTimeout(cfg.timeout))
	}
	if cfg.standardAttempt > 0 && !longer {
		cfg.retryOpts = slices.Insert(cfg.retryOpts, 0, retry.WithAttemptTimeout(cfg.standardAttempt))
	}
	// Each hedge runs a retry sequence of its own, so the two multiply.
	if cfg.useRetry && cfg.useHedging && !cfg.budgetSet {
		budget, err := retry.NewBudget(defaultBudgetRatio, defaultBudgetPerSecond)
		if err != nil {
			return err
		}
		cfg.budget = budget
	}
	return nil
}

func (cfg *clientConfig) baseTransport() (http.RoundTripper, error) {
	if cfg.transportSet {
		if transport.HasEgressPolicy(cfg.baseOpts...) {
			err := cfgerr.Invalid("WithEgressPolicy cannot be combined with WithTransport; construct the guarded base explicitly")
			return nil, err
		}
		if cfgerr.IsNil(cfg.transport) {
			err := cfgerr.Invalid("WithTransport requires a non-nil transport")
			return nil, err
		}
		return cfg.transport, nil
	}
	t, err := transport.New(cfg.baseOpts...)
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
func WithBaseTransport(opts ...transport.Option) Option {
	option := func(cfg *clientConfig) {
		cfg.baseOpts = append(cfg.baseOpts, opts...)
	}
	return option
}

// WithCompression enables response compression negotiation and lazy decoding.
// It does not compress request bodies.
func WithCompression(opts ...compress.Option) Option {
	option := func(cfg *clientConfig) {
		cfg.useCompression = true
		cfg.compressionOpts = append(cfg.compressionOpts, opts...)
	}
	return option
}

// WithCache enables the RFC 9111 private cache (see cache.Transport). A nil
// store uses a default cache.NewMemory. The client owns the cache: pass
// WithLifecycle to stop its background revalidations at shutdown.
func WithCache(store cache.Store, opts ...cache.Option) Option {
	option := func(cfg *clientConfig) {
		cfg.useCache = true
		cfg.cacheStore = store
		cfg.cacheOpts = append(cfg.cacheOpts, opts...)
	}
	return option
}

// WithRetry enables retry with exponential backoff.
func WithRetry(opts ...retry.Option) Option {
	option := func(cfg *clientConfig) {
		cfg.useRetry = true
		cfg.retryOpts = append(cfg.retryOpts, opts...)
	}
	return option
}

// WithoutRetry sends each request once, with no attempt timeout: it drops
// every WithRetry before it, and [NewStandard]'s retry. A later WithRetry
// starts again from [retry.New]'s defaults.
func WithoutRetry() Option {
	option := func(cfg *clientConfig) {
		cfg.useRetry = false
		cfg.retryOpts = nil
		cfg.standardAttempt = 0
	}
	return option
}

// WithBudget makes the client's retries and hedges spend from one budget,
// so together they add at most the budget's ratio to what the caller sends
// each origin. It needs WithRetry or WithHedging.
//
// A client with both has a budget by default, since each hedge runs a retry
// sequence of its own: one retry or hedge for every five requests to an
// origin, and ten a second whatever the traffic. A nil budget is none.
func WithBudget(budget *retry.Budget) Option {
	option := func(cfg *clientConfig) {
		cfg.budget = budget
		cfg.budgetSet = true
	}
	return option
}

// WithMetrics adds a metrics.Transport that reports each request to hook, and
// hands hook to every other layer the client builds, so it receives their
// events too.
func WithMetrics(hook metrics.Hook) Option {
	option := func(cfg *clientConfig) {
		cfg.useMetrics = true
		cfg.metricsHook = hook
	}
	return option
}

// WithLogging enables request/response logging.
func WithLogging(hook logging.Hook, opts ...logging.Option) Option {
	option := func(cfg *clientConfig) {
		cfg.useLogging = true
		cfg.loggingHook = hook
		cfg.loggingOpts = append(cfg.loggingOpts, opts...)
	}
	return option
}

// WithConcurrencyLimit enables concurrency limiting.
func WithConcurrencyLimit(maxConcurrent int, opts ...limit.ConcurrencyOption) Option {
	option := func(cfg *clientConfig) {
		cfg.useLimiter = true
		cfg.limiterMax = maxConcurrent
		cfg.limiterOpts = append(cfg.limiterOpts, opts...)
	}
	return option
}

// WithRateLimit enables rate limiting.
func WithRateLimit(rps float64, burst int, opts ...limit.RateOption) Option {
	option := func(cfg *clientConfig) {
		cfg.useRateLimit = true
		cfg.rateLimitRPS = rps
		cfg.rateLimitBurst = burst
		cfg.rateLimitOpts = append(cfg.rateLimitOpts, opts...)
	}
	return option
}

// WithCircuitBreaker enables circuit breaker.
func WithCircuitBreaker(opts ...breaker.Option) Option {
	option := func(cfg *clientConfig) {
		cfg.useCircuitBreaker = true
		cfg.circuitOpts = append(cfg.circuitOpts, opts...)
	}
	return option
}

// WithHedging enables request hedging. With WithRetry as well, the client has
// a default budget for both; see [WithBudget].
func WithHedging(delay time.Duration, opts ...retry.HedgingOption) Option {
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
// WithCache keeps callers apart by the header an [auth.APIKey] sends, alone
// or in a [auth.Chain]. A header another provider sets needs
// [cache.WithIdentityHeaders] unless its name says credential.
func WithAuth(originURL string, provider auth.Provider) Option {
	option := func(cfg *clientConfig) {
		cfg.authBindings = append(cfg.authBindings, auth.Binding{URL: originURL, Provider: provider})
	}
	return option
}

// WithTokenAuth attaches credentials before cache lookup and replays a 401 once.
func WithTokenAuth(originURL string, src auth.TokenSource) Option {
	option := func(cfg *clientConfig) {
		cfg.tokenBindings = append(cfg.tokenBindings, auth.TokenBinding{URL: originURL, Source: src})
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
//
// A timeout longer than the default also lets a server take that long to
// answer: the base transport's response header timeout becomes d, and
// [NewStandard] sets no attempt timeout, unless the caller sets
// [transport.WithResponseHeaderTimeout] or [retry.WithAttemptTimeout]. A
// shorter one, and 0, leave both as they are.
func WithTimeout(d time.Duration) Option {
	option := func(cfg *clientConfig) {
		cfg.timeout = d
		cfg.timeoutSet = true
	}
	return option
}

// WithCheckRedirect sets the client's redirect policy, http.Client's
// CheckRedirect, in place of [CheckQueryRedirect]. A function that returns
// [http.ErrUseLastResponse] follows no redirect and returns the 3xx response.
//
// CheckQueryRedirect stops after ten redirects, sends a QUERY and its body on
// only within one origin, and follows a 303 with GET. A policy that follows
// redirects gives those up unless it calls CheckQueryRedirect for them.
func WithCheckRedirect(check func(req *http.Request, via []*http.Request) error) Option {
	option := func(cfg *clientConfig) {
		cfg.checkRedirect = check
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
		inner := w.Unwrap()
		return inner
	}
	return nil
}

// NewStandard returns an *http.Client with compression, safe retries and
// a bounded timeout for ordinary outbound API calls. Pass
// additional [Option]s to override or extend the defaults for a
// specific call site (e.g. circuit breaker around a flaky upstream,
// hedging for a latency-sensitive endpoint).
//
// Default configuration:
//
//   - Base transport with HTTP/2 + tuned pool defaults
//     (MaxIdleConns 100 / MaxIdleConnsPerHost 10 / IdleConnTimeout 90s
//     / TLSHandshakeTimeout 10s / ResponseHeaderTimeout 30s)
//   - Compression (gzip and zlib deflate)
//   - Retry with exponential backoff (3 attempts; transient failures) for
//     idempotent requests, requests carrying Idempotency-Key and requests
//     whose context comes from retry.WithReplaySafe; any other POST or PATCH is
//     sent once unless the client opts in with retry.WithNonIdempotent
//   - 9s for each attempt to send the request and receive the response headers,
//     a POST or PATCH that is sent once included
//   - 30s overall request timeout, which all three attempts and their backoff
//     fit in, so that a server that accepts a request and never answers is
//     retried
//
// An endpoint that needs longer to answer, or a body that takes longer to
// upload, needs a longer WithTimeout. It also lifts the 9s bound, and with it
// the retry of a server that never answers: add
// WithRetry([retry.WithAttemptTimeout](d)) to give each attempt a share again.
// [WithoutRetry] sends each request once.
//
// No HTTP cache is wired by default. Callers that want one opt in with
// WithCache, which partitions stored responses by the request headers that hold
// a credential by their name, an API key provider's header and any
// cache.WithIdentityHeaders. Configure all other identity headers;
// identities hidden in a transport, such as mTLS, need separate stores. Pass
// WithLifecycle to stop the cache's background revalidations at shutdown.
//
// Callers that need cancellation pass a [context.Context] with a
// deadline; the 30s ceiling is the upper bound, not the floor.
//
// The typed helpers decode JSON and XML. A call decodes CBOR, MessagePack or
// protobuf when it passes the codec of the separate codec/cbor, codec/msgpack
// or codec/proto module with [WithResponseCodecs].
//
// NewStandard returns an error wrapping [ErrInvalidConfig] when an override
// is invalid; the defaults alone always validate.
func NewStandard(opts ...Option) (*http.Client, error) {
	defaults := []Option{
		WithBaseTransport(transport.WithHTTP2()),
		WithCompression(),
		WithRetry(retry.WithMaxAttempts(3)),
		withStandardAttempt(9 * time.Second),
	}
	all := make([]Option, 0, len(defaults)+len(opts))
	all = append(all, defaults...)
	all = append(all, opts...)
	standard, err := NewClient(all...)
	return standard, err
}

// withStandardAttempt bounds each attempt by d unless the caller sets an
// attempt timeout or a longer client timeout.
func withStandardAttempt(d time.Duration) Option {
	option := func(cfg *clientConfig) {
		cfg.standardAttempt = d
	}
	return option
}

// MustNewStandard is [NewStandard] for statically known options: it panics
// when they are invalid, like regexp.MustCompile. Use it only for zero-config
// defaults built from literal options; call NewStandard and handle the error
// whenever an option value comes from runtime configuration.
func MustNewStandard(opts ...Option) *http.Client {
	c, err := NewStandard(opts...)
	if err != nil {
		panic(err)
	}
	return c
}

// wrappedTransport is implemented by transports that wrap another transport.
type wrappedTransport interface {
	Unwrap() http.RoundTripper
}
