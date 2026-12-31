package msgpackjson

import (
	"encoding/hex"
	"reflect"
)

const (
	uuidLength     = 16
	uuidTextLength = 36
)

// appendUUID writes id in RFC 9562's text form.
func appendUUID(buf []byte, id [uuidLength]byte) []byte {
	var text [uuidTextLength]byte
	hex.Encode(text[0:8], id[0:4])
	text[8] = '-'
	hex.Encode(text[9:13], id[4:6])
	text[13] = '-'
	hex.Encode(text[14:18], id[6:8])
	text[18] = '-'
	hex.Encode(text[19:23], id[8:10])
	text[23] = '-'
	hex.Encode(text[24:36], id[10:16])
	buf = append(buf, text[:]...)
	return buf
}

// uuidBytes returns the bytes of v, an array of 16.
func uuidBytes(v reflect.Value) [uuidLength]byte {
	var id [uuidLength]byte
	if v.CanAddr() {
		copy(id[:], v.Bytes())
		return id
	}
	for i := range id {
		id[i] = byte(v.Index(i).Uint())
	}
	return id
}

// uuidField finds the UUID in t: t itself when it is an array of 16 bytes,
// with an empty index, or the one such field of a struct that has nothing
// else but a flag, as nullable IDs do.
func uuidField(t reflect.Type) (index []int, ok bool) {
	if isUUIDArray(t) {
		return nil, true
	}
	isSmallStruct := t.Kind() == reflect.Struct && t.NumField() <= 2
	if !isSmallStruct {
		return nil, false
	}
	for field := range t.Fields() {
		switch {
		case isUUIDArray(field.Type) && !ok:
			index, ok = field.Index, true
		case field.Type.Kind() != reflect.Bool:
			return nil, false
		}
	}
	return index, ok
}

func isByte(t reflect.Type) bool {
	matched := t.Kind() == reflect.Uint8
	return matched
}

func isUUIDArray(t reflect.Type) bool {
	matched := t.Kind() == reflect.Array && t.Len() == uuidLength && isByte(t.Elem())
	return matched
}
