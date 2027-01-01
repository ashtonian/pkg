//go:build unit

package native

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx/codec/msgpack/internal/limit"
	"github.com/vmihailenco/msgpack/v5"
)

type tree struct {
	Name     string           `msgpack:"name"`
	Children []tree           `msgpack:"children"`
	Named    map[string]*tree `msgpack:"named"`
}

// pair writes two values in a row without a container, as the library lets a
// type do.
type pair struct {
	name  string
	count int
}

func (p pair) EncodeMsgpack(enc *msgpack.Encoder) error {
	err := enc.EncodeMulti(p.name, p.count)
	return err
}

func (p *pair) DecodeMsgpack(dec *msgpack.Decoder) error {
	err := dec.DecodeMulti(&p.name, &p.count)
	return err
}

// opaque is an extension whose payload is arbitrary bytes.
type opaque struct{ payload []byte }

func (o *opaque) MarshalMsgpack() ([]byte, error) { return o.payload, nil }

func (o *opaque) UnmarshalMsgpack(data []byte) error {
	o.payload = bytes.Clone(data)
	return nil
}

func extension32(payload []byte) []byte {
	data := []byte{0xc9}
	data = binary.BigEndian.AppendUint32(data, uint32(len(payload)))
	data = append(data, 5)
	data = append(data, payload...)
	return data
}

// inUnknownField makes value the one member of a map, under a name no struct
// here has. The value starts at byte 3.
func inUnknownField(value []byte) []byte {
	data := append([]byte{0x81, 0xa1, 'z'}, value...)
	return data
}

// A stack overflow ends the process, so each document is decoded in a child
// running this same test.
func TestUnmarshalRefusesDeepNesting(t *testing.T) {
	const childCase = "MSGPACK_NATIVE_NESTING_CASE"
	const size = 10 << 20 // what httpx reads of a response by default
	arrays := bytes.Repeat([]byte{0x91}, size-16)
	tests := []struct {
		name   string
		data   []byte
		target any
	}{
		{"arrays into any", arrays, new(any)},
		{"arrays into a struct's unknown field", inUnknownField(arrays), &tree{}},
		{"arrays into a raw message", arrays, &msgpack.RawMessage{}},
		{"maps into any", bytes.Repeat([]byte{0x81, 0xa0}, size/2), new(any)},
		{"maps as map keys", inUnknownField(bytes.Repeat([]byte{0x81}, size-16)), &tree{}},
		{"a recursive type", bytes.Repeat([]byte("\x81\xa8children\x91"), size/11), &tree{}},
		{"arrays in an extension read as a map", extension32(inUnknownField(arrays)), &map[string]any{}},
		{"extensions read as maps", bytes.Repeat([]byte{0x81, 0xa5, 'n', 'a', 'm', 'e', 'd', 0xd4, 5, 0x81, 0xa0}, size/11), &tree{}},
	}
	running := os.Getenv(childCase)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if running == tt.name {
				err := Unmarshal(tt.data, tt.target)
				refused := strings.Contains(fmt.Sprint(err), "nesting exceeds 10000")
				if !refused {
					t.Fatalf("error %v", err)
				}
				return
			}
			if running != "" {
				t.Skip("another case's child")
			}
			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestUnmarshalRefusesDeepNesting$")
			child.Env = append(os.Environ(), childCase+"="+tt.name)
			output, err := child.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %.300s", err, output)
			}
		})
	}
}

func TestUnmarshalNestingLimit(t *testing.T) {
	nested := func(depth int) []byte {
		data := append(bytes.Repeat([]byte{0x91}, depth-1), 0x90)
		return data
	}
	err := Unmarshal(nested(limit.MaxDepth), new(any))
	if err != nil {
		t.Fatal(err)
	}
	err = Unmarshal(nested(limit.MaxDepth+1), new(any))
	text := fmt.Sprint(err)
	if text != "msgpack: array at byte 10000: nesting exceeds 10000" {
		t.Fatalf("error %v", err)
	}
}

// Without the bounds the library allocates what these lengths claim, so they
// stay small enough for a failing run to survive.
func TestUnmarshalRefusesFalseLengths(t *testing.T) {
	headers := []struct {
		name string
		data []byte
	}{
		{"fixed array", []byte{0x93, 1}},
		{"array 16", []byte{0xdc, 0xff, 0xff, 1}},
		{"array 32", []byte{0xdd, 0x00, 0x20, 0x00, 0x00, 1}},
		{"fixed map", []byte{0x82, 0xa1, 'a', 1}},
		{"map 16", []byte{0xde, 0xff, 0xff, 0xa1, 'a', 1}},
		{"map 32", []byte{0xdf, 0x00, 0x20, 0x00, 0x00, 0xa1, 'a', 1}},
		{"fixed string", []byte{0xa5, 'a'}},
		{"string 8", []byte{0xd9, 0xff, 'a'}},
		{"string 16", []byte{0xda, 0xff, 0xff, 'a'}},
		{"string 32", []byte{0xdb, 0x00, 0x20, 0x00, 0x00, 'a'}},
		{"binary 8", []byte{0xc4, 0xff, 1}},
		{"binary 16", []byte{0xc5, 0xff, 0xff, 1}},
		{"binary 32", []byte{0xc6, 0x00, 0x20, 0x00, 0x00, 1}},
		{"fixed extension", []byte{0xd8, 0xff, 1}},
		{"extension 8", []byte{0xc7, 0xff, 0xff, 1}},
		{"extension 16", []byte{0xc8, 0xff, 0xff, 0xff, 1}},
		{"extension 32", []byte{0xc9, 0x00, 0x20, 0x00, 0x00, 0xff, 1}},
	}
	for _, header := range headers {
		kind := strings.Fields(strings.TrimPrefix(header.name, "fixed "))[0]
		targets := []any{new(any), new([]any), new([]string), new(map[string]any), new(map[string]string), new(map[int]int), new(string), new([]byte), new(time.Time), new(msgpack.RawMessage), &tree{}}
		for _, target := range targets {
			t.Run(fmt.Sprintf("%s into %T", header.name, target), func(t *testing.T) {
				checkRefusedLength(t, header.data, target, kind+" of length ", 0)
			})
		}
		t.Run(header.name+" in an unknown field", func(t *testing.T) {
			checkRefusedLength(t, inUnknownField(header.data), &tree{}, kind+" of length ", 3)
		})
	}

	t.Run("map in an extension", func(t *testing.T) {
		data := []byte{0xc7, 5, 5, 0xdf, 0x00, 0x20, 0x00, 0x00}
		checkRefusedLength(t, data, new(map[string]any), "map of length 2097152", 3)
	})

	// Each array claims no more than the bytes after it; together they claim
	// far more.
	t.Run("nested arrays", func(t *testing.T) {
		const values = 1 << 14
		var data []byte
		for range 1000 {
			data = append(data, 0xdd)
			data = binary.BigEndian.AppendUint32(data, values)
		}
		data = append(data, make([]byte, values)...)
		checkRefusedLength(t, data, new(any), "array of length 16384", 5)
	})
}

func checkRefusedLength(t *testing.T, data []byte, target any, what string, at int) {
	t.Helper()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := Unmarshal(data, target)
	runtime.ReadMemStats(&after)
	text := fmt.Sprint(err)
	place := fmt.Sprintf(" at byte %d: ", at)
	refused := strings.Contains(text, what) && strings.Contains(text, place)
	if !refused || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("error %v", err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	if allocated > 1<<20 {
		t.Errorf("allocated %d bytes for a %d-byte document", allocated, len(data))
	}
}

// Whatever the library makes of a document that breaks neither bound, the
// Unmarshal makes the same of it, so a caller can swap one for the other.
func TestUnmarshalMatchesLibrary(t *testing.T) {
	msgpack.RegisterExt(42, (*opaque)(nil))
	t.Cleanup(func() { msgpack.UnregisterExt(42) })

	type interned struct {
		Name string `msgpack:"name,intern"`
	}
	type arrayEncoded struct {
		A int
		B []string
	}
	type everything struct {
		Time  time.Time
		Bytes []byte
		Float float32
		Raw   msgpack.RawMessage
		Ext   *opaque
		Pairs []pair
		Any   any
		Tree  *tree
	}
	var names []interned
	for range 2 {
		for i := range 256 {
			names = append(names, interned{fmt.Sprintf("name %d", i)})
		}
	}
	// Payloads that would break both bounds if they were read as values.
	falseLength := &opaque{[]byte{0xdf, 0x00, 0x20, 0x00, 0x00}}
	deep := &opaque{bytes.Repeat([]byte{0x81}, 2*limit.MaxDepth)}
	manyExtensions := make([]*opaque, 2*limit.MaxDepth)
	manyPairs := make([][]pair, 2*limit.MaxDepth)
	for i := range manyExtensions {
		manyExtensions[i] = &opaque{[]byte{}}
		manyPairs[i] = []pair{{"a", i}, {"b", i}}
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 5, time.UTC)
	encoded := []struct {
		name    string
		value   any
		intoAny bool // the library can decode it without a type
	}{
		{"integers", []int64{0, 127, 128, 1 << 8, 1 << 16, 1 << 32, math.MaxInt64, -1, -32, -33, -129, -32769, math.MinInt64}, true},
		{"unsigned", []uint64{0, 255, 1 << 16, math.MaxUint64}, true},
		{"floats", []float64{0, -1.5, math.Inf(1), math.MaxFloat64}, true},
		{"times", []time.Time{at, at.Truncate(time.Second), time.Unix(1<<35, 1).UTC(), time.Unix(-1, 0).UTC()}, true},
		{"integer keys", map[int]string{1: "a", -200: "b"}, false},
		{"array keys", map[[2]int]bool{{1, 2}: true}, false},
		{"string lengths", []string{"", strings.Repeat("a", 31), strings.Repeat("a", 255), strings.Repeat("a", 65535), strings.Repeat("a", 65536)}, true},
		{"binary lengths", [][]byte{nil, {}, make([]byte, 255), make([]byte, 65535), make([]byte, 65536)}, true},
		{"array lengths", [][]bool{nil, {}, make([]bool, 15), make([]bool, 16), make([]bool, 65536)}, true},
		{"interned strings", names, false},
		{"opaque extensions", []*opaque{falseLength, deep, {make([]byte, 1)}, {[]byte{0x8f}}, {make([]byte, 16)}}, true},
		{"empty extensions", manyExtensions, true},
		{"two values without a container", manyPairs, false},
		{"trailing value", pair{"a", 1}, false},
		{"everything any can hold", map[string]any{
			"nil": nil, "bool": true, "int": -5, "wide int": int64(math.MinInt64), "uint": uint64(math.MaxUint64),
			"float32": float32(1.5), "float64": math.Pi, "string": "text", "binary": []byte{1, 2}, "time": at,
			"extension": falseLength, "list": []any{1, "two", []any{}, map[string]any{}},
			"map": map[string]any{"nested": map[string]any{"deeper": []any{nil, false}}},
		}, true},
		{"everything", everything{at, []byte{0xdd, 0xff}, 1.5, msgpack.RawMessage{0x92, 1, 0x81, 1, 2}, falseLength, []pair{{"a", 1}}, map[string]any{"list": []any{1, "two", nil}}, &tree{Name: "root", Children: []tree{{Name: "leaf"}}, Named: map[string]*tree{"x": {Name: "y"}}}}, false},
	}
	for _, tt := range encoded {
		t.Run(tt.name, func(t *testing.T) {
			data, err := Marshal(tt.value)
			if err != nil {
				t.Fatal(err)
			}
			checkSameAsLibrary(t, data, reflect.TypeOf(tt.value), true)
			checkSameAsLibrary(t, data, reflect.TypeFor[any](), tt.intoAny)
			checkSameAsLibrary(t, data, reflect.TypeFor[msgpack.RawMessage](), true)
			checkSameAsLibrary(t, inUnknownField(data), reflect.TypeFor[tree](), true)
		})
	}

	wire := []struct {
		name   string
		data   []byte
		target reflect.Type
		ok     bool
	}{
		{"every number width", []byte{0xdc, 0, 12, 1, 0xff, 0xcc, 1, 0xcd, 0, 1, 0xce, 0, 0, 0, 1, 0xcf, 0, 0, 0, 0, 0, 0, 0, 1, 0xd0, 1, 0xd1, 0, 1, 0xd2, 0, 0, 0, 1, 0xd3, 0, 0, 0, 0, 0, 0, 0, 1, 0xca, 0, 0, 0, 0, 0xcb, 0, 0, 0, 0, 0, 0, 0, 0}, reflect.TypeFor[any](), true},
		{"struct as an array", []byte{0x92, 1, 0x91, 0xa1, 'x'}, reflect.TypeFor[arrayEncoded](), true},
		{"map in an extension", []byte{0xc7, 4, 5, 0x81, 0xa1, 'a', 1}, reflect.TypeFor[map[string]any](), true},
		{"maps in extensions in a map", []byte{0x82, 0xa1, 'a', 0xd6, 5, 0x81, 0xa1, 'b', 1, 0xa1, 'c', 0xd6, 5, 0x81, 0xa1, 'd', 2}, reflect.TypeFor[map[string]map[string]int](), true},
		{"unknown extension skipped", inUnknownField([]byte{0xc7, 5, 5, 0xdd, 0x00, 0x20, 0x00, 0x00}), reflect.TypeFor[tree](), true},
		{"bytes after the value", []byte{1, 0xdd, 0x00, 0x20, 0x00, 0x00}, reflect.TypeFor[any](), true},
		{"unknown extension", []byte{0xd4, 5, 0}, reflect.TypeFor[any](), false},
		{"unused code", []byte{0xc1}, reflect.TypeFor[any](), false},
		{"wrong type", []byte{0xa1, 'a'}, reflect.TypeFor[int](), false},
		{"empty", nil, reflect.TypeFor[any](), false},
		{"number cut short", []byte{0xcf, 0, 0}, reflect.TypeFor[any](), false},
		{"length cut short", []byte{0xdd, 0, 0}, reflect.TypeFor[any](), false},
	}
	for _, tt := range wire {
		t.Run(tt.name, func(t *testing.T) {
			checkSameAsLibrary(t, tt.data, tt.target, tt.ok)
		})
	}
}

// checkSameAsLibrary compares the results, and with ok wants no error.
func checkSameAsLibrary(t *testing.T, data []byte, target reflect.Type, ok bool) {
	t.Helper()
	want := reflect.New(target)
	wantErr := msgpack.Unmarshal(data, want.Interface())
	got := reflect.New(target)
	err := Unmarshal(data, got.Interface())
	if ok && err != nil {
		t.Errorf("into %v: %v", target, err)
	}
	errText, wantText := fmt.Sprint(err), fmt.Sprint(wantErr)
	if errText != wantText {
		t.Errorf("into %v: error %v, the library's %v", target, err, wantErr)
	}
	same := reflect.DeepEqual(got.Interface(), want.Interface())
	if !same {
		t.Errorf("into %v: got %.200v, the library %.200v", target, got.Elem(), want.Elem())
	}
}

// faulty runs fault in place of decoding.
type faulty struct{ fault func(*msgpack.Decoder) }

func (f *faulty) DecodeMsgpack(dec *msgpack.Decoder) error {
	f.fault(dec)
	return nil
}

func TestUnmarshalReturnsPanics(t *testing.T) {
	type event struct {
		At time.Time `msgpack:"at"`
	}
	nilTime := []byte{0x81, 0xa2, 'a', 't', 0xc0}
	err := Unmarshal(nilTime, &event{})
	text := fmt.Sprint(err)
	if text != "msgpack: the decoder panicked decoding into *native.event: reflect: call of reflect.Value.IsNil on struct Value" {
		t.Errorf("nil for a time: error %v", err)
	}

	var used *msgpack.Decoder
	target := &faulty{func(dec *msgpack.Decoder) {
		used = dec
		panic("index 7 is missing")
	}}
	err = Unmarshal([]byte{1}, target)
	text = fmt.Sprint(err)
	if text != "msgpack: the decoder panicked decoding into *native.faulty: index 7 is missing" {
		t.Errorf("a type's own panic: error %v", err)
	}
	pooled := msgpack.GetDecoder()
	if pooled == used {
		t.Error("the decoder went back to the pool after a panic")
	}
}

func TestUnmarshalLetsGoexitThrough(t *testing.T) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		target := &faulty{func(*msgpack.Decoder) { runtime.Goexit() }}
		err := Unmarshal([]byte{1}, target)
		t.Errorf("the goroutine carried on, with error %v", err)
	}()
	<-done
}

// halfWritten fails after the document has begun.
type halfWritten struct{}

func (halfWritten) EncodeMsgpack(enc *msgpack.Encoder) error {
	err := enc.EncodeString("half")
	if err != nil {
		return err
	}
	err = errors.New("no second half")
	return err
}

// The bytes a call returns are its caller's, whatever later calls write and
// whether or not the document fits the buffer that is kept.
func TestMarshalResultsAreIndependent(t *testing.T) {
	values := []any{
		tree{Name: "first", Children: []tree{{Name: "child"}}},
		tree{Name: "second"},
		strings.Repeat("x", 2*maxPooledBuffer),
		nil,
		"last",
	}
	var got [][]byte
	for _, v := range values {
		data, err := Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, data)
		data, err = Marshal(halfWritten{})
		if err == nil || data != nil {
			t.Fatalf("a failed document returned %d bytes and %v", len(data), err)
		}
	}
	for i, v := range values {
		want, err := msgpack.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got[i], want) {
			t.Errorf("value %d: % x, want % x", i, head(got[i]), head(want))
		}
	}
}

func head(data []byte) []byte {
	part := data[:min(len(data), 32)]
	return part
}
