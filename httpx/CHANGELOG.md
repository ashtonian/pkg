# Changelog

## [0.18.0](https://github.com/ashtonian/pkg/compare/httpx/v0.17.1...httpx/v0.18.0) (2027-01-02)


### ⚠ BREAKING CHANGES

* **httpx:** auth.WithTokenClock and retry.WithBudgetClock are gone. A test that set one runs in synctest.Test instead, where time.Sleep moves the clock.

### Bug Fixes

* refuse what cannot work when a client or loader is built, and keep two built from one value apart ([#918](https://github.com/ashtonian/pkg/issues/918)) ([6fe9638](https://github.com/ashtonian/pkg/commit/6fe9638e87ab17a4bbc19111a86f3f4eec89d9f9))


### Performance Improvements

* fewer allocations and header scans in httpx and config ([#928](https://github.com/ashtonian/pkg/issues/928)) ([4d4f67f](https://github.com/ashtonian/pkg/commit/4d4f67fc7985a8a3b48c6d638469d48b305b3fe2))
* fewer copies and allocations in httpx, state, config and gowalker ([#917](https://github.com/ashtonian/pkg/issues/917)) ([5c7a868](https://github.com/ashtonian/pkg/commit/5c7a8685501fe255df0330fbbdedc8bef3db8f54))


### Code Refactoring

* **httpx:** remove the clock options of a token source and a retry budget ([#922](https://github.com/ashtonian/pkg/issues/922)) ([5ed80a2](https://github.com/ashtonian/pkg/commit/5ed80a292500173e08a53430654e96aeb05fc1bc))

## [0.17.1](https://github.com/ashtonian/pkg/compare/httpx/v0.17.0...httpx/v0.17.1) (2026-12-31)


### Bug Fixes

* **httpx/transport:** refuse Azure's platform address in an egress policy ([#890](https://github.com/ashtonian/pkg/issues/890)) ([cc981c5](https://github.com/ashtonian/pkg/commit/cc981c5f62c19febc09e6527bd2545ca9fa8467a)), refs [#887](https://github.com/ashtonian/pkg/issues/887)

## [0.17.0](https://github.com/ashtonian/pkg/compare/httpx/v0.16.0...httpx/v0.17.0) (2026-12-31)


### Features

* **httpx:** keep an egress policy behind a proxy, and let it refuse more ([#877](https://github.com/ashtonian/pkg/issues/877)) ([5564030](https://github.com/ashtonian/pkg/commit/5564030fef80c1fa3a5d72382d21e92c18b0e6ab)), refs [#876](https://github.com/ashtonian/pkg/issues/876)

## [0.16.0](https://github.com/ashtonian/pkg/compare/httpx/v0.15.0...httpx/v0.16.0) (2026-12-31)


### ⚠ BREAKING CHANGES

* **httpx:** retry.Hook, and metrics.Hook with it, has a new method OnAttempt; embed metrics.BaseHook to go without it. Cache keys of URLs with a userinfo or a credential in the query change, so what a persistent store holds for them is fetched again.
* **httpx:** with a WithTimeout over 30 seconds the response header timeout is as long as the client's, and NewStandard bounds no attempt at 9 seconds, so it no longer retries a server that never answers; set retry.WithAttemptTimeout to keep that. A client with both WithRetry and WithHedging sends at most one retry or hedge for every five requests to an origin plus ten a second; pass WithBudget to change that, nil for none.

### Features

* **httpx:** bring a cache stripe back after a failed store write ([#868](https://github.com/ashtonian/pkg/issues/868)) ([d49a04a](https://github.com/ashtonian/pkg/commit/d49a04a90b55bc36e2376e60ebdb6b7a58e948bc)), refs [#850](https://github.com/ashtonian/pkg/issues/850)
* **httpx:** place a caller's layer, bound a shutdown and follow the caller's timeout ([#863](https://github.com/ashtonian/pkg/issues/863)) ([b669b4a](https://github.com/ashtonian/pkg/commit/b669b4a21116931fc2db8207a157176076547397)), refs [#850](https://github.com/ashtonian/pkg/issues/850)


### Bug Fixes

* give WithOnError the reload's context, and correct deadlines, lock files and dropped logs ([#856](https://github.com/ashtonian/pkg/issues/856)) ([0650db5](https://github.com/ashtonian/pkg/commit/0650db539de59f83b1086073983f8993b7426483)), refs [#850](https://github.com/ashtonian/pkg/issues/850)

## [0.15.0](https://github.com/ashtonian/pkg/compare/httpx/v0.14.0...httpx/v0.15.0) (2026-12-31)


### ⚠ BREAKING CHANGES

* At WithMaxBreakers(n) queued transitions, new requests wait for delivery or context cancellation across all origins. Keep hooks short and never wait for another request through the same transport. State and Reset remain safe to call from a hook.

### Features

* **httpx:** limit.WithServerPause holds an origin's requests back after a 429 ([#849](https://github.com/ashtonian/pkg/issues/849)) ([af7299a](https://github.com/ashtonian/pkg/commit/af7299a37169db79d53ae85c45dc7c4e6c8b642c)), refs [#843](https://github.com/ashtonian/pkg/issues/843)


### Bug Fixes

* bound breaker events, preserve cache and reload state, and align the guides ([#845](https://github.com/ashtonian/pkg/issues/845)) ([c3dfdeb](https://github.com/ashtonian/pkg/commit/c3dfdeb27c3cb5cfa03bf88273f95c1fde6dbaf9))

## [0.14.0](https://github.com/ashtonian/pkg/compare/httpx/v0.13.0...httpx/v0.14.0) (2026-12-27)


### ⚠ BREAKING CHANGES

* **httpx:** limit.RateHook and metrics.Hook gain the method OnRateWait, which takes the request and the wait. A hook that embeds metrics.BaseHook compiles as it is, and one that implements either interface in full adds the method. The error of a request refused under WithWait now ends with the time to the next token and that it is past the request's deadline, in place of the limiter's own text.

### Features

* **httpx:** a request that waits for a rate limiter token reports the wait and its length ([#835](https://github.com/ashtonian/pkg/issues/835)) ([579bb50](https://github.com/ashtonian/pkg/commit/579bb506e3a86e5308338d67c0a7c83067e93d56)), refs [#824](https://github.com/ashtonian/pkg/issues/824)

## [0.13.0](https://github.com/ashtonian/pkg/compare/httpx/v0.12.0...httpx/v0.13.0) (2026-12-26)


### ⚠ BREAKING CHANGES

* **httpx:** auth.Basic's Username and Password, auth.APIKey's Key and Header, auth.QueryParam's Key and Value and auth.Chain's Providers are unexported. Build each with NewBasic, NewAPIKey or NewAPIKeyWithHeader, NewQueryParam and NewChain, and use an auth.ProviderFunc for a credential that changes.
* **httpx:** a typed helper and DecodeResponse return a *DecodeError in place of the codec's own error. Match a codec's error with errors.Is or errors.As instead of comparing the returned error with it.
* **httpx:** a Bearer, Basic, APIKey, QueryParam or Chain marshaled to JSON holds [REDACTED] in place of its credential, so one stored that way can no longer be read back. A struct that embeds a provider now takes its String, Format, LogValue and MarshalJSON, and prints and marshals as the provider alone unless it defines its own.
* **httpx:** RefreshingTokenSource.Token returns the held token and no error when a refresh inside the margin fails; WithOnRefresh still reports the failure. For auth.DefaultRefreshBackoffInitial (1 s), doubling up to auth.DefaultRefreshBackoffMax (30 s), after a refresh that produced no token, Token and Refresh return that failure without calling the RefreshFunc when no usable token is held. auth.WithRefreshBackoff sets shorter waits.

### Features

* **httpx:** a body that does not decode is a *DecodeError matching ErrDecode ([#804](https://github.com/ashtonian/pkg/issues/804)) ([9698492](https://github.com/ashtonian/pkg/commit/9698492df9aa9d2e9d5e5b2dba494bf51cd8b461)), refs [#776](https://github.com/ashtonian/pkg/issues/776)
* **httpx:** a token source serves its valid token when an early refresh fails, and holds off after a failure ([#796](https://github.com/ashtonian/pkg/issues/796)) ([ec92395](https://github.com/ashtonian/pkg/commit/ec9239566d7da416119fd0ab9634468827d9d8ec)), refs [#770](https://github.com/ashtonian/pkg/issues/770)
* **httpx:** cache/cachetest checks a custom Store against the cache's contract ([#803](https://github.com/ashtonian/pkg/issues/803)) ([f137f76](https://github.com/ashtonian/pkg/commit/f137f763991c5fcd5ab9b3adfe07e17a21b56a88)), refs [#783](https://github.com/ashtonian/pkg/issues/783)
* **httpx:** no print reaches an auth provider's credential, and only its constructor sets it ([#813](https://github.com/ashtonian/pkg/issues/813)) ([a8a1821](https://github.com/ashtonian/pkg/commit/a8a1821cadb0d99ac2e2cb85a20a148ebba9e7b1)), refs [#775](https://github.com/ashtonian/pkg/issues/775)
* **httpx:** the auth providers and the token source print without their credential ([#798](https://github.com/ashtonian/pkg/issues/798)) ([46b29b1](https://github.com/ashtonian/pkg/commit/46b29b1b16d886ecaa8f0f5e31f2ea0655c41929)), refs [#775](https://github.com/ashtonian/pkg/issues/775)


### Bug Fixes

* **httpx:** auth.QueryParam leaves the caller's query as it was written ([#789](https://github.com/ashtonian/pkg/issues/789)) ([714ef42](https://github.com/ashtonian/pkg/commit/714ef4287adb8f77043e36bbe058d17a76d7c567)), refs [#765](https://github.com/ashtonian/pkg/issues/765)
* **httpx:** logging redacts the URLs in Link and Refresh headers ([#787](https://github.com/ashtonian/pkg/issues/787)) ([f440780](https://github.com/ashtonian/pkg/commit/f440780bbaa967ce9faa71d56265697bdc3f8ef8)), refs [#766](https://github.com/ashtonian/pkg/issues/766)

## [0.12.0](https://github.com/ashtonian/pkg/compare/httpx/v0.11.0...httpx/v0.12.0) (2026-12-25)


### ⚠ BREAKING CHANGES

* **httpx:** package httpx no longer declares the 42 names v0.11.0 kept for the add-on modules; call each in its layer's package. A name not listed as renamed keeps its name there. auth: NewBearerTokenProvider is auth.NewBearer and ErrAuthRefresh is auth.ErrRefresh; NewTokenSource, RefreshingTokenSource, TokenOption, WithOnRefresh and ErrTokenSourceClosed. breaker: ErrCircuitOpen is breaker.ErrOpen; State, StateClosed, StateOpen, StateHalfOpen, WithFailureThreshold, WithSuccessThreshold and WithOpenTimeout. cache: WithCacheHook is cache.WithHook; WithStaleIfError and WithStaleWhileRevalidate. compress: NewCompressionTransport is compress.New; Compressor, EncodingBrotli and WithCompressor. limit: ErrLimiterTimeout is limit.ErrAcquireTimeout; ErrRateLimited. metrics: MetricsHook is metrics.Hook and BaseMetricsHook is metrics.BaseHook; CountingHook. origin: Origin is origin.Origin, ParseOrigin is origin.Parse and OriginOf is origin.Of. retry: RetryCause is retry.Cause, and RetryCauseStatus, RetryCauseNetwork, RetryCauseTimeout and RetryCauseUnknown lose the Retry prefix; ErrAttemptTimeout, WithMaxAttempts, WithBackoff, WithJitter and WithRetryOn. transport: ErrDestinationRefused. In the root, WithLimiter is WithConcurrencyLimit. httpx/compress/brotli, httpx/metrics/prometheus and httpx/oauth2 called these names until the releases that require httpx v0.11.0, so upgrade them with httpx.

### Features

* **httpx:** the add-ons call the layer packages, and package httpx drops the names it forwarded to them ([#757](https://github.com/ashtonian/pkg/issues/757)) ([c5659d2](https://github.com/ashtonian/pkg/commit/c5659d27cb3e6c3086d9e8c064b68570f11750da))

## [0.11.0](https://github.com/ashtonian/pkg/compare/httpx/v0.10.1...httpx/v0.11.0) (2026-12-25)


### ⚠ BREAKING CHANGES

* **httpx:** the transport layers leave package httpx for packages of their own under github.com/ashtonian/pkg/httpx, and names drop the layer they repeated. A name not listed here keeps its name in its layer's package, as httpx.WithMaxAttempts is retry.WithMaxAttempts. transport: NewBaseTransport is New, BaseOption is Option; the base options, EgressPolicy and ErrDestinationRefused move with them. retry: NewRetryTransport is New, RetryTransport Transport, RetryOption Option, RetryHook Hook, WithRetryHook WithHook, WithRetryNonIdempotent WithNonIdempotent, RetryCause Cause and RetryCauseStatus, RetryCauseNetwork, RetryCauseTimeout, RetryCauseUnknown lose the Retry prefix, NewHedgingTransport is NewHedging, NewAdaptiveHedgingTransport NewAdaptiveHedging, RetryBudget Budget, NewRetryBudget NewBudget, RetryBudgetOption BudgetOption, WithRetryBudget WithBudget; ResendCount, WithReplaySafe and ErrAttemptTimeout move with them. cache: NewCacheTransport is New, CacheTransport Transport, CacheOption Option, CacheHook Hook, WithCacheHook WithHook, CacheStore Store, QueryCacheStore QueryStore, CachedResponse Response, MemoryCache Memory, NewMemoryCache NewMemory, MemoryCacheOption MemoryOption, CacheError Error, CacheOperation Operation, CacheRead OpRead, CacheWrite OpWrite, CacheDelete OpDelete, ErrCacheCapacity ErrCapacity, ErrCacheDisabled ErrDisabled, WithCacheIdentityHeaders WithIdentityHeaders, WithMaxCacheBodyBytes WithMaxBodyBytes, WithOnCacheError WithOnError, WithQueryCache WithQuery, DefaultMaxCacheBodyBytes DefaultMaxBodyBytes, DefaultMemoryCacheMaxBytes DefaultMemoryMaxBytes, DefaultMemoryCacheMaxEntries DefaultMemoryMaxEntries. compress: NewCompressionTransport is New, CompressionTransport Transport, CompressionOption Option, WithCompressionPool WithPool; Compressor, BufferPool and the Encoding constants move with them. auth: NewAuthTransport is New, AuthTransport Transport, AuthBinding Binding, AuthProvider Provider, FuncAuthProvider ProviderFunc, BearerTokenProvider Bearer, NewBearerTokenProvider NewBearer, BasicAuthProvider Basic, NewBasicAuthProvider NewBasic, APIKeyProvider APIKey, NewAPIKeyProvider NewAPIKey, NewAPIKeyProviderWithHeader NewAPIKeyWithHeader, QueryParamAuthProvider QueryParam, NewQueryParamAuthProvider NewQueryParam, ChainAuthProvider Chain, NewChainAuthProvider NewChain, ErrAuthRefresh ErrRefresh; the token source, TokenTransport and their options move with them. breaker: NewCircuitTransport is New, CircuitTransport Transport, CircuitOption Option, CircuitHook Hook, WithCircuitHook WithHook, ErrCircuitOpen ErrOpen; State and its options move with them. limit: NewLimiterTransport is NewConcurrency, LimiterTransport ConcurrencyTransport, LimiterOption ConcurrencyOption, LimiterHook ConcurrencyHook, WithLimiterHook WithConcurrencyHook, ErrLimiterTimeout ErrAcquireTimeout, NewRateLimitTransport NewRate, RateLimitTransport RateTransport, RateLimitOption RateOption, RateLimitHook RateHook, WithRateLimitHook WithRateHook. logging: NewLoggingTransport is New, LoggingTransport Transport, LoggingOption Option, LoggingHook Hook, NewSlogLoggingHook NewSlogHook, StructuredLoggingHook StructuredHook, LogEntry Entry. metrics: NewMetricsTransport is New, MetricsTransport Transport, MetricsHook Hook, BaseMetricsHook BaseHook; CountingHook, LatencyHook and MultiHook move with them. origin: Origin moves there, ParseOrigin is Parse and OriginOf is Of. In the root, WithLimiter is WithConcurrencyLimit, and DefaultMaxOrigins is replaced by breaker.DefaultMaxBreakers, limit.DefaultMaxBuckets and retry.DefaultBudgetMaxOrigins. The names the add-on modules call still resolve in the root for this release.

### Features

* **httpx:** each layer is a package of its own ([#752](https://github.com/ashtonian/pkg/issues/752)) ([a46a52e](https://github.com/ashtonian/pkg/commit/a46a52eaff78e991f3df4fa55639a09961bd32b2)), refs [#656](https://github.com/ashtonian/pkg/issues/656)

## [0.10.1](https://github.com/ashtonian/pkg/compare/httpx/v0.10.0...httpx/v0.10.1) (2026-12-25)


### Bug Fixes

* **httpx:** the add-ons and examples require httpx v0.10.0 and use its typed-helper contract ([#743](https://github.com/ashtonian/pkg/issues/743)) ([5430305](https://github.com/ashtonian/pkg/commit/5430305ba564e49486062a438b8987bc69642d57))
* **httpx:** the guide says what the QUERY redirect check is for on each Go ([#749](https://github.com/ashtonian/pkg/issues/749)) ([558cfe2](https://github.com/ashtonian/pkg/commit/558cfe23962bf04bea0339d15dd752b41d48d99c))

## [0.10.0](https://github.com/ashtonian/pkg/compare/httpx/v0.9.0...httpx/v0.10.0) (2026-12-24)


### ⚠ BREAKING CHANGES

* **httpx:** the cache keeps responses apart by every request header whose name has a credential word, not only Authorization and Cookie. Requests with such a header start cold once, and one whose value changes on every request, such as X-Signature, never gets a hit. A cache hit no longer carries the stored Set-Cookie; pass WithSetCookieReplay to WithCache or NewCacheTransport for an origin whose cookies are the same for every caller.
* **httpx:** RegisterCodec, GetCodec, HasCodec, RegisteredCodecs, RegisterCompressor, GetCompressor, HasCompressor, RegisteredEncodings, WithBrotliLevel and DefaultBufferPool are removed. Replace a codec registration or a blank import of a codec module with WithResponseCodecs(codec, ...) on the typed helper calls that decode it; without the option a call accepts JSON and XML only. Replace a compressor registration or a blank import of compress/brotli with WithCompressor(encoding, compressor) on each transport, for example WithCompressor(EncodingBrotli, brotli.New()). Replace WithBrotliLevel(level) with WithCompressor(EncodingBrotli, brotli.NewWithLevel(level)). Replace DefaultBufferPool() with a pool from NewBufferPool, given to each transport that should share it with WithCompressionPool. Take the releases of codec/msgpack, codec/proto and compress/brotli that follow this one together with it: earlier ones call the removed registration functions and do not build against this httpx. ErrNoCodec's message is now "httpx: no codec for content type".
* **httpx:** Chain, TransportFunc, NewChain, the With…T layer functions (WithCompressionT, WithCircuitBreakerT, WithLimiterT, WithRateLimitT, WithRetryT, WithHedgingT, WithCacheT, WithTokenAuthT, WithAuthT, WithMetricsT, WithLoggingT) and the presets DefaultChain, ResilientChain and APIClientChain are removed. Replace NewChain(...).Build(base) with the New…Transport constructors nested innermost first, each With…T(args) becoming New…Transport(base, args). Replace Chain.Client(base, timeout) with NewClient and the layers' options, or with NewClient(WithTransport(stack), WithTimeout(timeout)) for an order of your own. Replace BuildWithLifecycle and ClientWithLifecycle with NewClient(WithLifecycle(l), ...), and close a cache built with NewCacheTransport yourself. DefaultChain() is NewClient(WithCompression(), WithCircuitBreaker(), WithRetry(WithMaxAttempts(3))). ResilientChain() is NewClient(WithCompression(), WithCircuitBreaker(WithFailureThreshold(3), WithOpenTimeout(time.Minute)), WithLimiter(50), WithRetry(WithMaxAttempts(5), WithBackoff(100*time.Millisecond, 30*time.Second, 2)), WithCache(nil, WithStaleIfError(10*time.Minute))). APIClientChain() is NewClient(WithCompression(), WithRetry(WithMaxAttempts(3)), WithCache(nil)).
* **httpx:** MetricsHook gains OnRetryBudgetExhausted and OnHedgeBudgetExhausted, for a retry or a hedge the budget did not allow. A hook that embeds BaseMetricsHook needs no change.
* **httpx:** MetricsHook.OnRetry takes the cause, as OnRetry(req, attempt, cause, err), and the interface gains OnCircuitStateChange, OnLimiterBlocked, OnRateLimited, OnHedge and OnHedgeWon; embed BaseMetricsHook for no-ops. RetryCauseHook is removed. WithOnStateChange is replaced by WithCircuitHook, and WithOnBlocked by WithLimiterHook.
* **httpx:** NewRefreshableBearerTokenProvider, the BearerTokenProvider.RefreshFunc field and BearerTokenProvider's Refresh and SetToken methods are removed. For a token that expires or rotates, build a source with NewTokenSource and bind it with WithTokenAuth, WithTokenAuthT or NewTokenTransport.
* **httpx:** Post, Put, Patch and Query send url.Values as a form and return ErrInvalidConfig for a []byte. Send bytes with NewBody and their media type, and encoded JSON as json.RawMessage. Post, Put and Patch send no body for a nil pointer. JSON.Encode a value whose old encoding you need.
* **httpx:** a typed helper returns ErrNoCodec for a 2xx that has a body and no Content-Type. Use client.Do and DecodeResponse for an endpoint that sends none.
* **httpx:** Get, Query, Post, Put, Patch, Do and Delete return a *StatusError for a status outside 2xx. Name the statuses you handle yourself with WithAcceptedStatus, test for *StatusError, or use client.Do. A problem document is wrapped by the *StatusError, so reach it with errors.As, not a type assertion. The helpers close every body: after ErrResponseTooLarge resp.Body holds the first WithMaxResponseBytes bytes, not the whole body, so stream with client.Do.
* **httpx:** a NewStandard request fails with ErrAttemptTimeout when an attempt takes more than 9 seconds to send its body and receive the response headers, a POST that is sent only once included. A longer WithTimeout doesn't lengthen the attempts. For a slower endpoint or a large upload, pass  WithRetry(WithAttemptTimeout(d)) with a WithTimeout that holds every attempt, or WithAttemptTimeout(0) for no such bound.

### Features

* **httpx:** a bearer token provider holds one fixed token ([#729](https://github.com/ashtonian/pkg/issues/729)) ([1a3f929](https://github.com/ashtonian/pkg/commit/1a3f92943a2baf2c8715710b7a4ebd08c27109f1))
* **httpx:** codecs and compressors are passed where they are used; the registries are removed ([#737](https://github.com/ashtonian/pkg/issues/737)) ([2db536c](https://github.com/ashtonian/pkg/commit/2db536cdde75e3f39939528712115144f12b4423)), refs [#691](https://github.com/ashtonian/pkg/issues/691)
* **httpx:** concurrent requests for one cache key share one origin request ([#736](https://github.com/ashtonian/pkg/issues/736)) ([958b04d](https://github.com/ashtonian/pkg/commit/958b04db39ba6e41e156ca8807018d8365fc53d9))
* **httpx:** constructors and NewClient build every client; Chain is removed ([#735](https://github.com/ashtonian/pkg/issues/735)) ([7671a25](https://github.com/ashtonian/pkg/commit/7671a2528c5ee94fc24b13bb92976b9d9c19f1d5)), refs [#689](https://github.com/ashtonian/pkg/issues/689)
* **httpx:** NewStandard retries a server that never answers ([#727](https://github.com/ashtonian/pkg/issues/727)) ([b3b9acf](https://github.com/ashtonian/pkg/commit/b3b9acf111f4a627cb677427bf1786a7f05a46dd))
* **httpx:** one metrics hook for every layer, a slog logging hook and a retry budget ([#734](https://github.com/ashtonian/pkg/issues/734)) ([adbf321](https://github.com/ashtonian/pkg/commit/adbf321b3e9ba5551a4fb262b1bb7060df582111)), refs [#693](https://github.com/ashtonian/pkg/issues/693) [#692](https://github.com/ashtonian/pkg/issues/692)
* **httpx:** redact logged credentials by the words of their names ([#721](https://github.com/ashtonian/pkg/issues/721)) ([ad7baa7](https://github.com/ashtonian/pkg/commit/ad7baa7711cecdf35b84f55f2795651097453119))
* **httpx:** ResendCount numbers a request's retries and hedges ([#739](https://github.com/ashtonian/pkg/issues/739)) ([2bc91ce](https://github.com/ashtonian/pkg/commit/2bc91ce0b0e9020cf49ea6d43317f6c97a38b9d2)), refs [#692](https://github.com/ashtonian/pkg/issues/692) [#691](https://github.com/ashtonian/pkg/issues/691)
* **httpx:** retry every network timeout and bound each attempt ([#724](https://github.com/ashtonian/pkg/issues/724)) ([7a96ea3](https://github.com/ashtonian/pkg/commit/7a96ea3504f66b2f6a5edd372fe27996ff30d396))
* **httpx:** the cache keeps the Vary variants of a URL side by side ([#738](https://github.com/ashtonian/pkg/issues/738)) ([b4c81ea](https://github.com/ashtonian/pkg/commit/b4c81eaa76d19824a4ef04eba2a2444931f4acac))
* **httpx:** typed helpers report a failed status, close the body, send forms and refuse a bare []byte ([#726](https://github.com/ashtonian/pkg/issues/726)) ([93db71b](https://github.com/ashtonian/pkg/commit/93db71b123d5cd9ecaf7a9c34b49d21b30d67d7b)), refs [#684](https://github.com/ashtonian/pkg/issues/684) [#682](https://github.com/ashtonian/pkg/issues/682) [#683](https://github.com/ashtonian/pkg/issues/683)


### Bug Fixes

* **httpx:** the cache separates every credential and keeps Set-Cookie to its caller ([#733](https://github.com/ashtonian/pkg/issues/733)) ([6291133](https://github.com/ashtonian/pkg/commit/62911334c1c7865e378fa9b98f034577c5450cba))
* **httpx:** treat Retry-After as a floor and jitter it upward ([#724](https://github.com/ashtonian/pkg/issues/724)) ([7a96ea3](https://github.com/ashtonian/pkg/commit/7a96ea3504f66b2f6a5edd372fe27996ff30d396))

## [0.9.0](https://github.com/ashtonian/pkg/compare/httpx/v0.8.0...httpx/v0.9.0) (2026-12-21)


### ⚠ BREAKING CHANGES

* CompressionTransport.Pool and CompressionTransport.Encodings are no longer exported. Pass WithCompressionPool and WithEncodings to NewCompressionTransport instead of assigning the fields.

### Features

* audit every module's READMEs, guides and examples against the code, and fix what it found ([#651](https://github.com/ashtonian/pkg/issues/651)) ([9fd2f17](https://github.com/ashtonian/pkg/commit/9fd2f171fc4eebfa0e588dae62c2de0a365ea741))

## [0.8.0](https://github.com/ashtonian/pkg/compare/httpx/v0.7.1...httpx/v0.8.0) (2026-12-16)


### Features

* **httpx:** support HTTP QUERY with opt-in response caching ([#601](https://github.com/ashtonian/pkg/issues/601)) ([3ccaeec](https://github.com/ashtonian/pkg/commit/3ccaeec5e1340a0a1c795150cec9af3392263e91)), refs [#593](https://github.com/ashtonian/pkg/issues/593)

## [0.7.1](https://github.com/ashtonian/pkg/compare/httpx/v0.7.0...httpx/v0.7.1) (2026-12-14)


### Bug Fixes

* **quarry:** land the review's defect fixes: transactions, HTTP, clients and request bounds ([#590](https://github.com/ashtonian/pkg/issues/590)) ([6d6da26](https://github.com/ashtonian/pkg/commit/6d6da2661f2dc5233f91c686f685cac4ae269523))

## [0.7.0](https://github.com/ashtonian/pkg/compare/httpx/v0.6.1...httpx/v0.7.0) (2026-12-14)


### Features

* **httpx:** declare one request safe to replay with WithReplaySafe ([#580](https://github.com/ashtonian/pkg/issues/580)) ([c0dc2fe](https://github.com/ashtonian/pkg/commit/c0dc2fe0cac90e503ccc67b80bbef0903f2439b5))

## [0.6.1](https://github.com/ashtonian/pkg/compare/httpx/v0.6.0...httpx/v0.6.1) (2026-12-02)


### Bug Fixes

* adopt the pinned Go lint release and apply its statement rules ([#482](https://github.com/ashtonian/pkg/issues/482)) ([40358e5](https://github.com/ashtonian/pkg/commit/40358e57f80defa57627d77fa05a102fe56d6a42))

## [0.6.0](https://github.com/ashtonian/pkg/compare/httpx/v0.5.0...httpx/v0.6.0) (2026-11-28)


### ⚠ BREAKING CHANGES

* **httpx:** Repeated layer options apply in call order. Callers that depended on replacement should remove the earlier options or override the specific setting. Positional arguments still use the last value provided.

### Bug Fixes

* **httpx:** preserve independent options across repeated layer configuration ([#372](https://github.com/ashtonian/pkg/issues/372)) ([2b9c558](https://github.com/ashtonian/pkg/commit/2b9c558e0f50e362c49d30e2a4ddee42a1636637))

## [0.5.0](https://github.com/ashtonian/pkg/compare/httpx/v0.4.0...httpx/v0.5.0) (2026-11-23)


### ⚠ BREAKING CHANGES

* **httpx:** A pointer T is no longer allocated before decoding. Get[*Item] on a JSON null returns nil, and a custom codec now receives a **Item. httpx/codec/proto accepts **pb.Message from this release on, so upgrade it together with httpx. A malformed Content-Type is ErrNoCodec on the success path rather than being decoded by the media type before its first semicolon.

### Features

* **httpx:** per-call codec negotiation, hedging trained on hedged requests, cache Lifecycle, MessagePack number fidelity ([#355](https://github.com/ashtonian/pkg/issues/355)) ([4e3cf4a](https://github.com/ashtonian/pkg/commit/4e3cf4aa8d5eb6a3082ccb3164ffbde1d7838b6a)), refs [#342](https://github.com/ashtonian/pkg/issues/342) [#232](https://github.com/ashtonian/pkg/issues/232) [#343](https://github.com/ashtonian/pkg/issues/343) [#341](https://github.com/ashtonian/pkg/issues/341) [#344](https://github.com/ashtonian/pkg/issues/344) [#334](https://github.com/ashtonian/pkg/issues/334) [#333](https://github.com/ashtonian/pkg/issues/333) [#332](https://github.com/ashtonian/pkg/issues/332) [#336](https://github.com/ashtonian/pkg/issues/336) [#337](https://github.com/ashtonian/pkg/issues/337) [#338](https://github.com/ashtonian/pkg/issues/338) [#339](https://github.com/ashtonian/pkg/issues/339) [#340](https://github.com/ashtonian/pkg/issues/340)

## [0.4.0](https://github.com/ashtonian/pkg/compare/httpx/v0.3.0...httpx/v0.4.0) (2026-11-06)

### Features

- `WithDeferredAcquisition` lets a token source wait for a 401 before acquiring its first token, preserving eager acquisition by default.
- `TokenBinding.InitialAuth` supports origin-bound authentication while the token is empty. Bearer replay omits the initial provider's credentials. See [#119](https://github.com/ashtonian/pkg/pull/119); published consumer adoption remains tracked in [#58](https://github.com/ashtonian/pkg/issues/58).

## [0.3.0](https://github.com/ashtonian/pkg/compare/httpx/v0.2.0...httpx/v0.3.0) (2026-11-06)

### Breaking changes

* `CacheStore` methods accept context and return errors. `BaseOption` is opaque; use `WithTransportSettings` for supported transport customization.

### Features

* Add dial-time egress policy with explicit trusted-prefix exceptions and proxy-bypass protection.
* Add context-aware token acquisition, shared cancellable refresh and one origin-bound replay of a replayable request after 401. The optional OAuth2 module is released separately.
* Preserve cancellation, invalidation ordering and acknowledged HTTP delivery with persistent cache errors and bounded failure observations.
* Decode bounded RFC 9457 problem details and raw extensions, with opt-in typed request errors.
* Apply a fail-closed URL logging policy to private paths, URL-valued headers and wrapped errors without changing live requests or caller errors ([#114](https://github.com/ashtonian/pkg/pull/114)).

## [0.2.0](https://github.com/ashtonian/pkg/compare/httpx/v0.1.0...httpx/v0.2.0) (2026-10-24)


### Features

* **httpx:** expose bounded response cleanup observations ([a044233](https://github.com/ashtonian/pkg/commit/a04423332e0519a27e33c3269dc17a398a3f2b94)), closes [#69](https://github.com/ashtonian/pkg/issues/69)

## 0.1.0 (2026-10-15)


### Features

* **httpx:** promote hardened HTTP client and optional modules ([#14](https://github.com/ashtonian/pkg/issues/14)) ([1e95674](https://github.com/ashtonian/pkg/commit/1e95674d053b6904ba1459f07e44815028da0d9f))


### Bug Fixes

* **httpx:** center standard-client transport composition ([#17](https://github.com/ashtonian/pkg/issues/17)) ([931941d](https://github.com/ashtonian/pkg/commit/931941d8f59592e0b011a8d931401102cb141b6d))
* **httpx:** preserve cache cancellation and correct capability claims ([#19](https://github.com/ashtonian/pkg/issues/19)) ([fdfe4d0](https://github.com/ashtonian/pkg/commit/fdfe4d0d54cced179d6de3fe67966def8192b9e9))
