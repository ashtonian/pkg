package httpx

import (
	"errors"
	"fmt"
	"net/http"
)

// TokenBinding authorizes a token source for one URL origin and authority.
type TokenBinding struct {
	URL    string
	Source TokenSource
	// InitialAuth applies only when Source.Token returns an empty token without
	// error. It is optional and is never applied to a bearer replay.
	InitialAuth AuthProvider
}

// TokenTransport attaches bearer credentials and replays one rejected request
// after a 401. Only replayable bodies are eligible; unlike retries of ambiguous
// failures, an explicit 401 permits replay of any method. Sources are borrowed.
type TokenTransport struct {
	base     http.RoundTripper
	bindings map[Origin]TokenBinding
}

// NewTokenTransport binds each source to a distinct HTTP(S) origin.
func NewTokenTransport(base http.RoundTripper, bindings ...TokenBinding) (*TokenTransport, error) {
	if base == nil || len(bindings) == 0 {
		err := invalidConfig("token auth: base and bindings are required")
		return nil, err
	}
	t := &TokenTransport{base: base, bindings: make(map[Origin]TokenBinding, len(bindings))}
	for _, binding := range bindings {
		origin, err := ParseOrigin(binding.URL)
		if err != nil {
			err = invalidConfig("token auth: %v", err)
			return nil, err
		}
		if binding.Source == nil {
			err = invalidConfig("token auth: source is nil")
			return nil, err
		}
		_, exists := t.bindings[origin]
		if exists {
			err = invalidConfig("token auth: duplicate origin %s", origin)
			return nil, err
		}
		t.bindings[origin] = binding
	}
	return t, nil
}

func (t *TokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	origin := OriginOf(req.URL)
	binding, bound := t.bindings[origin]
	matched := !bound || requestAuthorityOrigin(req) != origin
	if matched {
		roundTrip, err := t.base.RoundTrip(req)
		return roundTrip, err
	}
	token, _, err := binding.Source.Token(req.Context())
	if err != nil {
		closeRequestBody(req)
		err = &tokenRefreshError{cause: err}
		return nil, err
	}
	clone := cloneRequest(req)
	if token != "" {
		clone.Header.Set("Authorization", "Bearer "+token)
	} else if binding.InitialAuth != nil {
		addAuthErr := binding.InitialAuth.AddAuth(clone)
		if addAuthErr != nil {
			closeRequestBody(req)
			err = &tokenRefreshError{cause: addAuthErr}
			return nil, err
		}
	}
	resp, err := t.base.RoundTrip(clone)
	if err != nil || resp.StatusCode != http.StatusUnauthorized || (req.Body != nil && req.Body != http.NoBody && req.GetBody == nil) {
		return resp, err
	}
	// The rejected response cannot answer the replay. Close without draining an
	// untrusted 401 body; cleanup failure does not change authentication outcome.
	DrainAndClose(req.Context(), resp.Body, 0)
	token, _, err = binding.Source.Refresh(req.Context(), token)
	if err == nil && token == "" {
		err = errors.New("empty access token")
	}
	if err != nil {
		err = &tokenRefreshError{cause: err}
		return nil, err
	}
	replay := cloneRequest(req)
	if req.Body != nil && req.Body != http.NoBody {
		body, err := req.GetBody()
		if err != nil {
			err = fmt.Errorf("httpx: token replay body: %w", err)
			return nil, err
		}
		replay.Body = body
	}
	replay.Header.Set("Authorization", "Bearer "+token)
	roundTrip, roundTripErr := t.base.RoundTrip(replay)
	return roundTrip, roundTripErr
}

func (t *TokenTransport) CloseIdleConnections()     { closeIdleConnections(t.base) }
func (t *TokenTransport) Unwrap() http.RoundTripper { return t.base }

// WithTokenAuth attaches credentials before cache lookup and replays a 401 once.
func WithTokenAuth(originURL string, src TokenSource) Option {
	option := func(cfg *clientConfig) {
		cfg.tokenBindings = append(cfg.tokenBindings, TokenBinding{URL: originURL, Source: src})
	}
	return option
}

// WithTokenAuthT adds token authentication to a custom chain. Place it outside
// caching so the replay uses the new token's identity partition.
func WithTokenAuthT(bindings ...TokenBinding) TransportFunc {
	transportFunc := func(base http.RoundTripper) (http.RoundTripper, error) {
		transportFunc, err := asRoundTripper(NewTokenTransport(base, bindings...))
		return transportFunc, err
	}
	return transportFunc
}
