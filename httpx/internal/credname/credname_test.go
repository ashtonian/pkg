//go:build unit

package credname

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/retry"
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
			got := IsCredential(tt.name)
			if got != tt.want {
				t.Errorf("isCredentialName(%q) = %v, want %v", tt.name, got, tt.want)
			}
		})
	}
}

// docs/observability.md lists the credential words and the headers
// the rule leaves alone, in the source's order.
func TestCredentialNamesMatchTheDocs(t *testing.T) {
	doc := string(httpxtest.Must(os.ReadFile("../../docs/observability.md")))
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

func TestCredentialHeaderMemo(t *testing.T) {
	memo := &HeaderMemo{}
	long := "X-" + strings.Repeat("Long", 40) + "-Token"
	names := []string{"X-Api-Key", "Accept", retry.IdempotencyKeyHeader, long}
	for i := range 2 * maxRememberedNames {
		names = append(names, fmt.Sprintf("X-Token-%d", i), fmt.Sprintf("X-Trace-%d", i))
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for _, name := range names {
				got, want := memo.IsCredentialHeader(name), IsCredentialHeader(name)
				if got != want {
					t.Errorf("isCredentialHeader(%q) = %v, want %v", name, got, want)
				}
			}
		})
	}
	wg.Wait()

	known := *memo.memo.known.Load()
	if len(known) != maxRememberedNames {
		t.Errorf("remembers %d names, want %d", len(known), maxRememberedNames)
	}
	_, remembered := known[long]
	if remembered {
		t.Errorf("remembers a name of %d bytes", len(long))
	}
	for name, got := range known {
		want := IsCredentialHeader(name)
		if got != want {
			t.Errorf("remembers %q as %v, want %v", name, got, want)
		}
	}
}

// Each memo answers as the rule it remembers.
func TestMemosAnswerAsTheirRules(t *testing.T) {
	params, names := &ParamMemo{}, &NameMemo{}
	for range 2 {
		for _, name := range []string{"code", "Code", "pageToken", "page", "X-Api-Key", "monkey", "access_token", ""} {
			got, want := params.IsCredentialParam(name), IsCredentialParam(name)
			if got != want {
				t.Errorf("IsCredentialParam(%q) = %v, want %v", name, got, want)
			}
			got, want = names.IsCredential(name), IsCredential(name)
			if got != want {
				t.Errorf("IsCredential(%q) = %v, want %v", name, got, want)
			}
		}
	}
}

// The cache reads every header name of a request on every hit.
func TestCredentialHeaderMemoDoesNotAllocate(t *testing.T) {
	memo := &HeaderMemo{}
	names := []string{"Accept-Encoding", "User-Agent", "X-Request-Id", "X-Api-Key"}
	allocs := testing.AllocsPerRun(100, func() {
		for _, name := range names {
			memo.IsCredentialHeader(name)
		}
	})
	if allocs != 0 {
		t.Errorf("%v allocations for names it knows, want none", allocs)
	}
}
