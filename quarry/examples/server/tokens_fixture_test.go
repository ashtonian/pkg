//go:build unit || integration

package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// testSigningKey is the auth.signing_key every test server and token is
// signed with: 32 bytes of hex.
const testSigningKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

// testClock is the time every test token is minted and verified at.
func testClock() time.Time {
	minted := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	return minted
}

// testTokens signs and verifies with the test key on the test clock.
func testTokens(t *testing.T) *tokens {
	t.Helper()
	tok, err := newTokens(testSigningKey, testClock)
	require.NoError(t, err)
	return tok
}
