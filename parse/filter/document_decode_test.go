//go:build unit

package filter

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse/core"
)

// DecodeDocument accepts the text encoding/json's Decoder decodes and
// refuses the rest, and its entries hold what the Decoder decodes: the
// same members, elements, strings and numbers, an object's members sorted
// by key, a duplicated key's last value kept.
func TestDecodeDocument_ReadsAsEncodingJSON(t *testing.T) {
	long := strings.Repeat("k", math.MaxUint16+1)
	for _, text := range []string{
		`{"n": 1.50, "tags": ["a"]}`,
		` {"a" : [ 1 , { } , [ ] ] , "b" : { "c" : null } } `,
		`null`, `true`, `false`, `0`, `-0`, `1e2`, `1E+2`, `-1.5e-3`, `12345678901234567890`, `1e400`, `1e-400`,
		`"a` + esc("00e9") + `\n\"\\\/\b\f\r\t"`, `"` + esc("d83d") + esc("de00") + `"`, `"` + esc("d83d") + `"`,
		`"` + esc("de00") + `x"`, `"` + esc("d83d") + esc("0041") + `"`, `"` + esc("D83D") + esc("DE00") + `"`,
		"\"\xff\"", "\"a\xc3\"", "\"\xed\xa0\x80\"", "\"\xe2\x82\xac\"",
		`{"b":1,"a":2,"b":3}`, `{"b":1,"a":2,"b":{"x":1}}`, `{"a` + esc("0062") + `":1,"ab":2}`, "{\"\xff\":1}",
		`{"` + long + `":1,"a":2}`, `{"` + long + esc("0041") + `":1}`,
		`[1,2] trailing`, `{"a":1}{"b":2}`, `1 2`, "1\n", "\t\"a\"\r\n",
		`1x`, `"a"x`, `truex`, `nul`, `[1,]`, `[,1]`, `{"a":1,}`, `{"a"}`, `{"a":}`, `{1:2}`, `{"a" 1}`, `[1 2]`,
		`01`, `-01`, `1.`, `.1`, `-`, `1e`, `1e+`, `+1`, `[`, `{"a":`, `"abc`, "\"\x01\"", `"\x"`,
		`"` + esc("12") + `"`, `"` + esc("12g4") + `"`,
		"\xef\xbb\xbf{}", "\xc2\xa01", "1\xc2\xa0", `]`, `}`,
		strings.Repeat("[", maxDocumentDepth) + strings.Repeat("]", maxDocumentDepth),
		strings.Repeat("[", maxDocumentDepth+1) + strings.Repeat("]", maxDocumentDepth+1),
		strings.Repeat(`{"a":`, maxDocumentDepth) + "1" + strings.Repeat("}", maxDocumentDepth),
		strings.Repeat(`{"a":`, maxDocumentDepth+1) + "1" + strings.Repeat("}", maxDocumentDepth+1),
	} {
		t.Run(label(text), func(t *testing.T) {
			want, wantErr := encodingJSON(text)
			for name, read := range map[string]func() (Document, error){
				"bytes":  func() (Document, error) { return DecodeDocument([]byte(text)) },
				"string": func() (Document, error) { return DecodeDocumentString(text) },
			} {
				doc, err := read()
				if wantErr != nil {
					require.Error(t, err, "%s: encoding/json refuses it: %v", name, wantErr)
					continue
				}
				require.NoError(t, err, name)
				assert.Equal(t, text, doc.Text(), name)
				assert.Equal(t, canonicalNumbers(want), entryTree(t, &doc, doc.root), name)
			}
		})
	}

	for _, text := range []string{"", " ", "\n\t", "null"} {
		doc, err := DecodeDocumentString(text)
		require.NoError(t, err, text)
		assert.Equal(t, nodeNull, doc.kindAt(doc.root), "%q is the JSON null document", text)
	}
}

// A number's entry holds its canonical decimal text, exactly, and the
// value core.CompareNumbers reads its literal as, so it compares with any
// number as its literal does.
func TestDecodeDocument_Numbers(t *testing.T) {
	probes := []any{
		int64(-1), int64(0), int64(1), int64(100), int64(math.MaxInt64), uint64(math.MaxUint64), 1.5, -0.0015, 1e300,
		json.Number("9007199254740992"), json.Number("9007199254740993"), json.Number("1e400"), json.Number("18446744073709551616"),
	}
	for _, text := range []string{
		"0", "-0", "-0.0", "1", "1.50", "1e2", "1E+2", "100e-2", "-1.5e-3", "1.5",
		"9007199254740993", "9007199254740993.0", "9.007199254740993e15",
		"9223372036854775807", "9223372036854775808", "-9223372036854775808", "-9223372036854775809",
		"18446744073709551615", "18446744073709551616", "123456789012345678901234567890",
		"1e300", "1e400", "-1e400", "1e-400", "0e99999999999", "1e99999999999",
		"1" + strings.Repeat("0", core.MaxDecimalDigits+100), "0." + strings.Repeat("0", core.MaxDecimalDigits+100) + "1",
	} {
		t.Run(label(text), func(t *testing.T) {
			doc, err := DecodeDocumentString(`[` + text + `]`)
			require.NoError(t, err)
			n := &doc.nodes[doc.nodes[doc.root].at]
			require.Equal(t, nodeNumber, n.kind)

			canonical, err := core.ParseDecimal(text)
			if err == nil {
				assert.Equal(t, canonical, doc.str(n), "the canonical decimal text")
				assert.NotZero(t, n.flags&numberDecimal)
			} else {
				assert.Equal(t, text, doc.str(n), "a number of no decimal text keeps its own")
				assert.Zero(t, n.flags&numberDecimal)
			}

			for _, p := range append(probes, json.Number(text)) {
				wantCmp, wantOK := core.CompareNumbers(json.Number(text), p)
				gotCmp, gotOK := core.CompareNumbers(n.number(), p)
				assert.Equal(t, wantOK, gotOK, "comparable with %v", p)
				assert.Equal(t, wantCmp, gotCmp, "compared with %v", p)
			}
		})
	}
}

// DecodeDocumentString reads its text in place: a document of no escaped
// string and no number written other than canonically holds nothing more.
func TestDecodeDocumentString_SharesText(t *testing.T) {
	text := `{"a":"x","b":[1,2.5,true],"c":{"d":null}}`
	doc, err := DecodeDocumentString(text)
	require.NoError(t, err)
	assert.Equal(t, unsafe.StringData(text), unsafe.StringData(doc.data), "the text is the Document's own")
	assert.Len(t, doc.data, len(text), "nothing is added to the text")

	escaped := `{"a":"x\ny","n":1.50}`
	doc, err = DecodeDocumentString(escaped)
	require.NoError(t, err)
	assert.Equal(t, escaped, doc.Text())
	i, ok := doc.path([]string{"a"})
	require.True(t, ok)
	assert.Equal(t, "x\ny", doc.str(&doc.nodes[i]))
	i, ok = doc.path([]string{"n"})
	require.True(t, ok)
	assert.Equal(t, "1.5", doc.str(&doc.nodes[i]), "1.5 is read within 1.50")
	assert.Len(t, doc.data, len(escaped)+len("x\ny"), "the arena holds the unescaped string alone")
}

// A Document compares as jsonb does, as core.JSONEqual, JSONContains and
// JSONHasKey compare the document encoding/json decodes, with a filter
// value's numbers as json.Number or as float64.
func TestDocument_ComparesAsDecodedJSON(t *testing.T) {
	texts := []string{
		`{"a":1,"b":[1,2,{"c":"x"}],"d":null,"e":true}`, `[1,"a",{"k":2},[3],null]`, `"a"`, `1.0`, `1`, `null`, `true`,
		`{}`, `[]`, `{"a":{"b":{"c":1e0}}}`, `{"n":9007199254740993}`, `{"n":9007199254740992}`, `{"n":1e400}`,
		`{"a":1.0}`, `{"b":[2]}`, `{"b":[{"c":"x"}]}`, `{"b":[[1]]}`, `[1]`, `[[3]]`, `[{"k":2.0}]`, `{"a":"1"}`, `{"d":null}`,
		`{"a":1,"a":2}`, `{"a":2}`, `["a","k"]`,
	}
	f := &FieldSchema{ExternalName: "doc", DataType: core.FieldTypeJSON}
	for _, text := range texts {
		tree, err := encodingJSON(text)
		require.NoError(t, err, text)
		doc, err := DecodeDocumentString(text)
		require.NoError(t, err, text)
		for _, needle := range texts {
			exact, err := encodingJSON(needle)
			require.NoError(t, err, needle)
			lits := []any{exact}
			var float any
			if json.Unmarshal([]byte(needle), &float) == nil { // 1e400 is no float64
				lits = append(lits, float)
			}
			for _, lit := range lits {
				for _, op := range []FilterOperator{OpEq, OpNe, OpContains} {
					want, wantErr := compareDocument(f, op, lit, tree)
					got, gotErr := compareDocument(f, op, lit, &doc)
					assert.Equal(t, wantErr, gotErr, "%s $%s %s", text, op, needle)
					assert.Equal(t, want, got, "%s $%s %s (%T)", text, op, needle, lit)
				}
			}
		}
		for _, key := range []string{"a", "k", "x", "1", ""} {
			want, wantErr := compareDocument(f, OpHasKey, key, tree)
			got, gotErr := compareDocument(f, OpHasKey, key, &doc)
			assert.Equal(t, wantErr, gotErr, "%s $has_key %q", text, key)
			assert.Equal(t, want, got, "%s $has_key %q", text, key)
		}
		_, err = compareDocument(f, OpHasKey, 1, &doc)
		assert.Error(t, err, "$has_key takes a string")
	}
}

// esc is the JSON escape of the UTF-16 code unit hex.
func esc(hex string) string { return `\` + "u" + hex }

// encodingJSON is text as encoding/json's Decoder decodes one value, its
// numbers as json.Number.
func encodingJSON(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var out any
	err := dec.Decode(&out)
	return out, err
}

// canonicalNumbers is v, a document encoding/json decoded, with each number
// as its canonical decimal text where it has one, as a Document holds it.
func canonicalNumbers(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = canonicalNumbers(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = canonicalNumbers(e)
		}
		return out
	case json.Number:
		canonical, err := core.ParseDecimal(string(x))
		if err != nil {
			return x
		}
		return json.Number(canonical)
	}
	return v
}

// entryTree is entry i as decoded JSON, built from the entries alone,
// checking that each object's members are sorted by key, once each, and
// found by member.
func entryTree(t *testing.T, d *Document, i uint32) any {
	n, ok := d.entry(i)
	if !ok {
		return nil
	}
	switch n.kind {
	case nodeNull:
		return nil
	case nodeFalse:
		return false
	case nodeTrue:
		return true
	case nodeNumber:
		return json.Number(d.str(n))
	case nodeString:
		return d.str(n)
	case nodeArray:
		out := make([]any, 0, n.n)
		for e := n.at; e < n.at+n.n; e++ {
			out = append(out, entryTree(t, d, e))
		}
		return out
	}
	members := d.nodes[n.at : n.at+n.n]
	assert.True(t, slices.IsSortedFunc(members, func(a, b node) int { return strings.Compare(d.key(&a), d.key(&b)) }), "members are sorted")
	out := make(map[string]any, n.n)
	for e := n.at; e < n.at+n.n; e++ {
		key := d.key(&d.nodes[e])
		_, dup := out[key]
		assert.False(t, dup, "member %q is held once", key)
		out[key] = entryTree(t, d, e)
		found, ok := d.member(i, key)
		assert.True(t, ok && found == e, "member %q is found", key)
	}
	return out
}

// label is a subtest's name for text, cut short.
func label(text string) string {
	const most = 40
	if len(text) > most {
		return fmt.Sprintf("%q (%d bytes)", text[:most], len(text))
	}
	if text == "" || !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' }) {
		return fmt.Sprintf("%q", text)
	}
	return text
}
