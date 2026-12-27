package redact

import (
	"reflect"
	"strconv"
	"strings"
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

// A URL in another's path, query or fragment, or joined to it, is redacted as
// one on its own is.
func TestRedactText_NestedURL(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{"in the query", "https://api.test/login?next=https://bob:hunter2@db.test/x&page=2", "https://api.test/login?next=https://bob:[REDACTED]@db.test/x&page=2"},
		{"in the path", "https://alice:hunter2@api.test/proxy/https://bob:hunter2@db.test/x", "https://alice:[REDACTED]@api.test/proxy/https://bob:[REDACTED]@db.test/x"},
		{"in the fragment", "https://alice:hunter2@api.test/#https://hunter2@db.test/x", "https://alice:[REDACTED]@api.test/#https://[REDACTED]@db.test/x"},
		{"without a scheme", "https://api.test/login?next=//bob:hunter2@db.test/x&page=2", "https://api.test/login?next=//bob:[REDACTED]@db.test/x&page=2"},
		{"without a scheme, its query", "https://api.test/a//bob:hunter2@db.test/?sig=hunter2", "https://api.test/a//bob:[REDACTED]@db.test/?sig=[REDACTED]"},
		{"a list with paths", "postgres://app:hunter2@db1.test/app,postgres://app:hunter2@db2.test/app", "postgres://app:[REDACTED]@db1.test/app,postgres://app:[REDACTED]@db2.test/app"},
		{"a list of hosts", "http://app:hunter2@a.test,http://app:hunter2@b.test", "http://app:[REDACTED]@a.test,http://app:[REDACTED]@b.test"},
		{"a list with ports", "nats://app:hunter2@n1.test:4222,nats://app:hunter2@n2.test:4222", "nats://app:[REDACTED]@n1.test:4222,nats://app:[REDACTED]@n2.test:4222"},
		{"a list, the first without userinfo", "nats://n1.test:4222;nats://app:hunter2@n2.test:4222", "nats://n1.test:4222;nats://app:[REDACTED]@n2.test:4222"},
		{"a list of two schemes", "http://app:hunter2@a.test,https://app:hunter2@b.test", "http://[REDACTED]@b.test"},
		{"a list whose first does not parse", "nats://app:hunter2/x@n1.test,nats://app:hunter2@n2.test", "nats://[REDACTED]@n2.test"},
		{"a list redacted in part", "nats://app:[REDACTED]@n1.test:4222,nats://app:hunter2@n2.test:4222", "nats://app:[REDACTED]@n1.test:4222,nats://app:[REDACTED]@n2.test:4222"},
		{"its query", "https://api.test/login?next=https://b.test/?sig=hunter2&page=2", "https://api.test/login?next=https://b.test/?sig=[REDACTED]&page=2"},
		{"its query, from a fragment", "https://api.test/#/r?next=https://b.test/?sig=hunter2", "https://api.test/#/r?next=https://b.test/?sig=[REDACTED]"},
		{"a relative URL's query", "https://api.test/login?next=/callback?code=hunter2&page=2", "https://api.test/login?next=/callback?code=[REDACTED]&page=2"},
		{"a sensitive parameter's value", "https://api.test/?sig=https://bob:hunter2@db.test/?x=hunter2&page=2", "https://api.test/?sig=[REDACTED]&page=2"},
		{"escaped", "https://api.test/login?next=https%3A%2F%2Fbob%3Ahunter2%40db.test%2Fx&page=2", "https://api.test/login?next=[REDACTED]&page=2"},
		{"escaped, its query", "https://api.test/login?next=https%3A%2F%2Fb.test%2F%3Fsig%3Dhunter2", "https://api.test/login?next=[REDACTED]"},
		{"escaped twice", "https://api.test/login?next=https%3A%2F%2Fb.test%2F%3Fnext%3Dhttps%253A%252F%252Fbob%253Ahunter2%2540db.test", "https://api.test/login?next=[REDACTED]"},
		{"in an unescaped password", "postgres://alice:hunter2/a://hunter2@db.test/app", "postgres://[REDACTED]@db.test/app"},
		{"an unescaped password that begins as one", "https://alice:hunter2://x@db.test/", "https://[REDACTED]@db.test/"},
		{"a token that begins as one", "https://hunter2://x@db.test/", "https://[REDACTED]@db.test/"},
		{"an unescaped password that holds one without a scheme", "https://alice:hunter2//x:hunter2@db.test/", "https://[REDACTED]@db.test/"},
		{"an unescaped password with an @ before one", "https://alice:x@hunter2://x@db.test/", "https://[REDACTED]@db.test/"},
		{"a list, no credential", "https://a.test,https://b.test/@alice", "https://a.test,https://b.test/@alice"},
		{"no credential", "https://web.test/save/https://blog.test/@alice?to=a@b.test", "https://web.test/save/https://blog.test/@alice?to=a@b.test"},
		{"escaped, no credential", "https://api.test/login?next=https%3A%2F%2Fblog.test%2F%40alice+x", "https://api.test/login?next=https%3A%2F%2Fblog.test%2F%40alice+x"},
		{"a double slash in a path", "https://api.test/a//b@c/d//e:f/g", "https://api.test/a//b@c/d//e:f/g"},
		{"marks outside a query", "https://api.test/a&sig=shown/https://b.test/#x?sig=shown", "https://api.test/a&sig=shown/https://b.test/#x?sig=shown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Text(tt.input)
			assert.Equal(t, tt.want, got)
			assert.NotContains(t, got, "hunter2")
			assert.Equal(t, got, Text(got))
		})
	}
}

// Redacting a text costs in proportion to it: twice as many nested URLs
// allocate about twice as much.
func BenchmarkText_NestedURLs(b *testing.B) {
	for _, urls := range []int{1_000, 2_000, 4_000} {
		text := strings.Repeat("https://api.test/?next=", urls)
		b.Run(strconv.Itoa(urls), func(b *testing.B) {
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				Text(text)
			}
		})
	}
}

// The patterns are an array, not a slice: a slice could be reassigned or
// resliced at run time, changing what is redacted for every caller.
func TestCredentialSetsAreArrays(t *testing.T) {
	assert.Equal(t, reflect.Array, reflect.TypeOf(sensitivePatterns).Kind())
}
