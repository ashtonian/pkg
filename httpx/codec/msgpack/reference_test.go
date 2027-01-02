//go:build unit

package msgpack

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ashtonian/pkg/httpx/codec/msgpack/internal/limit"
	wire "github.com/vmihailenco/msgpack/v5"
	"github.com/vmihailenco/msgpack/v5/msgpcode"
)

// The reference transcodes through a tree of values: encoding/json reads and
// writes all of the JSON, and the MessagePack library all of the wire. Codec
// must give the same bytes, the same text and the same errors.

type referenceObject []referenceMember

type referenceMember struct {
	name  string
	value any
}

func referenceEncode(text []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	value, err := readReference(decoder, 0)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	err = writeReferenceWire(wire.NewEncoder(&out), value)
	data := out.Bytes()
	return data, err
}

func readReference(dec *json.Decoder, depth int) (any, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delimiter, isContainer := token.(json.Delim)
	if !isContainer {
		return token, nil
	}
	if depth >= maxJSONDepth {
		err = fmt.Errorf("nesting exceeds %d", maxJSONDepth)
		return nil, err
	}
	members := referenceObject{}
	values := []any{}
	for dec.More() {
		var name string
		if delimiter == '{' {
			token, err = dec.Token()
			if err != nil {
				return nil, err
			}
			name = token.(string)
		}
		var value any
		value, err = readReference(dec, depth+1)
		if err != nil {
			return nil, err
		}
		members = append(members, referenceMember{name, value})
		values = append(values, value)
	}
	_, err = dec.Token()
	if delimiter == '{' {
		return members, err
	}
	return values, err
}

func writeReferenceWire(enc *wire.Encoder, value any) error {
	switch v := value.(type) {
	case json.Number:
		err := writeReferenceNumber(enc, v)
		return err
	case []any:
		err := enc.EncodeArrayLen(len(v))
		for _, item := range v {
			err = errors.Join(err, writeReferenceWire(enc, item))
		}
		return err
	case referenceObject:
		err := enc.EncodeMapLen(len(v))
		for _, member := range v {
			err = errors.Join(err, enc.EncodeString(member.name), writeReferenceWire(enc, member.value))
		}
		return err
	}
	err := enc.Encode(value)
	return err
}

func writeReferenceNumber(enc *wire.Encoder, number json.Number) error {
	isInteger := !strings.ContainsAny(string(number), ".eE") && number != "-0"
	if isInteger {
		i, err := number.Int64()
		if err == nil {
			err = enc.EncodeInt(i)
			return err
		}
		u, err := strconv.ParseUint(string(number), 10, 64)
		if err == nil {
			err = enc.EncodeUint(u)
			return err
		}
	}
	f, err := number.Float64()
	if err != nil {
		return err
	}
	kept := exactFloat(string(number), f)
	if isInteger {
		kept = strconv.FormatFloat(f, 'f', -1, 64) == string(number)
	}
	if !kept {
		err = fmt.Errorf("no exact float64 form")
		return err
	}
	err = enc.EncodeFloat64(f)
	return err
}

func referenceText(data []byte) ([]byte, error) {
	r := limit.NewReader(data)
	value, err := readReferenceWire(wire.NewDecoder(r))
	if err != nil {
		return nil, err
	}
	left := r.Len()
	if left != 0 {
		err = fmt.Errorf("trailing data")
		return nil, err
	}
	var out bytes.Buffer
	err = writeReferenceText(&out, value)
	text := out.Bytes()
	return text, err
}

func readReferenceWire(dec *wire.Decoder) (any, error) {
	c, err := dec.PeekCode()
	if err != nil {
		return nil, err
	}
	switch {
	case msgpcode.IsFixedArray(c) || c == msgpcode.Array16 || c == msgpcode.Array32:
		value, arrayErr := readReferenceArray(dec)
		return value, arrayErr
	case msgpcode.IsFixedMap(c) || c == msgpcode.Map16 || c == msgpcode.Map32:
		value, mapErr := readReferenceMap(dec)
		return value, mapErr
	case msgpcode.IsString(c):
		value, stringErr := readReferenceString(dec)
		return value, stringErr
	case msgpcode.IsExt(c):
		at, timeErr := dec.DecodeTime()
		utc := at.UTC()
		return utc, timeErr
	}
	value, err := dec.DecodeInterface()
	return value, err
}

func readReferenceArray(dec *wire.Decoder) (any, error) {
	n, err := dec.DecodeArrayLen()
	if err != nil {
		return nil, err
	}
	values := []any{}
	for range n {
		var value any
		value, err = readReferenceWire(dec)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, nil
}

func readReferenceMap(dec *wire.Decoder) (any, error) {
	n, err := dec.DecodeMapLen()
	if err != nil {
		return nil, err
	}
	members := referenceObject{}
	for range n {
		var c byte
		c, err = dec.PeekCode()
		if err != nil {
			return nil, err
		}
		if !msgpcode.IsString(c) {
			err = fmt.Errorf("map key is not a JSON string")
			return nil, err
		}
		var member referenceMember
		member.name, err = readReferenceString(dec)
		if err != nil {
			return nil, err
		}
		member.value, err = readReferenceWire(dec)
		if err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, nil
}

func readReferenceString(dec *wire.Decoder) (string, error) {
	value, err := dec.DecodeString()
	if err == nil && !utf8.ValidString(value) {
		err = fmt.Errorf("invalid UTF-8 string")
	}
	return value, err
}

func writeReferenceText(out *bytes.Buffer, value any) error {
	switch v := value.(type) {
	case referenceObject:
		separator := byte('{')
		for _, member := range v {
			out.WriteByte(separator)
			separator = ','
			name, err := json.Marshal(member.name)
			if err != nil {
				return err
			}
			out.Write(name)
			out.WriteByte(':')
			err = writeReferenceText(out, member.value)
			if err != nil {
				return err
			}
		}
		if separator == '{' {
			out.WriteByte('{')
		}
		out.WriteByte('}')
		return nil
	case []any:
		separator := byte('[')
		for _, item := range v {
			out.WriteByte(separator)
			separator = ','
			err := writeReferenceText(out, item)
			if err != nil {
				return err
			}
		}
		if separator == '[' {
			out.WriteByte('[')
		}
		out.WriteByte(']')
		return nil
	}
	text, err := json.Marshal(value)
	if err != nil {
		return err
	}
	out.Write(text)
	switch value.(type) {
	case float32, float64:
		if !bytes.ContainsAny(text, ".e") && string(text) != "-0" {
			out.WriteString(".0")
		}
	}
	return nil
}

// jsonScalars holds a literal on each side of every boundary between two
// MessagePack forms, and text with every kind of escape.
func jsonScalars() []string {
	scalars := []string{
		"null", "true", "false",
		"0", "-0", "0.0", "-0.0", "0.5", "-1.25", "1e3", "1000.0", "1e-400", "6.02E23", "1.7976931348623157e308", "9007199254740992.0",
		"-9223372036854775808", "18446744073709551615", "18446744073709552000", "-100000000000000000000",
		`""`, `"plain"`, `"\"\\\/\b\f\n\r\t"`, `"\u003c\u003e\u0026"`, `"<>&"`, `"\u2028\u2029"`, "\"\u2028\"", `"\u0000\u007f"`, `"caf\u00e9"`, `"café 日本 🎉"`,
		`"\ud83c\udf89"`, `"\ud83c"`, `"\udf89\ud83c"`, `"\ud83cx"`, "\"\xff\"", `"ends in \\"`,
	}
	for _, edge := range []int64{127, 128, 255, 256, math.MaxInt16, math.MaxUint16, math.MaxUint16 + 1, math.MaxInt32, math.MaxUint32, math.MaxUint32 + 1, math.MaxInt64} {
		for _, integer := range []int64{edge, -edge} {
			scalars = append(scalars, strconv.FormatInt(integer, 10))
		}
	}
	for _, integer := range []int64{-1, -31, -32, -33, -129, -32769, -2147483649} {
		scalars = append(scalars, strconv.FormatInt(integer, 10))
	}
	for _, size := range []int{31, 32, 255, 256, math.MaxUint16, math.MaxUint16 + 1} {
		scalars = append(scalars, `"`+strings.Repeat("a", size)+`"`)
	}
	return scalars
}

func jsonArray(element string, n int) string {
	text := "[" + strings.TrimSuffix(strings.Repeat(element+",", n), ",") + "]"
	return text
}

func jsonMap(element string, n int) string {
	text := "{" + strings.TrimSuffix(strings.Repeat(`"k":`+element+",", n), ",") + "}"
	return text
}

func TestEncodeMatchesTheReference(t *testing.T) {
	documents := jsonScalars()
	documents = append(documents, "["+strings.Join(jsonScalars(), ",")+"]", ` { "a" : [ 1 , { } , [ ] ] , "a" : null } `)
	wide := jsonArray("1", math.MaxUint16+1)
	documents = append(documents, "["+strings.Repeat("1,", 16)+wide+","+jsonMap(wide, 16)+",1]")
	for _, n := range []int{0, 1, 15, 16, 17, math.MaxUint16, math.MaxUint16 + 1} {
		documents = append(documents, jsonArray("1", n), jsonMap("1", n), jsonArray(jsonMap(jsonArray("1.5", 17), 2), min(n, 17)), jsonMap(jsonMap("[]", 16), min(n, 17)))
	}
	refused := []string{"1e999", "18446744073709551616", "9007199254740993.0", `[1e999,{"a":[18446744073709551616]}]`, "[1e999," + strings.Repeat("[", maxJSONDepth) + strings.Repeat("]", maxJSONDepth) + "]"}
	for _, document := range append(documents, refused...) {
		got, err := Codec.Encode(orderedJSONDocument(document))
		var want []byte
		text, wantErr := json.Marshal(orderedJSONDocument(document))
		if wantErr == nil {
			want, wantErr = referenceEncode(text)
		}
		if (err != nil) != (wantErr != nil) {
			t.Errorf("%.60s: error %v, want %v", document, err, wantErr)
			continue
		}
		if err == nil && !bytes.Equal(got, want) {
			t.Errorf("%.60s: got % .40x, want % .40x", document, got, want)
		}
	}
}

// wireDocuments returns a document of each form MessagePack has, the ones this
// codec never writes included, and one that holds them all.
func wireDocuments(t *testing.T) [][]byte {
	t.Helper()
	var documents [][]byte
	add := func(value any) {
		data, err := wire.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		documents = append(documents, data)
	}
	for _, text := range jsonScalars() {
		data, err := referenceEncode([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		documents = append(documents, data)
	}
	for _, value := range []any{
		int8(-5), int8(5), int16(5), int32(-5), int64(5), uint8(5), uint16(5), uint32(5), uint64(5),
		float32(0), float32(1.1), float32(1e-7), float32(1e-6), float32(1e21), float32(1e-10), float32(math.MaxFloat32), math.NaN(), math.Inf(-1), float32(math.Inf(1)),
		1e-6, 9.99e-7, 1e-9, 1e-10, 1e-100, 1e20, 1e21, 1e100, math.SmallestNonzeroFloat64,
		[]byte{}, []byte{1}, []byte{1, 2, 3}, bytes.Repeat([]byte{0xfe}, 300), bytes.Repeat([]byte{7}, 70000),
		time.Unix(0, 0), time.Unix(1<<33, 5), time.Unix(1<<35, 5), time.Date(12000, 1, 1, 0, 0, 0, 0, time.UTC),
		"<script>\u2028\u2029&\x7f\x00\"\\", "\xff", "é\xe2\x80\xa7\xe2\x80\xaa",
		[]any{}, map[string]any{}, map[string]any{"<k>": nil}, map[int]int{1: 1},
	} {
		add(value)
	}
	all := []byte{msgpcode.Array16, 0, byte(len(documents))}
	for _, document := range documents {
		all = append(all, document...)
	}
	documents = append(documents, all,
		[]byte{msgpcode.Str32, 0, 0, 0, 1, 'a'}, []byte{msgpcode.Array32, 0, 0, 0, 1, 0xc0}, []byte{msgpcode.Map32, 0, 0, 0, 1, 0xa0, 0xc0},
		[]byte{0xc1}, []byte{0xd4, 0x7f, 0}, []byte{0xc0, 0xc0}, []byte{0x92, 0xcb, 0x7f, 0xf8, 0, 0, 0, 0, 0, 0, 0xc1}, nil)
	return documents
}

func TestDecodeMatchesTheReference(t *testing.T) {
	check := func(data []byte) {
		got, err := jsonText(data)
		want, wantErr := referenceText(data)
		message, wantMessage := fmt.Sprint(err), fmt.Sprint(wantErr)
		if message != wantMessage {
			t.Errorf("% .40x: error %v, want %v", data, err, wantErr)
			return
		}
		if err == nil && !bytes.Equal(got, want) {
			t.Errorf("% .40x: got %.80s, want %.80s", data, got, want)
		}
	}
	random := rand.New(rand.NewPCG(1, 2))
	for _, document := range wireDocuments(t) {
		check(document)
		for range min(len(document), 2000) {
			check(document[:random.IntN(len(document))])
			damaged := bytes.Clone(document)
			damaged[random.IntN(min(len(damaged), 4096))] = byte(random.IntN(256))
			check(damaged)
		}
	}
}
