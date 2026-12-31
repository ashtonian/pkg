package msgpackjson

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// everything is a target that uses every kind of plan.
type everything struct {
	ID      testID             `json:"id"`
	Null    nullableID         `json:"null"`
	At      time.Time          `json:"at"`
	Blob    []byte             `json:"blob"`
	List    []int              `json:"list"`
	Array   [2]float64         `json:"array"`
	Map     map[string]*string `json:"map"`
	Levels  map[level]uint8    `json:"levels"`
	Any     any                `json:"any"`
	Raw     json.RawMessage    `json:"raw"`
	Money   *money             `json:"money"`
	Quoted  int                `json:"quoted,string"`
	Number  json.Number        `json:"number"`
	OK      bool               `json:"ok"`
	Nested  *everything        `json:"nested"`
	Strings []string           `json:"strings"`
}

func sampleEverything() everything {
	name := strings.Repeat("long text ", 4)
	value := everything{
		ID: testID{1, 2, 3}, Null: nullableID{ID: testID{4}, Valid: true}, At: time.Unix(1700000000, 5).UTC(), Blob: []byte{1, 2, 3},
		List: []int{1, -200, 70000}, Array: [2]float64{1.5, 2}, Map: map[string]*string{"a": &name, "b": nil}, Levels: map[level]uint8{1: 2, 3: 4},
		Any: map[string]any{"x": []any{1, "two", nil}, "y": 2.5}, Raw: json.RawMessage(`{"r":[true]}`), Money: &money{1, 2},
		Quoted: 5, Number: "12", OK: true, Strings: []string{"s", ""},
	}
	nested := value
	value.Nested = &nested
	return value
}

func decodeTargets() []any {
	targets := []any{new(everything), new(any), new(json.RawMessage), new(map[string]any), new([]everything)}
	return targets
}

// A document cut short anywhere is an error, and changes nothing.
func TestDecodeRefusesEveryTruncation(t *testing.T) {
	for _, codec := range []*Codec{New(), New(WithBinaryTypes())} {
		data, err := codec.Marshal(sampleEverything())
		if err != nil {
			t.Fatal(err)
		}
		for end := range data {
			target := everything{Quoted: 7}
			err = Unmarshal(data[:end], &target)
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("%d of %d bytes: error %v", end, len(data), err)
			}
			if target.Quoted != 7 || target.List != nil {
				t.Fatalf("%d of %d bytes changed the target", end, len(data))
			}
		}
	}
}

// Every byte of a document replaced by each format byte, and by the ends of
// the ranges around them, either decodes or is an error, into any kind of
// target.
func TestDecodeSurvivesEveryByteChange(t *testing.T) {
	replacements := []byte{0, 1, codePositiveHigh, codeFixMap, codeFixMapHigh, codeFixArray, codeFixArrayHigh, codeFixString, codeFixStringHigh, codeNegativeLow, 0xff}
	for code := codeNil; code < codeNegativeLow; code++ {
		replacements = append(replacements, byte(code))
	}
	value := sampleEverything()
	value.Nested = nil // the same bytes again
	data, err := New(WithBinaryTypes()).Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	for kind, target := range decodeTargets() {
		t.Run(typeName(target), func(t *testing.T) {
			refused := 0
			for i, original := range data {
				for _, replacement := range replacements {
					data[i] = replacement
					err := Unmarshal(data, decodeTargets()[kind])
					if err != nil {
						refused++
					}
				}
				data[i] = original
			}
			if refused == 0 {
				t.Error("no change was refused")
			}
		})
	}
}

// A head that promises more than the document holds is refused before
// anything is allocated for it.
func TestDecodeDoesNotTrustLengths(t *testing.T) {
	for _, tt := range []struct {
		name string
		data []byte
	}{
		{"array", []byte{codeArray32, 0xff, 0xff, 0xff, 0xff, 1}},
		{"map", []byte{codeMap32, 0xff, 0xff, 0xff, 0xff, 0xa1, 'a', 1}},
		{"string", []byte{codeString32, 0xff, 0xff, 0xff, 0xff, 'a'}},
		{"binary", []byte{codeBinary32, 0xff, 0xff, 0xff, 0xff, 1}},
		{"extension", []byte{codeExt32, 0xff, 0xff, 0xff, 0xff, timestampExtension, 1}},
		{"nested", []byte{0x91, codeArray32, 0x7f, 0xff, 0xff, 0xff, 1}},
		{"element count", append([]byte{codeArray16, 0, 9}, bytes.Repeat([]byte{codeNil}, 8)...)},
		{"member count", append([]byte{codeMap16, 0, 5}, bytes.Repeat([]byte{0xa0, codeNil}, 4)...)},
		{"claims that add up, arrays", nestedClaims(1000, codeArray32)},
		{"claims that add up, maps", nestedClaims(1000, codeMap32)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, target := range decodeTargets() {
				allocated := testing.AllocsPerRun(10, func() {
					err := Unmarshal(tt.data, target)
					if !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Errorf("%T: error %v", target, err)
					}
				})
				if allocated > 10 {
					t.Errorf("%T: %v allocations", target, allocated)
				}
			}
		})
	}
}

// nestedClaims nests depth array32 or map32 headers, a map's followed by an
// empty string key. Each header claims as many values as the bytes after it
// hold, so no claim is false by itself, but together they are far more than
// the document.
func nestedClaims(depth int, code byte) []byte {
	isMap := code == codeMap32
	level := 5
	if isMap {
		level = 6 // the header and its key
	}
	var data []byte
	for i := range depth {
		after := (depth-i)*level - 5
		claim := after
		if isMap {
			claim = after / 2 // a member is two values
		}
		data = append(data, code)
		data = binary.BigEndian.AppendUint32(data, uint32(claim))
		if isMap {
			data = append(data, 0xa0)
		}
	}
	return data
}

// A peer can repeat a key. The last value wins, over what the ones before it
// stored, and an earlier value that didn't fit is still an error.
func TestRepeatedKeysFollowJSON(t *testing.T) {
	for _, document := range []string{
		`{"a":1,"a":2}`, `{"A":1,"a":2}`, `{"a":1,"b":3,"a":2}`, `{"a":"x","a":2}`, `{"m":{"x":1},"m":{"y":2}}`,
		`{"p":{"A":1},"p":{"B":2}}`, `{"l":[1,2,3],"l":[4]}`, `{"v":{"x":1},"v":{"y":2}}`, `{"a":1,"a":null}`,
	} {
		t.Run(document, func(t *testing.T) {
			data, err := Marshal(orderedJSONDocument(document))
			if err != nil {
				t.Fatal(err)
			}
			var raw json.RawMessage
			err = Unmarshal(data, &raw)
			if err != nil || string(raw) != document {
				t.Fatalf("members changed: %s, %v", raw, err)
			}
			type target struct {
				A int            `json:"a"`
				B int            `json:"b"`
				M map[string]int `json:"m"`
				P pair           `json:"p"`
				L []int          `json:"l"`
				V any            `json:"v"`
			}
			for _, newTarget := range []func() any{
				func() any {
					v := new(target)
					return v
				},
				func() any {
					v := new(any)
					return v
				},
				func() any {
					v := new(map[string]any)
					return v
				},
			} {
				got, want := newTarget(), newTarget()
				wantErr := json.Unmarshal([]byte(document), want)
				gotErr := Unmarshal(data, got)
				if (gotErr != nil) != (wantErr != nil) {
					t.Fatalf("%T: error %v, encoding/json %v", got, gotErr, wantErr)
				}
				assertSameValue(t, got, want)
			}
		})
	}
}

func TestDecodeRefusesTimestampsWithoutJSON(t *testing.T) {
	for _, tt := range []struct {
		name string
		data []byte
	}{
		{"year 10000", []byte{codeExt8, 12, timestampExtension, 0, 0, 0, 0, 0, 0, 0, 0x3a, 0xff, 0xf4, 0x41, 0x80}},
		{"nanoseconds", []byte{codeExt8, 12, timestampExtension, 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0, 0, 0, 0}},
		{"five bytes", []byte{codeExt8, 5, timestampExtension, 0, 0, 0, 0, 0}},
		{"no bytes", []byte{codeExt8, 0, timestampExtension}},
		{"another type", []byte{codeFixExt4, 1, 0, 0, 0, 0}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var at time.Time
			err := Unmarshal(tt.data, &at)
			if err == nil {
				t.Fatalf("decoded %v", at)
			}
		})
	}
}

func TestDecodeNestingBound(t *testing.T) {
	type tree struct {
		Next *tree `json:"n"`
	}
	nested := func(depth int) []byte {
		data := bytes.Repeat([]byte{0x81, 0xa1, 'n'}, depth)
		data = append(data, codeNil)
		return data
	}
	var target tree
	err := Unmarshal(nested(maxJSONDepth), &target)
	if err != nil {
		t.Fatalf("at the bound: %v", err)
	}
	for _, depth := range []int{maxJSONDepth + 1, 1 << 20} {
		err = Unmarshal(nested(depth), &target)
		if !errors.Is(err, errNesting) {
			t.Fatalf("depth %d: error %v", depth, err)
		}
	}
}

// The place of an error is found in one walk of the document. A walk for
// each level of this one would take minutes.
func TestErrorPlaceInDeepDocument(t *testing.T) {
	type tree struct {
		Next *tree `json:"n"`
		Wide []int `json:"w"`
	}
	const depth = maxJSONDepth - 2
	data := bytes.Repeat([]byte{0x81, 0xa1, 'n'}, depth)
	data = append(data, 0x82, 0xa1, 'w', codeArray32, 0, 0x10, 0, 0)
	data = append(data, make([]byte, 1<<20)...)
	data = append(data, 0xa1, 'n', codeTrue)
	var target tree
	err := Unmarshal(data, &target)
	mismatch, ok := errors.AsType[*json.UnmarshalTypeError](err)
	if !ok {
		t.Fatalf("error %v", err)
	}
	want := strings.Repeat("n.", depth) + "n"
	if mismatch.Field != want {
		t.Fatalf("place %d long", len(mismatch.Field))
	}
}

// The codec reads JSON text itself; encoding/json decides what is valid.
func TestJSONTextMatchesEncodingJSON(t *testing.T) {
	base := `{"a" : [1, -2.5e+3, 0.1, "xé\\\n", true, false, null, {}, [ ]], "b":{"c":"é"}}`
	documents := []string{
		``, ` `, `null`, ` 1 `, `01`, `-`, `-0`, `1.`, `.5`, `1e`, `1e+`, `1E5`, `tru`, `nul`, `"`, `"\`, `"\u12`, `"\u12g4"`, `"\x"`, "\"\x01\"", "\"\xff\"", `"\ud800"`, `"\ud800A"`, `"\udc00\ud800"`,
		`"😀"`, `[`, `[1`, `[1,`, `[1,]`, `[,1]`, `{`, `{"a"`, `{"a":`, `{"a":1`, `{"a":1,`, `{"a":1,}`, `{a:1}`, `{1:1}`, `{"a" 1}`, `[1}`, `{"a":1]`, `1 1`, `[] []`, "\ufeff1", `"a" b`,
	}
	for i := range base {
		documents = append(documents, base[:i])
		for _, c := range []byte(`{}[]",:\0 x`) {
			changed := []byte(base)
			changed[i] = c
			documents = append(documents, string(changed))
		}
	}
	for _, document := range documents {
		var want, got any
		wantErr := json.Unmarshal([]byte(document), &want)
		data, gotErr := Marshal(orderedJSONDocument(document))
		if (gotErr != nil) != (wantErr != nil) {
			t.Fatalf("%q: error %v, encoding/json %v", document, gotErr, wantErr)
		}
		if gotErr != nil {
			continue
		}
		err := Unmarshal(data, &got)
		if err != nil {
			t.Fatalf("%q: %v", document, err)
		}
		assertSameValue(t, &got, &want)
	}
}

func TestUnmarshalRefusesWhatIsNoDocument(t *testing.T) {
	for _, tt := range []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"trailing value", []byte{codeNil, codeNil}},
		{"non-string map key", []byte{0x81, 0x01, codeNil}},
		{"invalid string", []byte{0xa1, 0xff}},
		{"invalid map key", []byte{0x81, 0xa1, 0xff, codeNil}},
		{"another extension", []byte{0xd4, 0x7f, 0x00}},
		{"reserved format", []byte{0xc1}},
		{"not a number", []byte{codeFloat64, 0x7f, 0xf8, 0, 0, 0, 0, 0, 1}},
		{"infinity", []byte{codeFloat32, 0x7f, 0x80, 0, 0}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, target := range decodeTargets() {
				err := Unmarshal(tt.data, target)
				if err == nil {
					t.Errorf("%T: accepted", target)
				}
			}
		})
	}
}

func TestMarshalNestingBound(t *testing.T) {
	var nested any
	for range maxJSONDepth {
		nested = []any{nested}
	}
	_, err := Marshal(nested)
	if err != nil {
		t.Fatalf("at the bound: %v", err)
	}
	for _, value := range []any{[]any{nested}, map[string]any{"n": nested}, map[string][]any{"n": {nested}}} {
		_, err = Marshal(value)
		if !errors.Is(err, errNesting) {
			t.Fatalf("%T: error %v", value, err)
		}
	}
}

// An error names the first byte of the value at fault.
func TestErrorPosition(t *testing.T) {
	for _, tt := range []struct {
		name string
		data []byte
		want string
	}{
		{"nesting", append(bytes.Repeat([]byte{0x91}, maxJSONDepth+1), codeNil), "byte 10000: nesting exceeds 10000"},
		{"element count", []byte{0x92, 1, 0x93, 1, 2}, "byte 2: truncated: unexpected EOF"},
		{"member count", []byte{0x92, 1, 0x82, 0xa1, 'a', 1}, "byte 2: truncated: unexpected EOF"},
		{"missing element", []byte{0x91}, "byte 0: truncated: unexpected EOF"},
		{"cut string", []byte{0x92, 1, 0xa3, 'a'}, "byte 2: truncated: unexpected EOF"},
		{"cut number", []byte{0x92, 1, codeUint32, 0}, "byte 2: truncated: unexpected EOF"},
		{"string", []byte{0x92, 1, 0xa2, 'a', 0xff}, "byte 2: invalid UTF-8 string"},
		{"key", []byte{0x92, 1, 0x81, 0xa1, 0xff, 1}, "byte 3: invalid UTF-8 string"},
		{"key type", []byte{0x92, 1, 0x81, 1, 1}, "byte 3: map key is not a JSON string"},
		{"extension", []byte{0x92, 1, codeFixExt1, 5, 0}, "byte 2: extension type 5 has no JSON form"},
		{"trailing", []byte{0x91, 1, 1}, "byte 2: trailing data"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var target any
			err := Unmarshal(tt.data, &target)
			got := fmt.Sprint(err)
			want := "msgpackjson: document at " + tt.want
			if got != want {
				t.Errorf("error %s, want %s", got, want)
			}
		})
	}
}
