//go:build unit

package httpx

import (
	"net/http"
	"testing"
)

func TestMetricsTransportAcceptsNilHook(t *testing.T) {
	base := stubRoundTripper(func(*http.Request) (*http.Response, error) {
		response := reply(http.StatusOK, "ok")
		return response, nil
	})
	transport := must(NewMetricsTransport(base, nil))
	req, _ := http.NewRequest(http.MethodGet, itemsURL, nil)

	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("round trip with a nil hook: %v", err)
	}
	_ = resp.Body.Close()
}

func TestLoggingHookOrNoop(t *testing.T) {
	// Passing nil should return a usable noop hook internally
	hook := loggingHookOrNoop(nil)

	// Should not panic
	hook.LogRequest(nil)
	hook.LogResponse(nil, nil, 0, nil)
}

func TestCloneRequest(t *testing.T) {
	req, _ := http.NewRequest("GET", "http://example.com", nil)
	req.Header.Set("X-Custom", "value")

	clone := cloneRequest(req)

	if clone.Method != req.Method {
		t.Errorf("expected method %s, got %s", req.Method, clone.Method)
	}
	url := clone.URL.String()
	urlString := req.URL.String()
	if url != urlString {
		t.Errorf("expected URL %s, got %s", req.URL.String(), clone.URL.String())
	}
	xCustom := clone.Header.Get("X-Custom")
	if xCustom != "value" {
		t.Errorf("expected header X-Custom=value")
	}

	// Modifying clone should not affect original
	clone.Header.Set("X-Custom", "modified")
	header := req.Header.Get("X-Custom")
	if header != "value" {
		t.Error("modifying clone affected original request")
	}
}
