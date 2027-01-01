// Package auth adds a credential to the requests bound for one origin.
//
// [New] wraps a transport with [Binding]s, each a [Provider] and the origin it
// may reach. The connection's destination and the Host authority must both
// match the binding before its provider runs, redirect hops included.
// [NewBearer], [NewBasic], [NewAPIKey] and [NewQueryParam] build the providers
// for fixed credentials, and [NewChain] runs several. None changes once built,
// so requests share one safely; a [ProviderFunc] reads a credential that
// changes, on each request.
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
	"slices"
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
		o, err := origin.Parse(b.URL)
		if err != nil {
			err = cfgerr.Invalid("auth: %v", err)
			return nil, err
		}
		err = checkProvider(b.Provider)
		if err != nil {
			err = fmt.Errorf("%w, for origin %s", err, o)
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

// checkProvider refuses a provider that could only fail or misplace its
// credential on a request.
func checkProvider(provider Provider) error {
	if cfgerr.IsNil(provider) {
		err := cfgerr.Invalid("auth: provider is nil")
		return err
	}
	switch p := provider.(type) {
	case *QueryParam:
		if p.key == "" {
			err := cfgerr.Invalid("auth: NewQueryParam requires a parameter name")
			return err
		}
	case *Chain:
		for _, inner := range p.providers {
			err := checkProvider(inner)
			if err != nil {
				return err
			}
		}
	}
	return nil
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
	token secret
}

// NewBearer creates a bearer token provider for a token that
// does not change.
func NewBearer(token string) *Bearer {
	bearerTokenProvider := &Bearer{token: newSecret(token)}
	return bearerTokenProvider
}

// AddAuth implements Provider.
func (p *Bearer) AddAuth(req *http.Request) error {
	req.Header.Set("Authorization", "Bearer "+p.token.reveal())
	return nil
}

// Basic adds HTTP Basic authentication with a fixed user name and password.
type Basic struct {
	username string
	password secret
}

// NewBasic creates a new basic auth provider.
func NewBasic(username, password string) *Basic {
	basicAuthProvider := &Basic{
		username: username,
		password: newSecret(password),
	}
	return basicAuthProvider
}

// AddAuth implements Provider.
func (p *Basic) AddAuth(req *http.Request) error {
	auth := p.username + ":" + p.password.reveal()
	encoded := base64.StdEncoding.EncodeToString([]byte(auth))
	req.Header.Set("Authorization", "Basic "+encoded)
	return nil
}

const defaultAPIKeyHeader = "X-API-Key"

// APIKey adds a fixed API key in a header. The cache httpx.NewClient builds
// keeps callers apart by that header.
type APIKey struct {
	key    secret
	header string
}

// NewAPIKey creates a provider that sends key in X-API-Key.
func NewAPIKey(key string) *APIKey {
	apiKeyProvider := &APIKey{
		key:    newSecret(key),
		header: defaultAPIKeyHeader,
	}
	return apiKeyProvider
}

// NewAPIKeyWithHeader creates a provider that sends key in header, or in
// X-API-Key when header is empty.
func NewAPIKeyWithHeader(key, header string) *APIKey {
	apiKeyProviderWithHeader := &APIKey{
		key:    newSecret(key),
		header: header,
	}
	return apiKeyProviderWithHeader
}

// AddAuth implements Provider.
func (p *APIKey) AddAuth(req *http.Request) error {
	req.Header.Set(p.headerName(), p.key.reveal())
	return nil
}

func (p *APIKey) headerName() string {
	if p.header == "" {
		return defaultAPIKeyHeader
	}
	return p.header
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
		for _, inner := range p.providers {
			names = append(names, APIKeyHeaders(inner)...)
		}
	}
	return names
}

// QueryParamNames returns the query parameters in which provider sends
// credentials, those of a chain's providers included. A ProviderFunc or an
// application's own provider does not say which parameters it sets.
func QueryParamNames(provider Provider) []string {
	var names []string
	switch p := provider.(type) {
	case *QueryParam:
		names = append(names, p.key)
	case *Chain:
		for _, inner := range p.providers {
			names = append(names, QueryParamNames(inner)...)
		}
	}
	return names
}

// QueryParam adds a fixed credential as a query parameter, at the end of the
// request's query. It replaces any parameter of the same name and leaves the
// others as the caller wrote them, in order and escaping.
type QueryParam struct {
	key   string
	value secret
}

// NewQueryParam creates a provider that sends value in the parameter named key.
// [New] and [NewTokenTransport] refuse one with an empty key.
func NewQueryParam(key, value string) *QueryParam {
	queryParamAuthProvider := &QueryParam{
		key:   key,
		value: newSecret(value),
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
	query.WriteString(url.QueryEscape(p.key))
	query.WriteByte('=')
	query.WriteString(url.QueryEscape(p.value.reveal()))
	req.URL.RawQuery = query.String()
	return nil
}

// names reports whether pair, as a query spells it, is for p's parameter. A
// name that does not unescape is another parameter's.
func (p *QueryParam) names(pair string) bool {
	escapedName, _, _ := strings.Cut(pair, "=")
	name, err := url.QueryUnescape(escapedName)
	same := err == nil && name == p.key
	return same
}

// Chain applies several providers, in order, stopping at the first error.
type Chain struct {
	providers []Provider
}

// NewChain creates a chain of providers. It keeps its own copy of the list.
func NewChain(providers ...Provider) *Chain {
	chainAuthProvider := &Chain{providers: slices.Clone(providers)}
	return chainAuthProvider
}

// AddAuth implements Provider by calling all providers in order.
func (p *Chain) AddAuth(req *http.Request) error {
	for _, provider := range p.providers {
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
