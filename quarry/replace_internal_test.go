//go:build unit

package quarry

import (
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// A held member carries the stored value when its column would compare
// the two equal, whatever the JSON spelling a client sends it back in.
func TestSameStoredValue_ComparesAsTheColumnDoes(t *testing.T) {
	typeOf := func(v any) core.TypeInfo {
		info := core.TypeOf(reflect.TypeOf(v))
		return info
	}
	for _, tc := range []struct {
		name         string
		t            core.TypeInfo
		stored, sent string
		same         bool
	}{
		{"text, as stored", typeOf(""), `"a"`, `"a"`, true},
		{"text, escaped", typeOf(""), `"A"`, `"A"`, true},
		{"text, in another case", typeOf(""), `"a"`, `"A"`, false},
		{"a boolean", typeOf(false), `true`, `true`, true},
		{"another boolean", typeOf(false), `true`, `false`, false},
		{"an integer, as stored", typeOf(int64(0)), `5`, `5`, true},
		{"an integer with a fraction of zero", typeOf(int64(0)), `5`, `5.0`, true},
		{"an integer in an exponent", typeOf(int64(0)), `5`, `50e-1`, true},
		{"an integer past a float's precision", typeOf(int64(0)), `9007199254740993`, `9007199254740992`, false},
		{"an integer spelled as a string", typeOf(int64(0)), `"5"`, `5`, true},
		{"an integer as text that is no number", typeOf(int64(0)), `5`, `"5/1"`, false},
		{"another integer", typeOf(int64(0)), `5`, `6`, false},
		{"a float with a fraction of zero", typeOf(float64(0)), `1`, `1.0`, true},
		{"a float in an exponent", typeOf(float64(0)), `150`, `1.5e2`, true},
		{"another float", typeOf(float64(0)), `1.5`, `1.25`, false},
		{"a number for text", typeOf(""), `"5"`, `5`, false},
		{"a decimal at another scale", typeOf(decimal.Decimal{}), `"1.50"`, `"1.5"`, true},
		{"a UUID in upper case", typeOf(uuid.UUID{}), `"0b5d0c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f"`, `"0B5D0C4E-1A2B-4C3D-8E9F-0A1B2C3D4E5F"`, true},
		{"another UUID", typeOf(uuid.UUID{}), `"0b5d0c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f"`, `"1b5d0c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f"`, false},
		{"a timestamp in another offset", typeOf(time.Time{}), `"2026-11-20T09:00:00Z"`, `"2026-11-20T10:00:00+01:00"`, true},
		{"another instant", typeOf(time.Time{}), `"2026-11-20T09:00:00Z"`, `"2026-11-20T09:00:01Z"`, false},
		{"a timestamp that is none", typeOf(time.Time{}), `"2026-11-20T09:00:00Z"`, `"yesterday"`, false},
		{"a document with its members in another order", typeOf(map[string]any{}), `{"a":1,"b":[true,null]}`, `{ "b": [true, null], "a": 1 }`, true},
		{"a document with a number at another scale", typeOf(map[string]any{}), `{"a":1}`, `{"a":1.0}`, false},
		{"another document", typeOf(map[string]any{}), `{"a":1}`, `{"a":2}`, false},
		{"an array of UUIDs in upper case", typeOf([]uuid.UUID{}), `["0b5d0c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f"]`, `["0B5D0C4E-1A2B-4C3D-8E9F-0A1B2C3D4E5F"]`, true},
		{"an array in another order", typeOf([]string{}), `["a","b"]`, `["b","a"]`, false},
		{"null for a value", typeOf(""), `"a"`, `null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			same, err := sameStoredValue(tc.t, []byte(tc.stored), []byte(tc.sent))
			require.NoError(t, err)
			assert.Equal(t, tc.same, same)
		})
	}
}

// A stored value that is no JSON is the provider's defect, not the
// request's: it fails the comparison rather than refusing the body.
func TestSameStoredValue_RefusesAStoredValueThatIsNoJSON(t *testing.T) {
	_, err := sameStoredValue(core.TypeOf(reflect.TypeFor[string]()), []byte(`{`), []byte(`"a"`))
	require.Error(t, err)
}
