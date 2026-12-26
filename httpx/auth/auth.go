// Package auth adds a credential to the requests bound for one origin.
//
// [New] wraps a transport with [Binding]s, each a [Provider] and the origin it
// may reach. The connection's destination and the Host authority must both
// match the binding before its provider runs, redirect hops included.
// [NewBearer], [NewBasic], [NewAPIKey] and [QueryParam] are the providers for
// fixed credentials, and [Chain] runs several.
//
// [NewTokenSource] holds a bearer token that expires and serializes its
// refresh. [NewTokenTransport] binds sources to origins the same way,
// refreshes on expiry or rejection, and replays a request once after a 401
// when its body can be replayed. Requests waiting on a refresh cancel
// independently. A transport borrows its source: whoever made the source
// closes it.
package auth

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/origin"
)

// Transport adds credentials to requests whose origin has a bound
// provider. The connection destination and effective Host authority must
// both match the binding before that provider runs, including on redirect
// hops followed by http.Client. Caller-supplied headers are passed through;
// this transport does not remove credentials already present on a request.
type Transport struct {
	base      http.RoundTripper
	providers map[origin.Origin]Provider
}

// Binding binds a provider to the origin of URL (its scheme, host and
// port; any path is ignored).
type Binding struct {
	URL      string
	Provider Provider
}

// New creates a transport that applies each binding's provider
// only to requests for that binding's origin. At least one binding is
// required; origins must be distinct.
func New(base http.RoundTripper, bindings ...Binding) (*Transport, error) {
	if cfgerr.IsNil(base) {
		err := cfgerr.Invalid("auth: base transport is nil")
		return nil, err
	}
	if len(bindings) == 0 {
		err := cfgerr.Invalid("auth: at least one origin binding is required")
		return nil, err
	}
	providers := make(map[origin.Origin]Provider, len(bindings))
	for _, b := range bindings {
		if b.Provider == nil {
			err := cfgerr.Invalid("auth: provider is nil")
			return nil, err
		}
		o, err := origin.Parse(b.URL)
		if err != nil {
			err = cfgerr.Invalid("auth: %v", err)
			return nil, err
		}
		_, dup := providers[o]
		if dup {
			err = cfgerr.Invalid("auth: origin %s is bound twice", o)
			return nil, err
		}
		providers[o] = b.Provider
	}
	authTransport := &Transport{base: base, providers: providers}
	return authTransport, nil
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	o := origin.Of(req.URL)
	p, ok := t.providers[o]
	matched := !ok || origin.OfRequest(req) != o
	if matched {
		roundTrip, err := t.base.RoundTrip(req)
		return roundTrip, err
	}

	clone := httpbody.CloneRequest(req)
	err := p.AddAuth(clone)
	if err != nil {
		httpbody.CloseRequestBody(req)
		err = fmt.Errorf("httpx: auth for %s: %w", o, err)
		return nil, err
	}
	roundTrip, err := t.base.RoundTrip(clone)
	return roundTrip, err
}

// Bearer adds a fixed Bearer token to requests. A token that
// expires belongs in [NewTokenSource] with a [TokenTransport], which refreshes
// it before expiry and after a 401.
type Bearer struct {
	token string
}

// NewBearer creates a bearer token provider for a token that
// does not change.
func NewBearer(token string) *Bearer {
	bearerTokenProvider := &Bearer{token: token}
	return bearerTokenProvider
}

// AddAuth implements Provider.
func (p *Bearer) AddAuth(req *http.Request) error {
	req.Header.Set("Authorization", "Bearer "+p.token)
	return nil
}

// Basic adds HTTP Basic authentication. AddAuth reads the fields
// on every request without synchronization: set them before the provider is
// in use.
type Basic struct {
	Username string
	Password string
}

// NewBasic creates a new basic auth provider.
func NewBasic(username, password string) *Basic {
	basicAuthProvider := &Basic{
		Username: username,
		Password: password,
	}
	return basicAuthProvider
}

// AddAuth implements Provider.
func (p *Basic) AddAuth(req *http.Request) error {
	auth := p.Username + ":" + p.Password
	encoded := base64.StdEncoding.EncodeToString([]byte(auth))
	req.Header.Set("Authorization", "Basic "+encoded)
	return nil
}

// APIKey adds an API key header. AddAuth reads the fields on every
// request without synchronization: set them before the provider is in use, and
// Header before httpx.NewClient, whose cache keeps callers apart by that header.
type APIKey struct {
	Key    string
	Header string // Default: "X-API-Key"
}

// NewAPIKey creates a new API key provider.
func NewAPIKey(key string) *APIKey {
	apiKeyProvider := &APIKey{
		Key:    key,
		Header: "X-API-Key",
	}
	return apiKeyProvider
}

// NewAPIKeyWithHeader creates an API key provider with a custom header.
func NewAPIKeyWithHeader(key, header string) *APIKey {
	apiKeyProviderWithHeader := &APIKey{
		Key:    key,
		Header: header,
	}
	return apiKeyProviderWithHeader
}

// AddAuth implements Provider.
func (p *APIKey) AddAuth(req *http.Request) error {
	req.Header.Set(p.headerName(), p.Key)
	return nil
}

func (p *APIKey) headerName() string {
	if p.Header == "" {
		return "X-API-Key"
	}
	return p.Header
}

// APIKeyHeaders returns the headers in which provider sends API keys, those of
// a chain's providers included. A ProviderFunc or an application's own
// provider does not say which headers it sets.
func APIKeyHeaders(provider Provider) []string {
	var names []string
	switch p := provider.(type) {
	case *APIKey:
		names = append(names, p.headerName())
	case *Chain:
		for _, inner := range p.Providers {
			names = append(names, APIKeyHeaders(inner)...)
		}
	}
	return names
}

// QueryParam adds authentication as a query parameter, at the end of the
// request's query. It replaces any parameter of the same name and leaves the
// others as the caller wrote them, in order and escaping. AddAuth
// reads the fields on every request without synchronization: set them before
// the provider is in use.
type QueryParam struct {
	Key   string // Query parameter name
	Value string // Query parameter value
}

// NewQueryParam creates a new query parameter auth provider.
func NewQueryParam(key, value string) *QueryParam {
	queryParamAuthProvider := &QueryParam{
		Key:   key,
		Value: value,
	}
	return queryParamAuthProvider
}

// AddAuth implements Provider.
func (p *QueryParam) AddAuth(req *http.Request) error {
	var query strings.Builder
	if req.URL.RawQuery != "" {
		for pair := range strings.SplitSeq(req.URL.RawQuery, "&") {
			if p.names(pair) {
				continue
			}
			query.WriteString(pair)
			query.WriteByte('&')
		}
	}
	query.WriteString(url.QueryEscape(p.Key))
	query.WriteByte('=')
	query.WriteString(url.QueryEscape(p.Value))
	req.URL.RawQuery = query.String()
	return nil
}

// names reports whether pair, as a query spells it, is for p's parameter. A
// name that does not unescape is another parameter's.
func (p *QueryParam) names(pair string) bool {
	escapedName, _, _ := strings.Cut(pair, "=")
	name, err := url.QueryUnescape(escapedName)
	same := err == nil && name == p.Key
	return same
}

// Chain applies each provider in Providers, in order, stopping
// at the first error. AddAuth reads Providers on every request without
// synchronization: set it before the provider is in use.
type Chain struct {
	Providers []Provider
}

// NewChain creates a new chain of auth providers.
func NewChain(providers ...Provider) *Chain {
	chainAuthProvider := &Chain{Providers: providers}
	return chainAuthProvider
}

// AddAuth implements Provider by calling all providers in order.
func (p *Chain) AddAuth(req *http.Request) error {
	for _, provider := range p.Providers {
		err := provider.AddAuth(req)
		if err != nil {
			return err
		}
	}
	return nil
}

// ProviderFunc wraps a function as an Provider.
type ProviderFunc func(*http.Request) error

// AddAuth implements Provider.
func (f ProviderFunc) AddAuth(req *http.Request) error {
	err := f(req)
	return err
}

// CloseIdleConnections forwards to the wrapped transport.
func (t *Transport) CloseIdleConnections() { httpbody.CloseIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *Transport) Unwrap() http.RoundTripper { return t.base }

// Provider adds authentication to requests.
type Provider interface {
	AddAuth(req *http.Request) error
}
