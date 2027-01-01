//go:build unit

package prometheus

import (
	"net/http"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx/origin"
	prom "github.com/prometheus/client_golang/prometheus"
)

// BenchmarkHook records what one request that succeeds at its first attempt
// reports: its start, its attempt and its end.
func BenchmarkHook(b *testing.B) {
	for _, bm := range []struct {
		name string
		opts []Option
	}{
		{"client", nil},
		{"origin", []Option{WithOriginLabel(origin.Origin.String)}},
	} {
		b.Run(bm.name, func(b *testing.B) {
			hook, err := New(prom.NewRegistry(), "billing", bm.opts...)
			if err != nil {
				b.Fatal(err)
			}
			req, err := http.NewRequestWithContext(b.Context(), http.MethodGet, "https://api.example.com/v1/users/42", nil)
			if err != nil {
				b.Fatal(err)
			}
			resp := &http.Response{StatusCode: http.StatusOK}
			b.ReportAllocs()
			for b.Loop() {
				hook.OnRequest(req)
				hook.OnAttempt(req, 1, resp, time.Millisecond, nil)
				hook.OnResponse(req, resp, time.Millisecond, nil)
			}
		})
	}
}
