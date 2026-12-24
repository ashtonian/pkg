//go:build integration

package httpx

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type capturingLogHook struct {
	req  *http.Request
	resp *http.Response
	err  error
}

func (h *capturingLogHook) LogRequest(req *http.Request) { h.req = req }
func (h *capturingLogHook) LogResponse(_ *http.Request, resp *http.Response, _ time.Duration, err error) {
	h.resp, h.err = resp, err
}

func TestLoggingTransportThroughClient(t *testing.T) {
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "abc"})
		_, _ = io.WriteString(w, "hello")
	}))
	defer server.Close()

	hook := &capturingLogHook{}
	client := must(NewClient(
		WithAuth(server.URL, NewBearerTokenProvider("secret")),
		WithLogging(hook),
	))

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/?access_token=abc", nil)
	req.Header.Set("Cookie", "session=abc")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	unexpected := gotAuth != "Bearer secret" || string(body) != "hello" || resp.Header.Get("Set-Cookie") == ""
	if unexpected {
		t.Fatalf("the wire exchange must be unaffected: auth=%q body=%q", gotAuth, body)
	}
	unexpected = hook.req.Header.Get("Cookie") != Redacted || hook.req.URL.Query().Get("access_token") != Redacted
	if unexpected {
		t.Errorf("request snapshot not redacted: %v %s", hook.req.Header, hook.req.URL)
	}
	setCookie := hook.resp.Header.Get("Set-Cookie")
	if setCookie != Redacted {
		t.Errorf("response snapshot not redacted: %v", hook.resp.Header)
	}
}

// No vendor's credential header or query parameter reaches the hook in clear,
// on the request, on the response or in the error of a failed one.
func TestLoggingRedactsCredentialNamesThroughClient(t *testing.T) {
	headers := []string{
		"Api-Key", "X-Goog-Api-Key", "Private-Token", "X-Vault-Token", "X-Gitlab-Token", "X-Auth-Key",
		"X-Upstream-Authorization", "X-Session-Id", "X-Client-Secret", "X-Signature",
	}
	const query = "/?auth=CLEAR&jwt=CLEAR&session=CLEAR&sessionid=CLEAR&assertion=CLEAR&id=42"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range headers {
			got := r.Header.Get(name)
			if got != "CLEAR" {
				t.Errorf("the origin received %s = %q, want it unchanged", name, got)
			}
		}
		uri := r.URL.RequestURI()
		if uri != query {
			t.Errorf("the origin received %s, want %s", uri, query)
		}
		w.Header().Set("X-Next-Session-Token", "CLEAR")
	}))
	defer server.Close()

	var entries []LogEntry
	client := must(NewClient(
		WithTimeout(5*time.Second),
		WithLogging(&StructuredLoggingHook{LogFunc: func(e LogEntry) { entries = append(entries, e) }}),
	))
	defer client.CloseIdleConnections()

	for _, target := range []string{server.URL, "http://127.0.0.1:1"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range headers {
			req.Header.Set(name, "CLEAR")
		}
		resp, err := client.Do(req)
		if resp != nil {
			closeErr := resp.Body.Close()
			if closeErr != nil {
				t.Error(closeErr)
			}
		}
		reachable := target == server.URL
		if reachable != (err == nil) {
			t.Fatalf("GET %s: %v", target, err)
		}
	}

	if len(entries) != 4 {
		t.Fatalf("got %d entries, want a request and a response entry for each target", len(entries))
	}
	for _, e := range entries {
		if strings.Contains(e.URL, "CLEAR") || strings.Contains(e.Error, "CLEAR") {
			t.Errorf("%s entry logs a credential query parameter: url=%s error=%s", e.Type, e.URL, e.Error)
		}
		if !strings.Contains(e.URL, "id=42") {
			t.Errorf("%s entry hides an ordinary query parameter: %s", e.Type, e.URL)
		}
		for name, value := range e.Headers {
			if strings.Contains(value, "CLEAR") {
				t.Errorf("%s entry logs header %s in clear", e.Type, name)
			}
		}
	}
}

func TestLoggingTransportReportsDialErrors(t *testing.T) {
	hook := &capturingLogHook{}
	client := must(NewClient(WithLogging(hook), WithTimeout(time.Second)))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:1", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if resp != nil {
		closeErr := resp.Body.Close()
		if closeErr != nil {
			t.Error(closeErr)
		}
	}
	if err == nil {
		t.Fatal("expected a dial error")
	}
	if hook.resp != nil || hook.err == nil {
		t.Fatalf("hook should see the error and no response, got resp=%v err=%v", hook.resp, hook.err)
	}
}
