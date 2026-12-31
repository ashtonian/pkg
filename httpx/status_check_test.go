//go:build unit

package httpx

import (
	"errors"
	"net/http"
	"testing"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

func TestCheckStatus(t *testing.T) {
	head, err := http.NewRequestWithContext(t.Context(), http.MethodHead, httpxtest.ItemsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		status   int
		req      *http.Request
		accepted []int
		want     string // the error's text, empty for none
	}{
		{"a success", http.StatusNoContent, nil, nil, ""},
		{"an accepted status", http.StatusNotModified, nil, []int{http.StatusNotFound, http.StatusNotModified}, ""},
		{"another status than the accepted", http.StatusGone, nil, []int{http.StatusNotFound}, "httpx: GET: HTTP 410 Gone"},
		{"a redirect nobody followed", http.StatusFound, nil, nil, "httpx: GET: HTTP 302 Found"},
		{"the request's method", http.StatusBadGateway, head, nil, "httpx: HEAD: HTTP 502 Bad Gateway"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := httpxtest.Reply(tt.status, "left to the caller", "X-Request-Id", "r1")
			defer func() { _ = resp.Body.Close() }()
			resp.Request = tt.req
			err := CheckStatus(resp, tt.accepted...)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("CheckStatus = %v, want nil", err)
				}
				return
			}
			var statusErr *StatusError
			if !errors.As(err, &statusErr) {
				t.Fatalf("CheckStatus = %v, want a *StatusError", err)
			}
			msg := statusErr.Error()
			id := statusErr.Header.Get("X-Request-Id")
			if msg != tt.want || statusErr.StatusCode != tt.status || id != "r1" {
				t.Errorf("CheckStatus = %q, status %d, id %q; want %q, %d and r1", msg, statusErr.StatusCode, id, tt.want, tt.status)
			}
			body, err := ReadAtMost(resp.Body, 1<<10)
			if err != nil || string(body) != "left to the caller" {
				t.Errorf("the body is the caller's to read, got %q, %v", body, err)
			}
		})
	}
}
