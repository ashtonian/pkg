//go:build unit

package httpx

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestIsCredentialName(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		// Headers, as http.CanonicalHeaderKey spells them.
		{"Authorization", true},
		{"X-Upstream-Authorization", true},
		{"X-Api-Key", true},
		{"Api-Key", true},
		{"X-Goog-Api-Key", true},
		{"X-Mbx-Apikey", true},
		{"X-Api-Key2", true},
		{"Private-Token", true},
		{"X-Vault-Token", true},
		{"X-Gitlab-Token", true},
		{"X-Csrftoken", true},
		{"X-Auth-Key", true},
		{"X-Client-Secret", true},
		{"X-Signature", true},
		{"X-Hub-Signature-256", true},
		{"X-Session-Id", true},
		{"X-Sessionid", true},
		{"Cookie2", true},
		{"X-User-Jwts", true},

		// Query parameters, in the caller's spelling.
		{"access_token", true},
		{"clientSecret", true},
		{"X-Amz-Signature", true},
		{"AWSAccessKeyId", true},
		{"APIKEY", true},
		{"APIkey", true},
		{"myAPIkey", true},
		{"APIAuth", true},
		{"userJWTs", true},
		{"auth", true},
		{"jwt", true},
		{"sig", true},
		{"session", true},
		{"JSESSIONID", true},
		{"connect.sid", true},
		{"assertion", true},
		{"hmac", true},
		{"otp", true},
		{"pin", true},
		{"user[password]", true},
		{"\xffpassword\xff", true},

		{"Content-Type", false},
		{"Accept", false},
		{"User-Agent", false},
		{"X-Request-Id", false},
		{"Cache-Status", false},
		{"Retry-After", false},
		{"Keep-Alive", false},
		{"Www-Authenticate", false},
		{"X-Oauth-Scopes", false},
		{"id", false},
		{"page", false},
		{"monkey", false},
		{"author", false},
		{"keyspace", false},
		{"mapping", false},
		{"bypass", false},
		{"basalt", false},
		{"status_code", false},
		{"", false},
		{"--", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isCredentialName(tt.name)
			if got != tt.want {
				t.Errorf("isCredentialName(%q) = %v, want %v", tt.name, got, tt.want)
			}
		})
	}
}

// Every name on the exact lists stays redacted, whatever its case and
// whatever the caller asks to see.
func TestLoggingAlwaysRedactsCredentialLists(t *testing.T) {
	hook := &recordingLogHook{}
	lt := must(NewLoggingTransport(stubRoundTripper(okResponse), hook,
		WithLoggedHeaders(credentialHeaders[:]...),
		WithLoggedQueryParams(credentialQueryParams[:]...),
	))
	req := must(http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/", nil))
	query := url.Values{}
	for _, name := range credentialHeaders {
		req.Header[strings.ToLower(name)] = []string{"clear"}
	}
	for _, name := range credentialQueryParams {
		query.Set(strings.ToUpper(name), "clear")
	}
	req.URL.RawQuery = query.Encode()

	resp, err := lt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, resp)

	for _, name := range credentialHeaders {
		got := hook.req.Header.Get(name)
		if got != Redacted {
			t.Errorf("header %s = %q, want %q", name, got, Redacted)
		}
	}
	logged := hook.req.URL.Query()
	for _, name := range credentialQueryParams {
		got := logged.Get(strings.ToUpper(name))
		if got != Redacted {
			t.Errorf("query parameter %s = %q, want %q", name, got, Redacted)
		}
	}
}

func TestLoggingShowsNamedNonCredentials(t *testing.T) {
	// The options apply in either order: a sensitive name is never shown.
	options := []LoggingOption{
		WithLoggedHeaders("x-cache-key", "X-Partition-Key", "Idempotency-Key"),
		WithLoggedQueryParams("PageToken", "sort_key"),
		WithSensitiveHeaders("X-Partition-Key", "X-Account"),
		WithSensitiveQueryParams("sort_key", "Account"),
	}
	reversed := slices.Clone(options)
	slices.Reverse(reversed)
	for name, opts := range map[string][]LoggingOption{"logged first": options, "sensitive first": reversed} {
		t.Run(name, func(t *testing.T) {
			hook := &recordingLogHook{}
			lt := must(NewLoggingTransport(stubRoundTripper(okResponse), hook, opts...))
			target := "https://api.example.com/?pageToken=clear&next_page_token=clear&sort_key=clear&account=clear&page=clear"
			req := must(http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
			headers := map[string]string{
				"X-Cache-Key":                      "clear",
				"X-Routing-Key":                    Redacted,
				"X-Partition-Key":                  Redacted,
				"X-Account":                        Redacted,
				"Idempotency-Key":                  "clear",
				"Access-Control-Allow-Credentials": "clear",
			}
			for header := range headers {
				req.Header.Set(header, "clear")
			}

			resp, err := lt.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			closeBody(t, resp)

			for header, want := range headers {
				got := hook.req.Header.Get(header)
				if got != want {
					t.Errorf("header %s = %q, want %q", header, got, want)
				}
			}
			logged := hook.req.URL.Query()
			for param, want := range map[string]string{
				"pageToken":       "clear",
				"next_page_token": Redacted,
				"sort_key":        Redacted,
				"account":         Redacted,
				"page":            "clear",
			} {
				got := logged.Get(param)
				if got != want {
					t.Errorf("query parameter %s = %q, want %q", param, got, want)
				}
			}
		})
	}
}

// docs/security-observability.md lists the credential words and the headers
// the rule leaves alone, in the source's order.
func TestCredentialNamesMatchTheDocs(t *testing.T) {
	doc := string(must(os.ReadFile("docs/security-observability.md")))
	tests := []struct {
		intro string
		want  []string
	}{
		{"The credential words are ", credentialWords[:]},
		{"The rule never redacts ", nonCredentialHeaders[:]},
	}
	code := regexp.MustCompile("`[^`]+`")
	for _, tt := range tests {
		t.Run(tt.intro, func(t *testing.T) {
			_, rest, found := strings.Cut(doc, tt.intro)
			if !found {
				t.Fatalf("the guide no longer says %q", tt.intro)
			}
			sentence, _, _ := strings.Cut(rest, ".")
			var documented []string
			for _, quoted := range code.FindAllString(sentence, -1) {
				documented = append(documented, strings.Trim(quoted, "`"))
			}
			if !slices.Equal(documented, tt.want) {
				t.Errorf("the guide lists %q, the source %q", documented, tt.want)
			}
		})
	}
}

func okResponse(r *http.Request) (*http.Response, error) {
	response := &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}
	return response, nil
}

func closeBody(t *testing.T, resp *http.Response) {
	t.Helper()
	err := resp.Body.Close()
	if err != nil {
		t.Error(err)
	}
}

func TestCredentialHeaderMemo(t *testing.T) {
	memo := &credentialHeaderMemo{}
	long := "X-" + strings.Repeat("Long", 40) + "-Token"
	names := []string{"X-Api-Key", "Accept", IdempotencyKeyHeader, long}
	for i := range 2 * maxRememberedHeaders {
		names = append(names, fmt.Sprintf("X-Token-%d", i), fmt.Sprintf("X-Trace-%d", i))
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for _, name := range names {
				got, want := memo.isCredentialHeader(name), isCredentialHeader(name)
				if got != want {
					t.Errorf("isCredentialHeader(%q) = %v, want %v", name, got, want)
				}
			}
		})
	}
	wg.Wait()

	known := *memo.known.Load()
	if len(known) != maxRememberedHeaders {
		t.Errorf("remembers %d names, want %d", len(known), maxRememberedHeaders)
	}
	_, remembered := known[long]
	if remembered {
		t.Errorf("remembers a name of %d bytes", len(long))
	}
	for name, got := range known {
		want := isCredentialHeader(name)
		if got != want {
			t.Errorf("remembers %q as %v, want %v", name, got, want)
		}
	}
}

// The cache reads every header name of a request on every hit.
func TestCredentialHeaderMemoDoesNotAllocate(t *testing.T) {
	memo := &credentialHeaderMemo{}
	names := []string{"Accept-Encoding", "User-Agent", "X-Request-Id", "X-Api-Key"}
	allocs := testing.AllocsPerRun(100, func() {
		for _, name := range names {
			memo.isCredentialHeader(name)
		}
	})
	if allocs != 0 {
		t.Errorf("%v allocations for names it knows, want none", allocs)
	}
}
