//go:build unit

package msgpack

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
)

// The types below cover the ways encoding/json finds a value's document.

type testID [16]byte

func (id testID) MarshalText() ([]byte, error) {
	text := appendUUID(nil, id)
	return text, nil
}

func (id *testID) UnmarshalText(text []byte) error {
	digits, err := hex.DecodeString(strings.ReplaceAll(string(text), "-", ""))
	if err != nil || len(digits) != len(id) {
		err = fmt.Errorf("parsing id %q", text)
		return err
	}
	copy(id[:], digits)
	return nil
}

// nullableID is an ID with its own JSON methods and a null.
type nullableID struct {
	ID    testID
	Valid bool
}

func (n nullableID) MarshalJSON() ([]byte, error) {
	if !n.Valid {
		data := []byte("null")
		return data, nil
	}
	data, err := json.Marshal(n.ID)
	return data, err
}

func (n *nullableID) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*n = nullableID{}
		return nil
	}
	n.Valid = true
	err := json.Unmarshal(data, &n.ID)
	return err
}

// hash is 16 bytes whose text is not a UUID's.
type hash [16]byte

func (h hash) MarshalText() ([]byte, error) {
	text := hex.AppendEncode(nil, h[:])
	return text, nil
}

func (h *hash) UnmarshalText(text []byte) error {
	_, err := hex.Decode(h[:], text)
	return err
}

type level int

func (l level) MarshalText() ([]byte, error) {
	text := fmt.Appendf(nil, "level-%d", int(l))
	return text, nil
}

func (l *level) UnmarshalText(text []byte) error {
	_, err := fmt.Sscanf(string(text), "level-%d", (*int)(l))
	return err
}

// pointerText writes itself as text only where it can be addressed.
type pointerText struct{ S string }

func (p *pointerText) MarshalText() ([]byte, error) {
	text := []byte("text:" + p.S)
	return text, nil
}

type pointerJSON struct{ S string }

func (p *pointerJSON) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(map[string]string{"pointer": p.S})
	return data, err
}

type money struct{ Units, Cents int64 }

func (m money) MarshalJSON() ([]byte, error) {
	data := fmt.Appendf(nil, ` { "amount" : "%d.%02d" , "list" : [ 1, -2.5e3, null, true , "é😀\n" ] } `, m.Units, m.Cents)
	return data, nil
}

func (m *money) UnmarshalJSON(data []byte) error {
	var document struct{ Amount string }
	err := json.Unmarshal(data, &document)
	if err != nil {
		return err
	}
	_, err = fmt.Sscanf(document.Amount, "%d.%d", &m.Units, &m.Cents)
	return err
}

type (
	names     []string
	labels    map[string]string
	text      string
	blob      []byte
	octet     uint8
	recursive struct {
		Name     string       `json:"name"`
		Children []*recursive `json:"children,omitempty"`
		Parent   *recursive   `json:"parent"`
	}
	base struct {
		ID   int    `json:"id"`
		Kind string `json:"kind"`
	}
	Deep struct {
		base
		Kind string `json:"kind"`
		Only string
	}
	Exported struct {
		Shared int `json:"shared"`
		Own    int `json:"own"`
	}
)

// newerTags has an option Go 1.27 added, which earlier releases ignore.
type newerTags struct {
	Name string `json:"name,case:ignore"`
	Size int    `json:"size"`
}

type selfEmbedded struct {
	Name          string
	*selfEmbedded `json:"self"`
}

type scalars struct {
	Bool   bool
	Int    int
	Int8   int8
	Int16  int16
	Int32  int32
	Int64  int64
	Uint   uint
	Uint8  uint8
	Uint16 uint16
	Uint32 uint32
	Uint64 uint64
	F32    float32
	F64    float64
	String string
	Bytes  []byte
	Any    any
	Number json.Number
	Raw    json.RawMessage
	Time   time.Time
	Ptr    *int
}

type options struct {
	Skip      string         `json:"-"`
	Empty     string         `json:"empty,omitempty"`
	EmptyList []int          `json:"empty_list,omitempty"`
	EmptyMap  map[string]int `json:"empty_map,omitempty"`
	EmptyPtr  *int           `json:"empty_ptr,omitempty"`
	EmptyAny  any            `json:"empty_any,omitempty"`
	ZeroTime  time.Time      `json:"zero_time,omitzero"`
	ZeroPair  Exported       `json:"zero_pair,omitzero"`
	Quoted    int64          `json:"quoted,string"`
	QuotedPtr *float64       `json:"quoted_ptr,string"`
	QuotedStr string         `json:"quoted_str,string"`
	QuotedOK  bool           `json:"quoted_ok,string"`
	QuotedNum json.Number    `json:"quoted_num,string"`
	unused    int
}

// parityValues returns values whose documents encoding/json and the codec
// must agree on, each a pointer.
func parityValues() []any {
	one, half := 1, 0.5
	at := time.Date(2026, 3, 4, 5, 6, 7, 891000000, time.FixedZone("", -5*3600))
	id := testID{0x01, 0x98, 0xa3, 0xc2, 0x7a, 0x1e, 0x7c, 0x00, 0x80, 0xff, 1, 2, 3, 4, 5, 6}
	long := strings.Repeat("abcdefgh", 40)
	wide := make(map[string]int)
	for i := range 40 {
		wide[fmt.Sprintf("key-%02d", i)] = i * i
	}
	tree := &recursive{Name: "root", Children: []*recursive{{Name: "leaf"}, {Name: "branch", Children: []*recursive{{Name: "twig"}}}}}
	values := []any{
		new(true), new("plain"), new(""), new("quote\" <&>   \x00\x1f é 😀"), &long,
		new(0), new(-1), new(127), new(128), new(-32), new(-33), new(-129), new(-32769), new(math.MinInt64), new(math.MaxInt64),
		new(uint64(math.MaxUint64)), new(uint32(math.MaxUint32)), new(uint16(256)),
		new(0.1), new(1e21), new(1e-7), new(123456789.125), new(math.MaxFloat64), new(float32(0.1)), new(float32(3.4e38)), new(float32(16777216)),
		&scalars{
			true, -1, -2, -300, -70000, -5e9, 1, 2, 300, 70000, 5e9, 1.25, 2.5, "s", []byte("bytes"),
			[]any{nil, true, "x", map[string]any{"b": 1, "a": []any{}}}, "12.50", json.RawMessage(`{"raw": [1, 2.5, "x"]}`), at, &one,
		},
		new(scalars),
		&options{Skip: "skipped", Quoted: 42, QuotedPtr: &half, QuotedStr: "a\"b", QuotedOK: true, QuotedNum: "7", unused: 1},
		&options{Empty: "x", EmptyList: []int{1}, EmptyMap: map[string]int{"a": 1}, EmptyPtr: &one, EmptyAny: 1, ZeroTime: at, ZeroPair: Exported{Own: 1}, QuotedNum: "1"},
		&Deep{base: base{ID: 1, Kind: "shadowed"}, Kind: "outer", Only: "x"},
		&struct {
			Exported
			Other struct {
				Shared string `json:"shared"`
			}
			Shared string
		}{Exported: Exported{Shared: 1, Own: 2}, Shared: "different name"},
		&struct{ *Exported }{},
		&struct{ *Exported }{&Exported{Own: 3}},
		&struct {
			Named Exported `json:"Exported"`
			base  `json:"base"`
		}{base: base{ID: 4}},
		new([]int), &[]int{}, &[]int{1, 2, 3}, &[][]string{{"a"}, nil, {}}, &names{"x", "y"}, &[3]int{1, 2, 3}, &[4]byte{1, 2, 3, 4}, &[]byte{},
		&blob{1, 2, 3}, &[]octet{1, 2, 3}, &[]level{1, 2}, &[]testID{id, {}}, &[]*testID{&id, nil}, &[]hash{{1, 2, 3}}, &[]nullableID{{ID: id, Valid: true}, {}},
		new(map[string]int), &map[string]int{}, &wide, &labels{"b": "2", "a": "1"}, &map[text]any{"k": 1.5}, &map[int]string{10: "ten", 9: "nine", -1: "minus"},
		&map[uint8]bool{200: true, 3: false}, &map[level]int{2: 1, 1: 2}, &map[testID]testID{id: id}, &map[string]map[string][]int{"x": {"y": {1}}},
		&map[string]any{"z": 1, "a": "x", "nested": map[string]any{"list": []any{1, "two", 3.5, nil}}},
		tree, &money{12, 34}, &[]money{{1, 2}}, &map[string]money{"m": {3, 4}}, &pointerText{"addressed"}, &[]pointerText{{"element"}}, &pointerJSON{"addressed"},
		&struct{ P *pointerJSON }{}, &struct{ P pointerText }{pointerText{"field"}},
		&at, &[]time.Time{{}, time.Unix(0, 0).UTC(), time.Unix(1<<34, 5).UTC(), time.Unix(-1, 999999999).UTC(), time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)},
		&struct {
			URL  *url.URL
			IP   net.IP
			Addr netip.Addr
			Big  *big.Int
			D    time.Duration
		}{IP: net.IPv4(192, 0, 2, 1), Addr: netip.MustParseAddr("2001:db8::1"), Big: big.NewInt(1 << 40), D: time.Second},
		new(struct{}), new(*struct{ A **int }),
		&struct {
			newerTags `json:"named"`
			Map       map[string]newerTags
		}{newerTags{Name: "a"}, map[string]newerTags{"m": {Name: "b"}}},
	}
	return values
}

// Numbers compare exactly, or as the float64 encoding/json makes of any
// number it has no type for.
const (
	exact     = 200
	asFloat64 = 53
)

// documentTokens lists a JSON text's tokens in order. A number stands as the
// value it has to precision bits, since 12.50 and 12.5, or 1000 and the
// 1000.0 the codec gives for a float, are one number.
func documentTokens(t *testing.T, document []byte, precision uint) []string {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.UseNumber()
	var tokens []string
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return tokens
		}
		if err != nil {
			t.Fatalf("%v in %s", err, document)
		}
		described := fmt.Sprintf("%T %v", token, token)
		number, ok := token.(json.Number)
		if ok {
			value, _, err := big.ParseFloat(string(number), 10, precision, big.ToNearestEven)
			if err != nil {
				t.Fatal(err)
			}
			described = value.Text('g', 40)
		}
		tokens = append(tokens, described)
	}
}

// assertSameDocument compares two JSON texts for the same members in the
// same order and the same values.
func assertSameDocument(t *testing.T, got, want []byte) {
	t.Helper()
	sameTokens := slices.Equal(documentTokens(t, got, exact), documentTokens(t, want, exact))
	if !sameTokens {
		t.Errorf("document\n got %s\nwant %s", got, want)
	}
}

func typeName(value any) string {
	name := reflect.TypeOf(value).Elem().String()
	if len(name) > 40 {
		name = name[:40]
	}
	return name
}

func TestCodecMatchesJSONDocuments(t *testing.T) {
	for _, value := range parityValues() {
		t.Run(typeName(value), func(t *testing.T) {
			// A value held directly in an interface has no address, so its
			// pointer methods don't count.
			for _, v := range []any{value, reflect.ValueOf(value).Elem().Interface()} {
				want, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				data, err := Codec.Encode(v)
				if err != nil {
					t.Fatal(err)
				}
				var got json.RawMessage
				err = Codec.Decode(data, &got)
				if err != nil {
					t.Fatal(err)
				}
				assertSameDocument(t, got, want)
			}
		})
	}
}

// Every document decodes to the value encoding/json gives for it, whichever
// codec wrote it: text, binary types, or JSON text carried over, where an
// integral float is an integer.
func TestCodecMatchesJSONValues(t *testing.T) {
	for _, value := range parityValues() {
		t.Run(typeName(value), func(t *testing.T) {
			document, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			want := reflect.New(reflect.TypeOf(value).Elem())
			wantErr := json.Unmarshal(document, want.Interface())
			wantText, err := json.Marshal(want.Interface())
			if err != nil {
				t.Fatal(err)
			}
			for _, source := range []struct {
				name  string
				codec httpx.Codec
				value any
			}{
				{"text", Codec, value},
				{"binary", New(WithBinaryTypes()), value},
				{"JSON text", Codec, json.RawMessage(document)},
			} {
				data, err := source.codec.Encode(source.value)
				if err != nil {
					t.Fatalf("%s: %v", source.name, err)
				}
				got := reflect.New(reflect.TypeOf(value).Elem())
				gotErr := Codec.Decode(data, got.Interface())
				if (gotErr != nil) != (wantErr != nil) {
					t.Fatalf("%s: error %v, encoding/json %v", source.name, gotErr, wantErr)
				}
				gotText, err := json.Marshal(got.Interface())
				if err != nil {
					t.Fatal(err)
				}
				if source.name == "binary" {
					// The timestamp extension has no zone.
					assertSameInstants(t, gotText, wantText)
					continue
				}
				assertSameDocument(t, gotText, wantText)
			}
		})
	}
}

var rfc3339 = regexp.MustCompile(`"\d{4}-\d\d-\d\dT[^"]+"`)

func assertSameInstants(t *testing.T, got, want []byte) {
	t.Helper()
	inUTC := func(document []byte) []byte {
		document = rfc3339.ReplaceAllFunc(document, func(quoted []byte) []byte {
			var at time.Time
			err := json.Unmarshal(quoted, &at)
			if err != nil {
				t.Fatal(err)
			}
			text, err := json.Marshal(at.UTC())
			if err != nil {
				t.Fatal(err)
			}
			return text
		})
		return document
	}
	assertSameDocument(t, inUTC(got), inUTC(want))
}

// TestCodecDecodesLikeJSON decodes documents that fit their targets, or
// don't, over targets that already hold values. The result and whether there
// was an error must be encoding/json's.
func TestCodecDecodesLikeJSON(t *testing.T) {
	documents := map[string][]string{
		"scalar": {`null`, `true`, `1`, `-1`, `1.5`, `1e3`, `300`, `-300`, `5000000000`, `18446744073709551615`, `1e300`, `"text"`, `"12"`, `""`, `"null"`, `[]`, `{}`, `[1,"x",null]`, `{"A":1}`},
		"struct": {
			`{"A":1,"B":2}`, `{"a":1,"b":2}`, `{"A":"x","B":2}`, `{"A":null,"B":null}`, `{"A":1,"C":{"deep":[1,2,{"x":null}]},"B":3}`, `{"B":1,"a":2,"A":3}`, `{"X":1}`, `{"x":null}`,
			`{"I":"5","U":"7","F":"1.5","B":"true","S":"\"s\"","N":12,"Q":"3"}`, `{"I":null,"U":null,"F":null,"B":null,"S":null,"N":null,"Q":null}`,
			`{"I":"null","U":"null","F":"null","B":"null","S":"null"}`, `{"I":5}`, `{"U":"300"}`, `{"F":"x"}`, `{"B":"yes"}`, `{"S":"bare"}`, `{"N":"12"}`, `{"N":"x"}`, `{"N":""}`, `{"Q":"x"}`,
			`{"I":" 5"}`, `{"I":""}`, `{"I":"007"}`, `{"F":"007"}`, `{"F":"0x10"}`, `{"F":"1e999"}`, `{"U":"-1"}`, `{"I":"1.5"}`, `{"B":" true"}`,
		},
		"list": {`[]`, `[1]`, `[1,2,3,4,5]`, `[null,2]`, `["x",2]`, `[{"A":1},{"B":2}]`, `[[1],[2]]`, `"AQID"`, `"not base64!"`, `"AQI"`, `[1,2,300]`, `{"0":1}`, `null`, `[{"a":9},null,{"b":8},{"a":7}]`},
		"map":  {`{"a":1}`, `{"1":1,"2":2}`, `{"x":{"A":1}}`, `{"a":{"A":5}}`, `{"a":null}`, `{"a":"x","b":2}`, `{"+5":1}`, `{"007":1}`, `{"300":1}`, `{"level-3":1}`, `{"":1}`, `{"1.0":1}`, `[]`, `null`, `{}`},
	}
	for group, texts := range documents {
		for i, target := range filledTargets()[group] {
			for _, document := range texts {
				t.Run(typeName(target)+" "+document, func(t *testing.T) {
					want, got := filledTargets()[group][i], filledTargets()[group][i]
					wantErr := json.Unmarshal([]byte(document), want)
					data, err := Codec.Encode(json.RawMessage(document))
					if err != nil {
						t.Fatal(err)
					}
					gotErr := Codec.Decode(data, got)
					if (gotErr != nil) != (wantErr != nil) {
						t.Fatalf("error %v, encoding/json %v", gotErr, wantErr)
					}
					assertSameValue(t, got, want)
				})
			}
		}
	}
}

type pair struct{ A, B int }

// filledTargets returns new pointers to values that already hold something,
// by the kind of document they suit.
func filledTargets() map[string][]any {
	type Embedded struct{ X int }
	type quoted struct {
		I int     `json:",string"`
		U *uint8  `json:",string"`
		F float64 `json:",string"`
		B bool    `json:",string"`
		S string  `json:",string"`
		N json.Number
		Q json.Number `json:",string"`
	}
	spare := []pair{{7, 7}, {7, 7}, {7, 7}, {7, 7}}
	shorter, empty := spare[:1:4], []pair{{7, 7}, {7, 7}}[:0]
	targets := map[string][]any{
		"scalar": {
			new(true), new(7), new(int8(7)), new(uint8(7)), new(uint64(7)), new(uintptr), new(7.5), new(float32(7.5)), new("kept"), new(text("kept")), new(json.Number("7")),
			new(new(7)), new(any), new(any("kept")), new(any(new(7))), new(any(new(new(7)))), new(any(&pair{7, 7})), new(any(pair{7, 7})), new(json.RawMessage(`7`)),
			&[]byte{7}, new(level(7)), new(error), new(fmt.Stringer(new(url.URL))), new(chan int), new(func()), &time.Time{}, &pair{7, 7}, &[2]int{7, 7},
		},
		"struct": {
			&pair{7, 7}, &struct{ *Embedded }{}, &struct{ *pair }{}, &struct{ *pair }{&pair{7, 7}}, &quoted{I: 7, U: new(uint8(7)), F: 7, B: true, S: "kept", N: "7", Q: "7"},
			new(any(&pair{7, 7})), new(map[string]any), new(map[string]int), &map[string]int{"A": 7, "kept": 7},
			&struct {
				A any
				B *int
			}{A: &pair{7, 7}, B: new(7)},
		},
		"list": {
			&[]int{7, 7, 7}, new([]int), &shorter, &empty, &[]*pair{{7, 7}, {7, 7}}, &[3]int{7, 7, 7}, &[2]pair{{7, 7}, {7, 7}}, &[0]int{},
			&[]byte{7, 7}, &[]octet{7}, &blob{7}, &[2]byte{7, 7}, &[]any{&pair{7, 7}}, new([][]int), new([]string), new(any),
		},
		"map": {
			new(map[string]int), &map[string]int{"a": 7, "kept": 7}, &map[string]*pair{"a": {7, 7}}, &map[string]pair{"a": {7, 7}}, &map[string]any{"a": &pair{7, 7}},
			new(map[int]int), new(map[uint8]int), new(map[level]int), new(map[text]any), new(map[string]string),
		},
	}
	return targets
}

// assertSameValue compares two decoded values as Go values or, where they
// hold numbers of different Go types, by their documents.
func assertSameValue(t *testing.T, got, want any) {
	t.Helper()
	equal := reflect.DeepEqual(got, want)
	if equal {
		return
	}
	gotText, gotErr := json.Marshal(got)
	wantText, wantErr := json.Marshal(want)
	if gotErr != nil || wantErr != nil {
		t.Fatalf("value %#v, encoding/json %#v", got, want)
	}
	sameNil := reflect.ValueOf(got).Elem().IsZero() == reflect.ValueOf(want).Elem().IsZero()
	sameTokens := slices.Equal(documentTokens(t, gotText, asFloat64), documentTokens(t, wantText, asFloat64))
	if !sameNil || !sameTokens {
		t.Errorf("value %s, encoding/json %s", gotText, wantText)
	}
}

// Go releases disagree on these spellings of a quoted number. The codec
// takes none of them.
func TestCodecRefusesLooseQuotedNumbers(t *testing.T) {
	for _, literal := range []string{"+5", "Inf", "NaN", "0x1p4", "1_0"} {
		data, err := Codec.Encode(map[string]string{"N": literal})
		if err != nil {
			t.Fatal(err)
		}
		var i struct {
			N int `json:",string"`
		}
		var f struct {
			N float64 `json:",string"`
		}
		intErr, floatErr := Codec.Decode(data, &i), Codec.Decode(data, &f)
		if intErr == nil || floatErr == nil {
			t.Errorf("%q: errors %v and %v", literal, intErr, floatErr)
		}
	}
}

func TestCodecRefusesWhatJSONRefuses(t *testing.T) {
	type loop struct{ Next *loop }
	cycle := new(loop)
	cycle.Next = cycle
	list := make([]any, 1)
	list[0] = list
	members := make(map[string]any)
	members["self"] = members
	for _, tt := range []struct {
		name  string
		value any
	}{
		{"channel", make(chan int)},
		{"function", func() {}},
		{"complex", complex(1, 2)},
		{"channel field", struct{ C chan int }{make(chan int)}},
		{"channel in any", []any{make(chan int)}},
		{"struct map key", map[struct{ A int }]int{{1}: 1}},
		{"not a number", math.NaN()},
		{"infinity in a field", struct{ F float32 }{float32(math.Inf(1))}},
		{"quoted infinity", struct {
			F float64 `json:",string"`
		}{math.Inf(-1)}},
		{"json.Number", json.Number("1x")},
		{"json.RawMessage", json.RawMessage(`{"a":}`)},
		{"json.RawMessage with two values", json.RawMessage(`1 2`)},
		{"empty json.RawMessage", json.RawMessage{}},
		{"MarshalJSON text", orderedJSONDocument(`{"a":1,}`)},
		{"MarshalText error", failingText{}},
		{"time", time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"pointer cycle", cycle},
		{"slice cycle", list},
		{"map cycle", members},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, wantErr := json.Marshal(tt.value)
			if wantErr == nil {
				t.Fatal("encoding/json accepts it")
			}
			for _, codec := range []httpx.Codec{Codec, New(WithBinaryTypes())} {
				data, err := codec.Encode(tt.value)
				if err == nil {
					t.Fatalf("encoded as %x", data)
				}
			}
		})
	}
}

// A cycle of pointers alone opens no container, so the nesting bound never
// meets it.
func TestCodecRefusesPointerOnlyCycle(t *testing.T) {
	var pointer any
	pointer = &pointer
	_, err := Codec.Encode(pointer)
	_, ok := errors.AsType[*json.UnsupportedValueError](err)
	if !ok {
		t.Fatalf("error %v", err)
	}
}

type failingText struct{}

var errText = errors.New("no text")

func (failingText) MarshalText() ([]byte, error) { return nil, errText }

// Reflection cannot set an unexported embedded pointer. Where the field has a
// name encoding/json panics on it; the codec reports it.
func TestCodecReportsUnsettablePointers(t *testing.T) {
	value := selfEmbedded{Name: "outer", selfEmbedded: &selfEmbedded{Name: "inner"}}
	data, err := Codec.Encode(value)
	if err != nil {
		t.Fatal(err)
	}
	var raw json.RawMessage
	err = Codec.Decode(data, &raw)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"Name":"outer","self":{"Name":"inner","self":null}}` {
		t.Fatalf("encoded %s", raw)
	}
	var got selfEmbedded
	err = Codec.Decode(data, &got)
	if err == nil || got.Name != "outer" {
		t.Fatalf("decoded %+v, %v", got, err)
	}
}

// A failure in a type's own method reaches the caller.
func TestCodecKeepsMethodErrors(t *testing.T) {
	_, err := Codec.Encode(map[string]any{"a": []failingText{{}}})
	var marshaler *json.MarshalerError
	if !errors.Is(err, errText) || !errors.As(err, &marshaler) {
		t.Fatalf("error %v", err)
	}
	err = Codec.Decode([]byte{codeNil}, struct{}{})
	_, ok := errors.AsType[*json.InvalidUnmarshalError](err)
	if !ok {
		t.Fatalf("error %v", err)
	}
}

// A mismatch names the Go field and the place in the document.
func TestCodecTypeErrors(t *testing.T) {
	type Line struct {
		Count int `json:"count"`
	}
	type Order struct {
		Lines []Line         `json:"lines"`
		Tags  map[string]int `json:"tags"`
	}
	for _, tt := range []struct {
		document, value, field string
	}{
		{`{"lines":[{"count":1},{"count":"x"}]}`, "string", "lines.1.count"},
		{`{"tags":{"a":1,"b/c":true}}`, "bool", "tags.b~1c"},
		{`{"lines":[{"count":1.5}]}`, "number 1.5", "lines.0.count"},
		{`{"lines":{}}`, "object", "lines"},
		{`[]`, "array", ""},
	} {
		data, err := Codec.Encode(json.RawMessage(tt.document))
		if err != nil {
			t.Fatal(err)
		}
		var order Order
		err = Codec.Decode(data, &order)
		var mismatch *json.UnmarshalTypeError
		if !errors.As(err, &mismatch) {
			t.Fatalf("%s: error %v", tt.document, err)
		}
		if mismatch.Value != tt.value || mismatch.Field != tt.field {
			t.Errorf("%s: value %q in field %q, want %q in %q", tt.document, mismatch.Value, mismatch.Field, tt.value, tt.field)
		}
	}
}
