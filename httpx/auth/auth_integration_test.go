//go:build integration

package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

func TestBearerTokenProvider(t *testing.T) {
	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	provider := NewBearer("my-token")
	transport := httpxtest.Must(New(http.DefaultTransport, Binding{URL: server.URL, Provider: provider}))
	client := &http.Client{Transport: transport}

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()

	if receivedHeader != "Bearer my-token" {
		t.Errorf("expected 'Bearer my-token', got '%s'", receivedHeader)
	}
}

func TestBasicAuthProvider(t *testing.T) {
	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	provider := NewBasic("user", "pass")
	transport := httpxtest.Must(New(http.DefaultTransport, Binding{URL: server.URL, Provider: provider}))
	client := &http.Client{Transport: transport}

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()

	// "user:pass" base64 encoded is "dXNlcjpwYXNz"
	expected := "Basic dXNlcjpwYXNz"
	if receivedHeader != expected {
		t.Errorf("expected '%s', got '%s'", expected, receivedHeader)
	}
}

func TestAPIKeyProvider(t *testing.T) {
	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Get("X-API-Key")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	provider := NewAPIKey("my-api-key")
	transport := httpxtest.Must(New(http.DefaultTransport, Binding{URL: server.URL, Provider: provider}))
	client := &http.Client{Transport: transport}

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()

	if receivedHeader != "my-api-key" {
		t.Errorf("expected 'my-api-key', got '%s'", receivedHeader)
	}
}

func TestAPIKeyProviderWithHeader(t *testing.T) {
	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Get("X-Custom-Key")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	provider := NewAPIKeyWithHeader("my-key", "X-Custom-Key")
	transport := httpxtest.Must(New(http.DefaultTransport, Binding{URL: server.URL, Provider: provider}))
	client := &http.Client{Transport: transport}

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()

	if receivedHeader != "my-key" {
		t.Errorf("expected 'my-key', got '%s'", receivedHeader)
	}
}

func TestQueryParamAuthProvider(t *testing.T) {
	var receivedQuery string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedQuery = r.URL.Query().Get("api_key")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	provider := NewQueryParam("api_key", "secret123")
	transport := httpxtest.Must(New(http.DefaultTransport, Binding{URL: server.URL, Provider: provider}))
	client := &http.Client{Transport: transport}

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()

	if receivedQuery != "secret123" {
		t.Errorf("expected 'secret123', got '%s'", receivedQuery)
	}
}

func TestChainAuthProvider(t *testing.T) {
	var authHeader, apiKeyHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		apiKeyHeader = r.Header.Get("X-API-Key")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	provider := NewChain(
		NewBearer("token"),
		NewAPIKey("api-key"),
	)
	transport := httpxtest.Must(New(http.DefaultTransport, Binding{URL: server.URL, Provider: provider}))
	client := &http.Client{Transport: transport}

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()

	if authHeader != "Bearer token" {
		t.Errorf("expected 'Bearer token', got '%s'", authHeader)
	}
	if apiKeyHeader != "api-key" {
		t.Errorf("expected 'api-key', got '%s'", apiKeyHeader)
	}
}

func TestFuncAuthProvider(t *testing.T) {
	var customHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		customHeader = r.Header.Get("X-Custom-Auth")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	provider := ProviderFunc(func(req *http.Request) error {
		req.Header.Set("X-Custom-Auth", "custom-value")
		return nil
	})
	transport := httpxtest.Must(New(http.DefaultTransport, Binding{URL: server.URL, Provider: provider}))
	client := &http.Client{Transport: transport}

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()

	if customHeader != "custom-value" {
		t.Errorf("expected 'custom-value', got '%s'", customHeader)
	}
}

func TestFuncAuthProvider_Error(t *testing.T) {
	provider := ProviderFunc(func(req *http.Request) error {
		err := errors.New("auth error")
		return err
	})
	transport := httpxtest.Must(New(http.DefaultTransport, Binding{URL: "http://example.com", Provider: provider}))
	client := &http.Client{Transport: transport}

	_, err := client.Get("http://example.com")
	if err == nil {
		t.Error("expected error from auth provider")
	}
}
