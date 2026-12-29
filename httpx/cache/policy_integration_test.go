//go:build integration

package cache

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

func TestResponseLifetime(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields []string
		second string
	}{
		{"fresh", []string{"max-age=60"}, "1"},
		{"stale", []string{"max-age=0"}, "2"},
		{"quoted extension", []string{`max-age=0, ext="abc,max-age=3600"`}, "2"},
		{"escaped quote", []string{`ext="a\",no-store,b", max-age="60"`}, "1"},
		{"unclosed quote", []string{`max-age=60, ext="a,no-store`}, "2"},
		{"same line", []string{"max-age=0, max-age=3600"}, "2"},
		{"separate lines", []string{"max-age=0", "MAX-AGE=3600"}, "2"},
		{"first lifetime", []string{"max-age=60", "max-age=0"}, "1"},
		{"invalid lifetime", []string{"max-age=invalid, max-age=60"}, "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for _, field := range tc.fields {
					w.Header().Add("Cache-Control", field)
				}
				n := requests.Add(1)
				_, err := fmt.Fprint(w, n)
				if err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			client := server.Client()
			cache := httpxtest.Must(New(client.Transport, nil))
			defer httpxtest.Close(t, cache)
			_, first, _ := httpxtest.Get(t, cache, server.URL)
			_, second, _ := httpxtest.Get(t, cache, server.URL)
			if first != "1" || second != tc.second {
				t.Fatalf("bodies %q, %q, want 1, %s", first, second, tc.second)
			}
		})
	}
}
