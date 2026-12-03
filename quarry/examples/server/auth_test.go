//go:build unit

package main

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// signedClaims is a token of tok's format and key holding claims as
// written, so a test can sign what mint never would.
func signedClaims(tok *tokens, claims string) string {
	signed := tokenVersion + "." + base64.RawURLEncoding.EncodeToString([]byte(claims))
	token := signed + "." + base64.RawURLEncoding.EncodeToString(tok.mac(signed))
	return token
}

// A minted token verifies to its principal until it expires.
func TestTokens_VerifyWhatTheyMint(t *testing.T) {
	tok := testTokens(t)
	p := principal{Tenant: "acme", User: "ana", Role: rolePricing}
	token, err := tok.mint(p, time.Hour)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(token, "v1."), token)
	got, err := tok.verify(token)
	require.NoError(t, err)
	assert.Equal(t, p, got)

	later, err := newTokens(testSigningKey, func() time.Time {
		now := testClock().Add(time.Hour - time.Second)
		return now
	})
	require.NoError(t, err)
	_, err = later.verify(token)
	require.NoError(t, err, "valid until its expiry")
	expired, err := newTokens(testSigningKey, func() time.Time {
		now := testClock().Add(time.Hour)
		return now
	})
	require.NoError(t, err)
	_, err = expired.verify(token)
	require.ErrorIs(t, err, errExpiredCredential, "refused from its expiry on")
}

// A token this server did not sign, or signed and was altered, or that
// names a principal no token may, is refused, each for its own reason.
func TestTokens_RefuseWhatTheyDidNotSign(t *testing.T) {
	tok := testTokens(t)
	valid, err := tok.mint(principal{Tenant: "acme", User: "ana", Role: roleEditor}, time.Hour)
	require.NoError(t, err)
	parts := strings.Split(valid, ".")
	otherKey, err := newTokens(strings.Repeat("ff", minSigningKeyBytes), testClock)
	require.NoError(t, err)
	foreign, err := otherKey.mint(principal{Tenant: "acme", User: "ana", Role: roleEditor}, time.Hour)
	require.NoError(t, err)
	exp := testClock().Add(time.Hour).Unix()
	claims := func(body string) string {
		filled := strings.ReplaceAll(body, "EXP", strconv.FormatInt(exp, 10))
		return filled
	}

	for _, tt := range []struct {
		name  string
		token string
		want  error
	}{
		{"none", "", errNoCredential},
		{"signed with another key", foreign, errInvalidCredential},
		{"its claims altered", parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"tenant":"globex","sub":"ana","role":"editor","exp":`+strconv.FormatInt(exp, 10)+`}`)) + "." + parts[2], errInvalidCredential},
		{"its MAC altered", parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(make([]byte, 32)), errInvalidCredential},
		{"a MAC that is not base64url", parts[0] + "." + parts[1] + ".%%%", errInvalidCredential},
		{"another version", "v2." + parts[1] + "." + parts[2], errInvalidCredential},
		{"too few parts", parts[0] + "." + parts[1], errInvalidCredential},
		{"too many parts", valid + ".x", errInvalidCredential},
		{"longer than its bound", "v1." + strings.Repeat("a", maxTokenLen) + ".x", errInvalidCredential},
		{"an unknown claim", signedClaims(tok, claims(`{"tenant":"acme","sub":"ana","role":"editor","exp":EXP,"admin":true}`)), errInvalidCredential},
		{"claims that are not JSON", signedClaims(tok, `tenant=acme`), errInvalidCredential},
		{"no tenant", signedClaims(tok, claims(`{"sub":"ana","role":"editor","exp":EXP}`)), errInvalidCredential},
		{"a tenant outside the alphabet", signedClaims(tok, claims(`{"tenant":"Acme","sub":"ana","role":"editor","exp":EXP}`)), errInvalidCredential},
		{"a tenant past its bound", signedClaims(tok, claims(`{"tenant":"`+strings.Repeat("a", maxNameLen+1)+`","sub":"ana","role":"editor","exp":EXP}`)), errInvalidCredential},
		{"no user", signedClaims(tok, claims(`{"tenant":"acme","role":"editor","exp":EXP}`)), errInvalidCredential},
		{"an unknown role", signedClaims(tok, claims(`{"tenant":"acme","sub":"ana","role":"admin","exp":EXP}`)), errInvalidCredential},
		{"no expiry", signedClaims(tok, `{"tenant":"acme","sub":"ana","role":"editor"}`), errExpiredCredential},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tok.verify(tt.token)
			require.ErrorIs(t, err, tt.want)
		})
	}
}

// A server without a signing key verifies and mints nothing; a key that is
// not hex, or shorter than HMAC-SHA256's output, is refused.
func TestTokens_TheSigningKey(t *testing.T) {
	none, err := newTokens("", testClock)
	require.NoError(t, err)
	_, err = none.verify("v1.a.b")
	require.ErrorIs(t, err, errNoSigningKey)
	_, err = none.verify("")
	require.ErrorIs(t, err, errNoCredential, "a request without a token is told it needs one")
	_, err = none.mint(principal{Tenant: "acme", User: "ana", Role: roleEditor}, time.Hour)
	require.ErrorIs(t, err, errNoSigningKey)

	_, err = newTokens("not hex", testClock)
	require.ErrorContains(t, err, "auth.signing_key: decoding hex")
	_, err = newTokens(strings.Repeat("ab", minSigningKeyBytes-1), testClock)
	require.ErrorContains(t, err, "auth.signing_key: 31 bytes, at least 32")
}

// mint refuses a principal no token may name and a lifetime that is not
// positive.
func TestTokens_MintRefuses(t *testing.T) {
	tok := testTokens(t)
	for _, tt := range []struct {
		name string
		p    principal
		ttl  time.Duration
		want string
	}{
		{"no tenant", principal{User: "ana", Role: roleEditor}, time.Hour, `tenant ""`},
		{"a user outside the alphabet", principal{Tenant: "acme", User: "Ana Lee", Role: roleEditor}, time.Hour, `user "Ana Lee"`},
		{"an unknown role", principal{Tenant: "acme", User: "ana", Role: "admin"}, time.Hour, `role "admin"`},
		{"no lifetime", principal{Tenant: "acme", User: "ana", Role: roleEditor}, 0, "ttl 0s is not positive"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tok.mint(tt.p, tt.ttl)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// The bearer credential of an Authorization header, its scheme in any
// case; any other header holds none.
func TestBearerToken(t *testing.T) {
	for header, want := range map[string]string{
		"Bearer v1.a.b":   "v1.a.b",
		"bearer v1.a.b":   "v1.a.b",
		"BEARER  v1.a.b ": "v1.a.b",
		"Basic YWJj":      "",
		"Bearer":          "",
		"":                "",
	} {
		assert.Equal(t, want, bearerToken(header), "%q", header)
	}
}
