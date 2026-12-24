package httpx

import (
	"encoding/base64"
	"fmt"
	"net/http"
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
	if isNil(base) {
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

// BearerTokenProvider adds a fixed Bearer token to requests. A token that
// expires belongs in [NewTokenSource] with [WithTokenAuth], which refreshes
// it before expiry and after a 401.
type BearerTokenProvider struct {
	token string
}

// NewBearerTokenProvider creates a bearer token provider for a token that
// does not change.
func NewBearerTokenProvider(token string) *BearerTokenProvider {
	bearerTokenProvider := &BearerTokenProvider{token: token}
	return bearerTokenProvider
}

// AddAuth implements AuthProvider.
func (p *BearerTokenProvider) AddAuth(req *http.Request) error {
	req.Header.Set("Authorization", "Bearer "+p.token)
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
// request without synchronization: set them before the provider is in use, and
// Header before NewClient, whose cache keeps callers apart by that header.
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
	req.Header.Set(p.headerName(), p.Key)
	return nil
}

func (p *APIKeyProvider) headerName() string {
	if p.Header == "" {
		return "X-API-Key"
	}
	return p.Header
}

// apiKeyHeaders returns the headers in which provider sends API keys, those of
// a chain's providers included. A FuncAuthProvider or an application's own
// provider does not say which headers it sets.
func apiKeyHeaders(provider AuthProvider) []string {
	var names []string
	switch p := provider.(type) {
	case *APIKeyProvider:
		names = append(names, p.headerName())
	case *ChainAuthProvider:
		for _, inner := range p.Providers {
			names = append(names, apiKeyHeaders(inner)...)
		}
	}
	return names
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
