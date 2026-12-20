//go:build unit

package state

import (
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
