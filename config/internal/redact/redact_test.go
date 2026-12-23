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
