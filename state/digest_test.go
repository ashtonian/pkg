//go:build unit

package state

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStateDigestRetainsNumericIdentityAcrossDocumentFormatting(t *testing.T) {
	one, err := JSONDigest([]byte(`{"size":9007199254740993,"identity":"one"}`))
	require.NoError(t, err)
	two, err := JSONDigest([]byte("{\n  \"identity\": \"one\",\n  \"size\": 9007199254740993\n}\n"))
	require.NoError(t, err)
	require.Equal(t, one, two)
	changed, err := JSONDigest([]byte(`{"size":9007199254740992,"identity":"one"}`))
	require.NoError(t, err)
	require.NotEqual(t, one, changed)
	for _, invalid := range [][]byte{nil, []byte(`{} {}`), []byte(`{"field":`), {'"', 0xff, '"'}} {
		_, err := JSONDigest(invalid)
		require.Error(t, err)
	}
}

// Documents the normal form would conflate with another are refused: a
// duplicate name, which parsers resolve differently, and an unpaired
// surrogate escape, which decoding replaces with U+FFFD.
func TestStateDigestRefusesAmbiguousDocuments(t *testing.T) {
	for _, ambiguous := range []string{`{"amount":1,"amount":1000}`, `{"a":{"b":1,"b":2}}`, `"\ud800"`} {
		_, err := JSONDigest([]byte(ambiguous))
		require.Error(t, err, ambiguous)
	}
	// Escape spellings of one string, and number spellings, keep their
	// documented results.
	escaped, err := JSONDigest([]byte(`"\u00e9"`))
	require.NoError(t, err)
	literal, err := JSONDigest([]byte(`"é"`))
	require.NoError(t, err)
	require.Equal(t, escaped, literal)
	one, err := JSONDigest([]byte(`1`))
	require.NoError(t, err)
	onePointZero, err := JSONDigest([]byte(`1.0`))
	require.NoError(t, err)
	require.NotEqual(t, one, onePointZero)
}

// Digests are stored and compared by later builds, so the normal form must
// not change with a Go release. Each digest was computed outside this package,
// as printf '%s' "$normal" | shasum -a 256.
func TestStateDigestNormalFormIsFixed(t *testing.T) {
	tests := []struct {
		name, document, normal, digest string
	}{
		{"members sorted, whitespace dropped", "{ \"b\": {\"d\": 3, \"c\": 2},\n\t\"a\": 1 }", `{"a":1,"b":{"c":2,"d":3}}`, "932875ab5b23eb47bb2711f951d85ba23eef4b50c3e2eb6b5f3f9b9ac1217c6b"},
		{"elements in order", `[3, 1, 2]`, `[3,1,2]`, "51bda7ab4e44726cde71fcb6e4b515357059bb6b6dd5146d1fc50f73f11678c6"},
		{"a letter escaped", `"\u00e9"`, `"é"`, "f2886017e9c7abacf804b54d64787dce2b611c9544ba21f3affdd126a6e50086"},
		{"a surrogate pair escaped", `"\ud83d\ude00"`, `"😀"`, "7a0c50b92434b015545fe93ab723db2d4b2cdd14a441405624a9ce8be29f1d5a"},
		{"HTML characters", `"<a href=&>"`, `"\u003ca href=\u0026\u003e"`, "cf907d8f2cd33ae0b5b4a37140f97cc108c50991690e7bea7547df037ca85078"},
		{"line separators", "\"\u2028\u2029\"", `"\u2028\u2029"`, "b36c0076c7e28a52a8a9cb89306b164f887df89d715680d7b1ca8a858a8f3d33"},
		{"control characters", `"\u0000\u0008\u000c\u000a\u000d\u0009\u001f"`, `"\u0000\b\f\n\r\t\u001f"`, "b9694468a0d951318040340d1b48b906c8b1566030dee40dc6dd0ae2a54c5683"},
		{"delete", `"\u007f"`, "\"\x7f\"", "6fe76740e12a93d5598fe685cb6ad3d3c94e44609065a56866b69647772026ec"},
		{"quote, backslash and slash", `"\u0022\u005c\/"`, `"\"\\/"`, "106814b96b4576ad5efb709458f6a5e1d0b0653cf234738e0ccc6c435bdef084"},
		{"escapes in member names", `{"\u00e9":2,"<":1}`, `{"\u003c":1,"é":2}`, "15e1aae0bf69d398712edce7938c580d5dfb27ea31637c9b0bbe5f8b343c3361"},
		{"numbers as written", `[1, 1.0, 1e0, 1E+2, -0, 9007199254740993]`, `[1,1.0,1e0,1E+2,-0,9007199254740993]`, "83f4688a3b4f57a8297f49866e050c5f520d87139e4d60cab220ba371a14f7f5"},
		{"other values", `[true, false, null, "", {}, []]`, `[true,false,null,"",{},[]]`, "ab4291926726cafddcab873d1b47c0986552a67af20a43a44ee291efd7fc8e22"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sum := sha256.Sum256([]byte(tt.normal))
			require.Equal(t, tt.digest, hex.EncodeToString(sum[:]), "the table's own digest")
			digest, err := JSONDigest([]byte(tt.document))
			require.NoError(t, err)
			require.Equal(t, tt.digest, digest)
		})
	}
}
