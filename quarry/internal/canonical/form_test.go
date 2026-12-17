//go:build unit

package canonical

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A text inForm takes is the form documentForm gives it, and a document
// quarry stored, as documentForm spells it, is taken unless a string of it
// holds an escape.
func TestInForm_IsDocumentFormsFixedPoint(t *testing.T) {
	deep := strings.Repeat("[", scannedDepth+1) + strings.Repeat("]", scannedDepth+1)
	for _, tc := range []struct {
		name, text string
		taken      bool
	}{
		{"an object", `{"a":1,"b":[true,false,null],"c":{"x":-2.5,"y":"z"}}`, true},
		{"empty values", `{"":{},"a":[],"b":""}`, true},
		{"a string", `"a b"`, true},
		{"a null", `null`, true},
		{"numbers", `[0,10,-10,0.001,1e-7,1e+101,9007199254740993,0.12345678901234567891]`, true},
		{"an integer of more digits than its zeros are padded to", `[` + strings.Repeat("9", maxPaddedZeros+1) + `]`, true},
		{"characters past ASCII", `{"é":"日本","€":"😀` + "\x7f" + `"}`, true},
		{"nested as deep as it is scanned", deep, true},
		{"nested deeper", "[" + deep + "]", false},
		{"members out of order", `{"b":1,"a":2}`, false},
		{"nested members out of order", `[{"a":{"b":1,"a":2}}]`, false},
		{"a duplicated member", `{"a":1,"a":2}`, false},
		{"names UTF-8 and UTF-16 order apart", `{"` + "\uff61" + `":1,"` + "\U0001F600" + `":2}`, true},
		{"names UTF-16 and UTF-8 order apart", `{"` + "\U0001F600" + `":1,"` + "\uff61" + `":2}`, false},
		{"a space", `{"a": 1}`, false},
		{"a space around", ` 1`, false},
		{"a newline after", "1\n", false},
		{"a fraction of zeros", `[1.0]`, false},
		{"an exponent", `[1e2]`, false},
		{"a negative zero", `[-0]`, false},
		{"an exponent without its sign", `[1e101]`, false},
		{"an integer padded past its zeros", `[1` + strings.Repeat("0", maxPaddedZeros+1) + `]`, false},
		{"an escape", `"a\nb"`, false},
		{"an escape of nothing", `"` + "\\" + `u0041"`, false},
		{"a character escaped for HTML", `"<"`, false},
		{"a line separator", `"` + "\u2028" + `"`, false},
		{"a paragraph separator", `"` + "\u2029" + `"`, false},
		{"a control character", "\"\x01\"", false},
		{"invalid UTF-8", "\"\xff\"", false},
		{"nothing", ``, false},
		{"a word", `nul`, false},
		{"a minus", `-`, false},
		{"a leading zero", `[01]`, false},
		{"a leading zero below one", `[-01]`, false},
		{"two points", `[1.2.3]`, false},
		{"a sum", `[1+1]`, false},
		{"a point at the end", `[1.]`, false},
		{"two values", `1 2`, false},
		{"text after a value", `{}x`, false},
		{"an open object", `{"a":1`, false},
		{"an open object after a comma", `{"a":1,`, false},
		{"an object closed after a comma", `{"a":1,}`, false},
		{"an open array", `[1`, false},
		{"an array closed after a comma", `[1,]`, false},
		{"an open string", `"a`, false},
		{"a name of no string", `{1:2}`, false},
		{"a member of no value", `{"a"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.taken, inForm(tc.text))
			form, err := documentForm(tc.text)
			if tc.taken {
				require.NoError(t, err)
				assert.Equal(t, tc.text, form)
				return
			}
			if err == nil && !strings.Contains(form, "\\") && len(form) < len(deep) {
				assert.NotEqual(t, tc.text, form)
				assert.True(t, inForm(form), "its form %s is taken", form)
			}
		})
	}
}
