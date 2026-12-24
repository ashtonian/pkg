//go:build unit

package main

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/httpx"
)

func TestCheckResponse(t *testing.T) {
	statusErr := &httpx.StatusError{Method: http.MethodGet, StatusCode: http.StatusUnauthorized}
	for _, tc := range []struct {
		name       string
		status     int
		requestErr error
		wantText   string
	}{
		{"the wanted status", http.StatusOK, nil, ""},
		{"a failed status", http.StatusUnauthorized, statusErr, `unexpected HTTP 401 (want 200): {"message":"denied"}`},
		{"another success", http.StatusAccepted, nil, "unexpected HTTP 202 (want 200)"},
		{"a decoding error", http.StatusOK, errors.New("decode failure"), "decode failure"},
		{"no response", 0, errors.New("connection refused"), "connection refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var resp *http.Response
			if tc.status != 0 {
				resp = &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(`{"message":"denied"}`))}
			}
			err := checkResponse(resp, tc.requestErr, http.StatusOK)
			if tc.wantText == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("error = %v, want %q in it", err, tc.wantText)
			}
			if tc.requestErr != nil && !errors.Is(err, tc.requestErr) {
				t.Fatal("lost the request's error")
			}
		})
	}
}

func TestReadAPIError(t *testing.T) {
	body := `{"code":"NOT_FOUND","message":"user not found"}`
	resp := &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(body))}
	apiErr, err := readAPIError(resp, nil, http.StatusNotFound)
	if err != nil || apiErr.Code != "NOT_FOUND" {
		t.Fatalf("accepted 404: %+v, %v", apiErr, err)
	}

	resp = &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader("bad gateway"))}
	_, err = readAPIError(resp, nil, http.StatusNotFound)
	if err == nil || !strings.Contains(err.Error(), "unexpected HTTP 502 (want 404): bad gateway") {
		t.Fatalf("a 502 where a 404 was wanted: %v", err)
	}
}
