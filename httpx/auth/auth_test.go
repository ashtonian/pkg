//go:build unit

package auth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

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
			forms := printedForms(t, tt.provider)
			for form, printed := range forms {
				if strings.Contains(printed, secret) {
					t.Errorf("%s prints the secret: %s", form, printed)
				}
			}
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
		for form, printed := range printedForms(t, held) {
			if strings.Contains(printed, secret) {
				t.Errorf("%s prints the secret: %s", form, printed)
			}
		}
	})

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
