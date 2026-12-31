package msgpackjson

import (
	"bytes"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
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
	members   map[string]any
	node      struct{ Named map[string]node }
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

// even is zero for any even number, by its own method.
type even int

func (n even) IsZero() bool {
	zero := n%2 == 0
	return zero
}

// closed is zero when its method, on the pointer alone, says so.
type closed struct{ Open bool }

func (c *closed) IsZero() bool {
	zero := !c.Open
	return zero
}

type zeroRules struct {
	Even       even       `json:"even,omitzero"`
	Odd        even       `json:"odd,omitzero"`
	EvenPtr    *even      `json:"even_ptr,omitzero"`
	OddPtr     *even      `json:"odd_ptr,omitzero"`
	NilPtr     *even      `json:"nil_ptr,omitzero"`
	Closed     closed     `json:"closed,omitzero"`
	Open       closed     `json:"open,omitzero"`
	Interface  zeroer     `json:"interface,omitzero"`
	HoldsNil   zeroer     `json:"holds_nil,omitzero"`
	HoldsOdd   zeroer     `json:"holds_odd,omitzero"`
	Either     []int      `json:"either,omitempty,omitzero"`
	EitherEven even       `json:"either_even,omitempty,omitzero"`
	EitherOdd  even       `json:"either_odd,omitempty,omitzero"`
	NilSlice   []int      `json:"nil_slice,omitzero"`
	EmptySlice []int      `json:"empty_slice,omitzero"`
	Array      [2]int     `json:"array,omitempty"`
	NoArray    [0]int     `json:"no_array,omitempty"`
	Struct     struct{}   `json:"struct,omitempty"`
	Marshaler  zeroerText `json:"marshaler,omitzero"`
}

type zeroerText struct{ even }

func (zeroerText) MarshalText() ([]byte, error) {
	text := []byte("text")
	return text, nil
}

// orNil has text even as a nil pointer.
type orNil struct{ S string }

func (o *orNil) MarshalText() ([]byte, error) {
	if o == nil {
		text := []byte("nil")
		return text, nil
	}
	text := []byte(o.S)
	return text, nil
}

type orNilJSON struct{ S string }

func (o *orNilJSON) MarshalJSON() ([]byte, error) {
	if o == nil {
		document := []byte(`"nil"`)
		return document, nil
	}
	document, err := json.Marshal(o.S)
	return document, err
}

// appended has text only through encoding.TextAppender, which some releases
// of encoding/json look for.
type appended struct{ S string }

func (a appended) AppendText(text []byte) ([]byte, error) {
	text = append(text, "appended:"+a.S...)
	return text, nil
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

type tagOptions struct {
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
	unordered := map[string]any{"none": nil, "inner": map[string]any{"y": 1.0, "x": map[string]string{"q": "1", "p": "2"}}}
	for i := range 40 {
		unordered[fmt.Sprintf("%d", i*7919%1000)] = i
	}
	values := []any{
		new(true), new("plain"), new(""), new("quote\" <&>   \x00\x1f é 😀"), &long,
		new(0), new(-1), new(127), new(128), new(-32), new(-33), new(-129), new(-32769), new(math.MinInt64), new(math.MaxInt64),
		new(uint64(math.MaxUint64)), new(uint32(math.MaxUint32)), new(uint16(256)),
		new(0.1), new(1e21), new(1e-7), new(123456789.125), new(math.MaxFloat64), new(float32(0.1)), new(float32(3.4e38)), new(float32(16777216)),
		&scalars{
			true, -1, -2, -300, -70000, -5e9, 1, 2, 300, 70000, 5e9, 1.25, 2.5, "s", []byte("bytes"),
			[]any{nil, true, "x", map[string]any{"b": 1, "a": []any{}}}, "12.5", json.RawMessage(`{"raw": [1, 2.5, "x"]}`), at, &one,
		},
		new(scalars),
		&tagOptions{Skip: "skipped", Quoted: 42, QuotedPtr: &half, QuotedStr: "a\"b", QuotedOK: true, QuotedNum: "7", unused: 1},
		&tagOptions{Empty: "x", EmptyList: []int{1}, EmptyMap: map[string]int{"a": 1}, EmptyPtr: &one, EmptyAny: 1, ZeroTime: at, ZeroPair: Exported{Own: 1}, QuotedNum: "1"},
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
		&unordered, &map[text]string{"b": "2", "a": "1"}, &map[string]int{"\xff": 1, "\U0001F600": 2, "\uffee": 3, "<": 4, "a": 5, "": 6, "A": 7}, &labels{}, new(labels), new(map[string]any), &map[string]string{"": "empty", "é": "accent", "z": "\xff"},
		&struct {
			Any  members
			Text labels
		}{members{"b": 1.0, "a": nil}, labels{"b": "2", "a": "1"}},
		// A map's elements have no address, so pointer methods don't count.
		&map[string]pointerText{"b": {"x"}, "a": {"y"}}, &map[string][1]pointerJSON{"a": {{"x"}}}, &map[string]struct{ P pointerText }{"a": {pointerText{"x"}}},
		&map[string]*pointerText{"a": {"x"}, "b": nil}, &map[string]node{"b": {Named: map[string]node{"d": {}, "c": {}}}, "a": {}},
		&zeroRules{
			Even: 2, Odd: 3, EvenPtr: new(even(2)), OddPtr: new(even(3)), Open: closed{Open: true}, HoldsNil: (*closed)(nil), HoldsOdd: even(3),
			Either: []int{}, EitherEven: 2, EitherOdd: 3, EmptySlice: []int{}, Marshaler: zeroerText{even: 1},
		},
		&struct {
			Text, NilText encoding.TextMarshaler
			JSON, NilJSON json.Marshaler
			Any, None     any
			Pointer       *orNil
		}{Text: &orNil{"x"}, NilText: (*orNil)(nil), JSON: &orNilJSON{"x"}, NilJSON: (*orNilJSON)(nil), Any: (*orNil)(nil)},
		&struct {
			U      uint8       `json:",string"`
			P      *uint64     `json:",string"`
			Number json.Number `json:",string"`
			S      string      `json:",string"`
		}{U: 200, P: new(uint64(math.MaxUint64)), S: "\b\f\n\r\t\"\\<>&\u2028\u2029\x00\xffé"},
		&struct{ A appended }{appended{"x"}}, &map[string]appended{"k": {"x"}},
		new(make([]int, 16)), new(make([]bool, 1<<16)), new(make([]any, 16)), new(strings.Repeat("s", 1<<16)), new(make([]byte, 300)),
		new(1000.0), new(float32(1000)), new(math.Copysign(0, -1)), new(-1e15), new(float64(1 << 53)), new(float64(1<<53 + 2)), new(float64(1 << 60)), new(-0x1p63), new(0x1p63), new(0x1p64), new(1e20), &[]any{1.0, 2.5, float32(3)},
	}
	return values
}

func typeName(value any) string {
	name := reflect.TypeOf(value).Elem().String()
	if len(name) > 40 {
		name = name[:40]
	}
	return name
}

// Every value has the document encoding/json gives it, byte for byte what
// carrying its text over makes.
func TestMarshalMatchesJSON(t *testing.T) {
	for _, value := range parityValues() {
		t.Run(typeName(value), func(t *testing.T) {
			// A value held directly in an interface has no address, so its
			// pointer methods don't count.
			for _, v := range []any{value, reflect.ValueOf(value).Elem().Interface()} {
				want, err := marshalThroughText(v)
				if err != nil {
					t.Fatal(err)
				}
				got, err := Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("document\n got %x\nwant %x", got, want)
				}
			}
		})
	}
}

// Every document decodes to the value encoding/json gives for its text,
// whichever codec wrote it.
func TestUnmarshalMatchesJSON(t *testing.T) {
	for _, value := range parityValues() {
		t.Run(typeName(value), func(t *testing.T) {
			document, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			target := reflect.TypeOf(value).Elem()
			want := reflect.New(target)
			wantErr := json.Unmarshal(document, want.Interface())
			for _, codec := range []*Codec{New(), New(WithBinaryTypes()), New(WithNumberTypes()), New(WithBinaryTypes(), WithNumberTypes())} {
				data, err := codec.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				got := reflect.New(target)
				gotErr := Unmarshal(data, got.Interface())
				if (gotErr != nil) != (wantErr != nil) {
					t.Fatalf("%+v: error %v, encoding/json %v", codec.options, gotErr, wantErr)
				}
				if codec.options.binaryTypes {
					// The timestamp extension has no zone.
					assertSameInstants(t, got.Interface(), want.Interface())
					continue
				}
				assertSameValue(t, got.Interface(), want.Interface())
			}
		})
	}
}

var rfc3339 = regexp.MustCompile(`"\d{4}-\d\d-\d\dT[^"]+"`)

func assertSameInstants(t *testing.T, got, want any) {
	t.Helper()
	inUTC := func(value any) string {
		document, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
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
		text := string(document)
		return text
	}
	gotText, wantText := inUTC(got), inUTC(want)
	if gotText != wantText {
		t.Errorf("value\n got %s\nwant %s", gotText, wantText)
	}
}

// TestUnmarshalOverHeldValues decodes documents that fit their targets, or
// don't, over targets that already hold values. The result and whether there
// was an error must be encoding/json's.
func TestUnmarshalOverHeldValues(t *testing.T) {
	documents := map[string][]string{
		"scalar": {`null`, `true`, `1`, `-1`, `1.5`, `1000.0`, `300`, `-300`, `5000000000`, `18446744073709551615`, `1e+300`, `"text"`, `"12"`, `""`, `"null"`, `[]`, `{}`, `[1,"x",null]`, `{"A":1}`},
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
					data, err := Marshal(json.RawMessage(document))
					if err != nil {
						t.Fatal(err)
					}
					gotErr := Unmarshal(data, got)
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

// assertSameValue compares two decoded values. Ones reflect.DeepEqual can't
// compare, such as time zones made separately, compare by their documents.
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
	if !sameNil || !bytes.Equal(gotText, wantText) {
		t.Errorf("value %s, encoding/json %s", gotText, wantText)
	}
}

// Go releases disagree on these spellings of a quoted number. The codec
// takes none of them.
func TestRefusesLooseQuotedNumbers(t *testing.T) {
	for _, literal := range []string{"+5", "Inf", "NaN", "0x1p4", "1_0"} {
		data, err := Marshal(map[string]string{"N": literal})
		if err != nil {
			t.Fatal(err)
		}
		var i struct {
			N int `json:",string"`
		}
		var f struct {
			N float64 `json:",string"`
		}
		intErr, floatErr := Unmarshal(data, &i), Unmarshal(data, &f)
		if intErr == nil || floatErr == nil {
			t.Errorf("%q: errors %v and %v", literal, intErr, floatErr)
		}
	}
}

func TestRefusesWhatJSONRefuses(t *testing.T) {
	type loop struct{ Next *loop }
	cycle := new(loop)
	cycle.Next = cycle
	list := make([]any, 1)
	list[0] = list
	object := make(map[string]any)
	object["self"] = object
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
		{"map cycle", object},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, wantErr := json.Marshal(tt.value)
			if wantErr == nil {
				t.Fatal("encoding/json accepts it")
			}
			for _, codec := range []*Codec{New(), New(WithBinaryTypes())} {
				data, err := codec.Marshal(tt.value)
				if err == nil {
					t.Fatalf("encoded as %x", data)
				}
			}
		})
	}
}

// A cycle of pointers alone opens no container, so the nesting bound never
// meets it.
func TestRefusesPointerOnlyCycle(t *testing.T) {
	var pointer any
	pointer = &pointer
	_, err := Marshal(pointer)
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
func TestReportsUnsettablePointers(t *testing.T) {
	value := selfEmbedded{Name: "outer", selfEmbedded: &selfEmbedded{Name: "inner"}}
	data, err := Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var raw json.RawMessage
	err = Unmarshal(data, &raw)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"Name":"outer","self":{"Name":"inner","self":null}}` {
		t.Fatalf("encoded %s", raw)
	}
	var got selfEmbedded
	err = Unmarshal(data, &got)
	if err == nil || got.Name != "outer" {
		t.Fatalf("decoded %+v, %v", got, err)
	}
}

// A failure in a type's own method reaches the caller.
func TestKeepsMethodErrors(t *testing.T) {
	_, err := Marshal(map[string]any{"a": []failingText{{}}})
	var marshaler *json.MarshalerError
	if !errors.Is(err, errText) || !errors.As(err, &marshaler) {
		t.Fatalf("error %v", err)
	}
	err = Unmarshal([]byte{codeNil}, struct{}{})
	_, ok := errors.AsType[*json.InvalidUnmarshalError](err)
	if !ok {
		t.Fatalf("error %v", err)
	}
}

// A mismatch names the Go field and the place in the document.
func TestTypeErrors(t *testing.T) {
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
		data, err := Marshal(json.RawMessage(tt.document))
		if err != nil {
			t.Fatal(err)
		}
		var order Order
		err = Unmarshal(data, &order)
		var mismatch *json.UnmarshalTypeError
		if !errors.As(err, &mismatch) {
			t.Fatalf("%s: error %v", tt.document, err)
		}
		if mismatch.Value != tt.value || mismatch.Field != tt.field {
			t.Errorf("%s: value %q in field %q, want %q in %q", tt.document, mismatch.Value, mismatch.Field, tt.value, tt.field)
		}
	}
}

// Names that match but for case are one name by Unicode's rules, and a field
// with the exact name goes first.
func TestFoldedNames(t *testing.T) {
	type target struct {
		Kelvin int `json:"kelvin"`
		Street int `json:"straße"`
		Upper  int `json:"ÅNGSTRÖM"`
		Exact  int `json:"ångström"`
		Snake  int `json:"snake_case"`
	}
	for _, document := range []string{
		`{"\u212aelvin":1}`, `{"KELVIN":1}`, `{"STRAßE":1}`, `{"STRASSE":1}`, `{"\u017ftraße":1}`, `{"ångström":1,"ÅNGSTRÖM":2}`, `{"Ångström":1}`,
		`{"\u212bngström":1}`, `{"snakecase":1}`, `{"SNAKE_CASE":1}`, `{"snake-case":1}`,
	} {
		data, err := Marshal(json.RawMessage(document))
		if err != nil {
			t.Fatal(err)
		}
		var got, want target
		err = json.Unmarshal([]byte(document), &want)
		if err != nil {
			t.Fatal(err)
		}
		err = Unmarshal(data, &got)
		if err != nil || got != want {
			t.Errorf("%s: decoded %+v, %v; encoding/json %+v", document, got, err, want)
		}
	}
}

// Go releases differ on the maps whose keys have no documented text. The
// package follows the one it runs on.
func TestUndocumentedMapKeys(t *testing.T) {
	for _, tt := range []struct {
		value    any
		document string
	}{
		{map[bool]int{true: 1}, `{"true":1}`},
		{map[float64]int{1.5: 1}, `{"1.5":1}`},
		{map[any]int{"a": 1}, `{"a":1}`},
		{map[[1]int]int{{1}: 1}, `{"[1]":1}`},
		{map[bool]int(nil), `null`},
		{map[bool]int{}, `{}`},
	} {
		t.Run(fmt.Sprintf("%T %s", tt.value, tt.document), func(t *testing.T) {
			want, wantErr := marshalThroughText(tt.value)
			got, gotErr := Marshal(tt.value)
			if (gotErr != nil) != (wantErr != nil) || !bytes.Equal(got, want) {
				t.Errorf("encoded %x, %v; encoding/json %x, %v", got, gotErr, want, wantErr)
			}
			data, err := Marshal(json.RawMessage(tt.document))
			if err != nil {
				t.Fatal(err)
			}
			held := reflect.New(reflect.TypeOf(tt.value))
			expected := reflect.New(reflect.TypeOf(tt.value))
			wantErr = json.Unmarshal([]byte(tt.document), expected.Interface())
			gotErr = Unmarshal(data, held.Interface())
			equal := reflect.DeepEqual(held.Interface(), expected.Interface())
			if (gotErr != nil) != (wantErr != nil) || !equal {
				t.Errorf("decoded %v, %v; encoding/json %v, %v", held.Elem(), gotErr, expected.Elem(), wantErr)
			}
		})
	}
}
