package redact

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

func TestRedactText(t *testing.T) {
	for _, tc := range configtest.CredentialExamples() {
		t.Run(tc.Name, func(t *testing.T) {
			got := Text(tc.Input)
			assert.NotContains(t, got, tc.Secret)
			assert.Contains(t, got, tc.Keep)
			assert.Equal(t, got, Text(got), "redaction is idempotent")
		})
	}
	for _, ordinary := range []string{"https://api.test/path@public", "release.v1.0", "timeout=30s", "name=alice", Placeholder, "http://localhost:8080",
		"spinning=true mapping: a4 salted=no", "pinned=v1.2 laptops: 4 sassy=yes", "the webhook answered 200",
		"//cdn.test/app.js", "// see alice@db.test"} {
		assert.Equal(t, ordinary, Text(ordinary))
	}
	assert.JSONEq(t, `{"password":"[REDACTED]","name":"alice"}`, Text(`{"password":"secret","name":"alice"}`))
}

// The marker reads as written inside a URL's userinfo, not percent-escaped,
// and a redacted URL redacts to itself.
func TestRedactText_URLUserinfo(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{"password", "https://alice:example-password@api.test/path?q=1", "https://alice:[REDACTED]@api.test/path?q=1"},
		{"escaped username", "https://al%40ice:example-password@api.test/", "https://al%40ice:[REDACTED]@api.test/"},
		{"token alone", "https://example-token@api.test/path", "https://[REDACTED]@api.test/path"},
		{"unescaped password", "postgres://alice:example/password@db.test/app", "postgres://[REDACTED]@db.test/app"},
		{"in text", "dial amqp://guest:example-password@mq.test:5672/ failed", "dial amqp://guest:[REDACTED]@mq.test:5672/ failed"},
		{"already redacted", "https://alice:[REDACTED]@api.test/path", "https://alice:[REDACTED]@api.test/path"},
		{"already withheld", "https://[REDACTED]@api.test/path", "https://[REDACTED]@api.test/path"},
		{"no scheme", "//alice:example-password@api.test/path", "//alice:[REDACTED]@api.test/path"},
		{"no scheme, token alone", "at //example-token@api.test/path", "at //[REDACTED]@api.test/path"},
		{"no scheme, unescaped password", "//alice:example/password@db.test/app", "//[REDACTED]@db.test/app"},
		{"an @ in the query", "https://alice:example-password@api.test/p?to=a@b.test&page=2", "https://alice:[REDACTED]@api.test/p?to=a@b.test&page=2"},
		{"token alone, an @ in the query", "https://example-token@api.test/p?to=a@b.test", "https://[REDACTED]@api.test/p?to=a@b.test"},
		{"an @ in the path", "see https://alice:example-password@api.test/users/a@b.test for more", "see https://alice:[REDACTED]@api.test/users/a@b.test for more"},
		{"an @ in the fragment", "https://alice:example-password@api.test#a@b.test", "https://alice:[REDACTED]@api.test#a@b.test"},
		{"unescaped password with an @", "https://alice:example/pass?@word@api.test/", "https://[REDACTED]@api.test/"},
		{"already redacted, credential in the query", "https://alice:[REDACTED]@api.test/p?to=a@b.test&sig=example-signature", "https://alice:[REDACTED]@api.test/p?to=a@b.test&sig=[REDACTED]"},
		{"the marker, then a password", "https://[REDACTED]@alice:example-password@api.test/", "https://[REDACTED]@api.test/"},
		{"a password that holds the marker", "https://alice:[REDACTED]@example-password@api.test/", "https://[REDACTED]@api.test/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Text(tt.input)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, got, Text(got))
		})
	}
}

// A query parameter with a credential's name loses its value and keeps its
// name. The rest of the URL reads as written, and a URL with nothing to mask
// comes back byte for byte.
func TestRedactText_URLQuery(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{"signature", "https://account.blob.test/backups?sv=2024-11-04&sp=rw&sig=example-signature", "https://account.blob.test/backups?sv=2024-11-04&sp=rw&sig=[REDACTED]"},
		{"two credentials", "https://blobs.test/a?sig=example-signature&sp=r&sid=example-session", "https://blobs.test/a?sig=[REDACTED]&sp=r&sid=[REDACTED]"},
		{"empty value", "https://blobs.test/a?sig=&sp=r&cookie=example-cookie", "https://blobs.test/a?sig=&sp=r&cookie=[REDACTED]"},
		{"no value", "https://blobs.test/a?sig&sp=r", "https://blobs.test/a?sig&sp=r"},
		{"value with an equals sign", "https://blobs.test/a?sig=ZXhhbXBsZQ==&sp=r", "https://blobs.test/a?sig=[REDACTED]&sp=r"},
		{"escaped name", "https://blobs.test/a?s%69g=example-signature", "https://blobs.test/a?s%69g=[REDACTED]"},
		{"name that does not unescape", "https://blobs.test/a?sig%zz=example-signature", "https://blobs.test/a?sig%zz=[REDACTED]"},
		{"fragment", "https://blobs.test/a?sig=example-signature#part", "https://blobs.test/a?sig=[REDACTED]#part"},
		{"in a sentence", "fetching https://blobs.test/a?sp=r&sig=example-signature: 403", "fetching https://blobs.test/a?sp=r&sig=[REDACTED] 403"},
		{"does not parse", "https://blobs.test:port/a?sig=example-signature&sp=r", "https://blobs.test:port/a?sig=[REDACTED]&sp=r"},
		{"userinfo too", "https://alice:example-password@blobs.test/a?sig=example-signature", "https://alice:[REDACTED]@blobs.test/a?sig=[REDACTED]"},
		{"no scheme", "//blobs.test/a?session=example-session", "//blobs.test/a?session=[REDACTED]"},
		{"authorization code", "https://idp.test/callback?code=example-code&state=xyz", "https://idp.test/callback?code=[REDACTED]&state=xyz"},
		{"authorization code, upper case", "https://idp.test/callback?CODE=example-code", "https://idp.test/callback?CODE=[REDACTED]"},
		{"a name that holds code", "https://api.test/geo?country_code=US&postal_code=10115&status_code=404", "https://api.test/geo?country_code=US&postal_code=10115&status_code=404"},
		{"already redacted", "https://blobs.test/a?sig=[REDACTED]&sp=r", "https://blobs.test/a?sig=[REDACTED]&sp=r"},
		{"ordinary names", "https://api.test/items?page=2&design=blue&sv=2024-11-04&se=2027-01-01&sp=rw", "https://api.test/items?page=2&design=blue&sv=2024-11-04&se=2027-01-01&sp=rw"},
		{"as written", "https://api.test/items?z=%7e&a=b+c&&=x&a=1#top", "https://api.test/items?z=%7e&a=b+c&&=x&a=1#top"},
		{"a question mark in the fragment", "https://api.test/items#/route?sig=shown", "https://api.test/items#/route?sig=shown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Text(tt.input)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, got, Text(got))
		})
	}
}

// The patterns are an array, not a slice: a slice could be reassigned or
// resliced at run time, changing what is redacted for every caller.
func TestCredentialSetsAreArrays(t *testing.T) {
	assert.Equal(t, reflect.Array, reflect.TypeOf(sensitivePatterns).Kind())
}
