package httpx

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"sync"
)

// AuthTransport adds credentials to requests whose origin has a bound
// provider. The connection destination and effective Host authority must
// both match the binding before that provider runs, including on redirect
// hops followed by http.Client. Caller-supplied headers are passed through;
// this transport does not remove credentials already present on a request.
type AuthTransport struct {
	base      http.RoundTripper
	providers map[Origin]AuthProvider
}

// AuthBinding binds a provider to the origin of URL (its scheme, host and
// port; any path is ignored).
type AuthBinding struct {
	URL      string
	Provider AuthProvider
}

// NewAuthTransport creates a transport that applies each binding's provider
// only to requests for that binding's origin. At least one binding is
// required; origins must be distinct.
func NewAuthTransport(base http.RoundTripper, bindings ...AuthBinding) (*AuthTransport, error) {
	if base == nil {
		err := invalidConfig("auth: base transport is nil")
		return nil, err
	}
	if len(bindings) == 0 {
		err := invalidConfig("auth: at least one origin binding is required")
		return nil, err
	}
	providers := make(map[Origin]AuthProvider, len(bindings))
	for _, b := range bindings {
		if b.Provider == nil {
			err := invalidConfig("auth: provider is nil")
			return nil, err
		}
		o, err := ParseOrigin(b.URL)
		if err != nil {
			err = invalidConfig("auth: %v", err)
			return nil, err
		}
		_, dup := providers[o]
		if dup {
			err = invalidConfig("auth: origin %s is bound twice", o)
			return nil, err
		}
		providers[o] = b.Provider
	}
	authTransport := &AuthTransport{base: base, providers: providers}
	return authTransport, nil
}

// RoundTrip implements http.RoundTripper.
func (t *AuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	o := OriginOf(req.URL)
	p, ok := t.providers[o]
	matched := !ok || requestAuthorityOrigin(req) != o
	if matched {
		roundTrip, err := t.base.RoundTrip(req)
		return roundTrip, err
	}

	clone := cloneRequest(req)
	err := p.AddAuth(clone)
	if err != nil {
		closeRequestBody(req)
		err = fmt.Errorf("httpx: auth for %s: %w", o, err)
		return nil, err
	}
	roundTrip, err := t.base.RoundTrip(clone)
	return roundTrip, err
}

// requestAuthorityOrigin accounts for virtual-host routing: URL.Host is the
// connection destination, while Request.Host is the authority sent to it.
// Both must match the binding before a provider's credentials are applied.
func requestAuthorityOrigin(req *http.Request) Origin {
	if req.URL == nil {
		return Origin{}
	}
	u := *req.URL
	if req.Host != "" {
		u.Host = req.Host
	}
	authorityOrigin := OriginOf(&u)
	return authorityOrigin
}

// BearerTokenProvider adds a Bearer token to requests. SetToken and Refresh
// may run beside requests; RefreshFunc is read without synchronization, so
// set it before the provider is in use.
type BearerTokenProvider struct {
	mu    sync.RWMutex
	token string
	// RefreshFunc is the callback Refresh calls for a new token; nil makes
	// Refresh do nothing.
	RefreshFunc func() (string, error)
}

// NewBearerTokenProvider creates a new bearer token provider.
func NewBearerTokenProvider(token string) *BearerTokenProvider {
	bearerTokenProvider := &BearerTokenProvider{token: token}
	return bearerTokenProvider
}

// NewRefreshableBearerTokenProvider creates a bearer token provider with a
// refresh callback. The application must call Refresh to invoke it, or
// SetToken to replace the token directly. Requests and HTTP 401 responses
// do not trigger either operation automatically.
func NewRefreshableBearerTokenProvider(token string, refresh func() (string, error)) *BearerTokenProvider {
	refreshableBearerTokenProvider := &BearerTokenProvider{
		token:       token,
		RefreshFunc: refresh,
	}
	return refreshableBearerTokenProvider
}

// AddAuth implements AuthProvider.
func (p *BearerTokenProvider) AddAuth(req *http.Request) error {
	p.mu.RLock()
	token := p.token
	p.mu.RUnlock()

	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

// SetToken updates the token.
func (p *BearerTokenProvider) SetToken(token string) {
	p.mu.Lock()
	p.token = token
	p.mu.Unlock()
}

// Refresh calls the refresh function and updates the token.
func (p *BearerTokenProvider) Refresh() error {
	if p.RefreshFunc == nil {
		return nil
	}

	token, err := p.RefreshFunc()
	if err != nil {
		return err
	}

	p.SetToken(token)
	return nil
}

// BasicAuthProvider adds HTTP Basic authentication. AddAuth reads the fields
// on every request without synchronization: set them before the provider is
// in use.
type BasicAuthProvider struct {
	Username string
	Password string
}

// NewBasicAuthProvider creates a new basic auth provider.
func NewBasicAuthProvider(username, password string) *BasicAuthProvider {
	basicAuthProvider := &BasicAuthProvider{
		Username: username,
		Password: password,
	}
	return basicAuthProvider
}

// AddAuth implements AuthProvider.
func (p *BasicAuthProvider) AddAuth(req *http.Request) error {
	auth := p.Username + ":" + p.Password
	encoded := base64.StdEncoding.EncodeToString([]byte(auth))
	req.Header.Set("Authorization", "Basic "+encoded)
	return nil
}

// APIKeyProvider adds an API key header. AddAuth reads the fields on every
// request without synchronization: set them before the provider is in use.
type APIKeyProvider struct {
	Key    string
	Header string // Default: "X-API-Key"
}

// NewAPIKeyProvider creates a new API key provider.
func NewAPIKeyProvider(key string) *APIKeyProvider {
	apiKeyProvider := &APIKeyProvider{
		Key:    key,
		Header: "X-API-Key",
	}
	return apiKeyProvider
}

// NewAPIKeyProviderWithHeader creates an API key provider with a custom header.
func NewAPIKeyProviderWithHeader(key, header string) *APIKeyProvider {
	apiKeyProviderWithHeader := &APIKeyProvider{
		Key:    key,
		Header: header,
	}
	return apiKeyProviderWithHeader
}

// AddAuth implements AuthProvider.
func (p *APIKeyProvider) AddAuth(req *http.Request) error {
	header := p.Header
	if header == "" {
		header = "X-API-Key"
	}
	req.Header.Set(header, p.Key)
	return nil
}

// QueryParamAuthProvider adds authentication as a query parameter. AddAuth
// reads the fields on every request without synchronization: set them before
// the provider is in use.
type QueryParamAuthProvider struct {
	Key   string // Query parameter name
	Value string // Query parameter value
}

// NewQueryParamAuthProvider creates a new query parameter auth provider.
func NewQueryParamAuthProvider(key, value string) *QueryParamAuthProvider {
	queryParamAuthProvider := &QueryParamAuthProvider{
		Key:   key,
		Value: value,
	}
	return queryParamAuthProvider
}

// AddAuth implements AuthProvider.
func (p *QueryParamAuthProvider) AddAuth(req *http.Request) error {
	q := req.URL.Query()
	q.Set(p.Key, p.Value)
	req.URL.RawQuery = q.Encode()
	return nil
}

// ChainAuthProvider applies each provider in Providers, in order, stopping
// at the first error. AddAuth reads Providers on every request without
// synchronization: set it before the provider is in use.
type ChainAuthProvider struct {
	Providers []AuthProvider
}

// NewChainAuthProvider creates a new chain of auth providers.
func NewChainAuthProvider(providers ...AuthProvider) *ChainAuthProvider {
	chainAuthProvider := &ChainAuthProvider{Providers: providers}
	return chainAuthProvider
}

// AddAuth implements AuthProvider by calling all providers in order.
func (p *ChainAuthProvider) AddAuth(req *http.Request) error {
	for _, provider := range p.Providers {
		err := provider.AddAuth(req)
		if err != nil {
			return err
		}
	}
	return nil
}

// FuncAuthProvider wraps a function as an AuthProvider.
type FuncAuthProvider func(*http.Request) error

// AddAuth implements AuthProvider.
func (f FuncAuthProvider) AddAuth(req *http.Request) error {
	err := f(req)
	return err
}

// CloseIdleConnections forwards to the wrapped transport.
func (t *AuthTransport) CloseIdleConnections() { closeIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *AuthTransport) Unwrap() http.RoundTripper { return t.base }
