//go:build unit

package auth

import (
	"net/http"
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
