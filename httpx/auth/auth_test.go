//go:build unit

package auth

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

// The caller's query is written the way the origin signed or expects it, so
// the credential is added after its bytes, not encoded in among them.
func TestQueryParamKeepsTheCallersQuery(t *testing.T) {
	const signed = "start=2026-01-01T00:00:00+00:00&filter=b,a&cursor=a%2Fb&empty"
	tests := []struct {
		name  string
		query string
		want  string
	}{
		{"as written", signed, signed + "&api_key=k+1%26"},
		{"no query", "", "api_key=k+1%26"},
		{"the name once", "b=2&api_key=old&a=1", "b=2&a=1&api_key=k+1%26"},
		{"the name twice", "api_key=old&b=2&api_key=older", "b=2&api_key=k+1%26"},
		{"the name alone", "api_key", "api_key=k+1%26"},
		{"the name escaped", "b=2&api%5Fkey=old", "b=2&api_key=k+1%26"},
		{"a name that does not unescape", "%zz=1&a;b=2", "%zz=1&a;b=2&api_key=k+1%26"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/items", nil))
			req.URL.RawQuery = tt.query
			err := NewQueryParam("api_key", "k 1&").AddAuth(req)
			if err != nil {
				t.Fatal(err)
			}
			if req.URL.RawQuery != tt.want {
				t.Errorf("query = %q, want %q", req.URL.RawQuery, tt.want)
			}
		})
	}
}

// printedForms returns value as each way of printing it writes it.
func printedForms(t *testing.T, value any) map[string]string {
	t.Helper()
	forms := make(map[string]string)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x"} {
		forms[verb] = fmt.Sprintf(verb, value)
	}
	var text, structured bytes.Buffer
	slog.New(slog.NewTextHandler(&text, nil)).Info("client built", slog.Any("auth", value))
	forms["slog text"] = text.String()
	slog.New(slog.NewJSONHandler(&structured, nil)).Info("client built", slog.Any("auth", value))
	forms["slog JSON"] = structured.String()
	forms["json.Marshal"] = string(httpxtest.Must(json.Marshal(value)))
	return forms
}

// assertNotPrinted fails for each form of value that has secret in it, as it is
// or as %x writes it.
func assertNotPrinted(t *testing.T, value any, secret string) {
	t.Helper()
	encoded := hex.EncodeToString([]byte(secret))
	for form, printed := range printedForms(t, value) {
		found := strings.Contains(printed, secret) || strings.Contains(printed, encoded)
		if found {
			t.Errorf("%s prints the secret: %s", form, printed)
		}
	}
}

// ownProvider is an application's provider, whose fields may be anything.
type ownProvider struct{ Secret string }

func (ownProvider) AddAuth(*http.Request) error { return nil }

func TestProvidersDoNotPrintTheirSecret(t *testing.T) {
	const secret = "credential-marker"
	bearer := NewBearer(secret)
	basic := NewBasic("user", secret)
	apiKey := NewAPIKey(secret)
	queryParam := NewQueryParam("api_key", secret)
	chain := NewChain(apiKey, NewChain(bearer), ProviderFunc(basic.AddAuth), ownProvider{secret}, &ownProvider{secret}, nil)
	tests := []struct {
		name     string
		provider any
		text     string
		json     string
	}{
		{"Bearer", bearer, `Bearer{[REDACTED]}`, `{"Token":"[REDACTED]"}`},
		{"Basic", basic, `Basic{Username: "user", Password: [REDACTED]}`, `{"Username":"user","Password":"[REDACTED]"}`},
		{"APIKey", apiKey, `APIKey{Header: "X-API-Key", Key: [REDACTED]}`, `{"Key":"[REDACTED]","Header":"X-API-Key"}`},
		{"QueryParam", queryParam, `QueryParam{Key: "api_key", Value: [REDACTED]}`, `{"Key":"api_key","Value":"[REDACTED]"}`},
		{
			"Chain", chain,
			`Chain{Providers: [APIKey{Header: "X-API-Key", Key: [REDACTED]}, Chain{Providers: [Bearer{[REDACTED]}]}, auth.ProviderFunc, auth.ownProvider, *auth.ownProvider, <nil>]}`,
			`{"Providers":[{"Key":"[REDACTED]","Header":"X-API-Key"},{"Providers":[{"Token":"[REDACTED]"}]},"auth.ProviderFunc","auth.ownProvider","*auth.ownProvider","\u003cnil\u003e"]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertNotPrinted(t, tt.provider, secret)
			forms := printedForms(t, tt.provider)
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%d"} {
				if forms[verb] != tt.text {
					t.Errorf("%s = %s\nwant %s", verb, forms[verb], tt.text)
				}
			}
			if forms["json.Marshal"] != tt.json {
				t.Errorf("json.Marshal = %s\nwant %s", forms["json.Marshal"], tt.json)
			}
		})
	}

	t.Run("held by value in an exported field", func(t *testing.T) {
		held := struct {
			Bearer     Bearer
			Basic      Basic
			APIKey     APIKey
			QueryParam QueryParam
			Chain      Chain
		}{*bearer, *basic, *apiKey, *queryParam, *chain}
		assertNotPrinted(t, held, secret)
	})

	// fmt calls no method on what an unexported field holds and formats it by
	// reflection, through a pointer too when the verb is a wrong one for it.
	members := NewChain(bearer, basic, apiKey, queryParam)
	transport := httpxtest.Must(New(&http.Transport{}, Binding{URL: "https://api.example.com", Provider: basic}))
	unexported := []struct {
		name string
		held any
	}{
		{"Bearer", struct{ login Bearer }{*bearer}},
		{"*Bearer", struct{ login *Bearer }{bearer}},
		{"Basic", struct{ login Basic }{*basic}},
		{"*Basic", struct{ login *Basic }{basic}},
		{"APIKey", struct{ login APIKey }{*apiKey}},
		{"*APIKey", struct{ login *APIKey }{apiKey}},
		{"QueryParam", struct{ login QueryParam }{*queryParam}},
		{"*QueryParam", struct{ login *QueryParam }{queryParam}},
		{"Chain", struct{ login Chain }{*members}},
		{"*Chain", struct{ login *Chain }{members}},
		{"Transport", transport},
	}
	for _, tt := range unexported {
		t.Run("held in an unexported field/"+tt.name, func(t *testing.T) {
			assertNotPrinted(t, tt.held, secret)
		})
	}

	t.Run("they still send it", func(t *testing.T) {
		req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/items", nil))
		_ = printedForms(t, chain)
		err := NewChain(basic, apiKey, queryParam).AddAuth(req)
		if err != nil {
			t.Fatal(err)
		}
		_, password, _ := req.BasicAuth()
		unexpected := password != secret || req.Header.Get("X-API-Key") != secret || req.URL.Query().Get("api_key") != secret
		if unexpected {
			t.Errorf("request = %v %v, want the credentials", req.URL, req.Header)
		}
	})
}

// A provider shared by concurrent requests must not change under them.
func TestChainKeepsItsOwnListOfProviders(t *testing.T) {
	providers := []Provider{NewAPIKey("k")}
	chain := NewChain(providers...)
	providers[0] = NewBearer("replaced")
	req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/items", nil))
	err := chain.AddAuth(req)
	if err != nil {
		t.Fatal(err)
	}
	sent := req.Header.Get("X-API-Key") == "k" && req.Header.Get("Authorization") == ""
	if !sent {
		t.Errorf("headers = %v, want the key the chain was built with", req.Header)
	}
}

func TestAPIKeyHeaderDefaults(t *testing.T) {
	provider := NewAPIKeyWithHeader("k", "")
	req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/items", nil))
	err := provider.AddAuth(req)
	if err != nil {
		t.Fatal(err)
	}
	sent := req.Header.Get("X-API-Key")
	if sent != "k" {
		t.Errorf("headers = %v, want the key in X-API-Key", req.Header)
	}
	names := APIKeyHeaders(NewChain(provider))
	if !slices.Equal(names, []string{"X-API-Key"}) {
		t.Errorf("APIKeyHeaders = %v, want X-API-Key", names)
	}
	text := provider.String()
	if text != `APIKey{Header: "X-API-Key", Key: [REDACTED]}` {
		t.Errorf("String = %s, want the header it sends", text)
	}
}

func TestNewRefusesAProviderThatCannotAuthenticate(t *testing.T) {
	tests := []struct {
		name     string
		provider Provider
	}{
		{"nil", nil},
		{"a nil pointer", (*APIKey)(nil)},
		{"a nil function", ProviderFunc(nil)},
		{"a nil one in a chain", NewChain(NewBearer("token"), NewChain(nil))},
		{"a query parameter without a name", NewQueryParam("", "credential-marker")},
		{"one without a name in a chain", NewChain(NewQueryParam("", "credential-marker"))},
	}
	source := httpxtest.Must(NewTokenSource("token", time.Time{}, (&issuer{}).refresh))
	defer httpxtest.Close(t, source)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(http.DefaultTransport, Binding{URL: "https://api.example.com", Provider: tt.provider})
			refused := errors.Is(err, cfgerr.ErrInvalid) && strings.Contains(err.Error(), "https://api.example.com")
			leaked := refused && strings.Contains(err.Error(), "credential-marker")
			if !refused || leaked {
				t.Errorf("New: %v, want ErrInvalidConfig naming the origin and not the credential", err)
			}
			if tt.provider == nil {
				return
			}
			_, err = NewTokenTransport(http.DefaultTransport, TokenBinding{URL: "https://api.example.com", Source: source, InitialAuth: tt.provider})
			if !errors.Is(err, cfgerr.ErrInvalid) {
				t.Errorf("NewTokenTransport with it as InitialAuth: %v, want ErrInvalidConfig", err)
			}
		})
	}
}

// The types are exported, so a caller can still declare one without its
// constructor.
func TestAZeroProviderHasAnEmptyCredential(t *testing.T) {
	for _, provider := range []Provider{&Bearer{}, &Basic{}, &APIKey{}, &QueryParam{}, &Chain{}} {
		req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/items", nil))
		err := provider.AddAuth(req)
		if err != nil {
			t.Errorf("%T: %v", provider, err)
		}
	}
}
