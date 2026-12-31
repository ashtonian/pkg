package cbor

import (
	"encoding/binary"
	"unicode/utf8"
)

const (
	majorBytes = 2
	majorText  = 3
)

// hasValidText reports whether every text string in data, which the library
// has just encoded with definite lengths, is valid UTF-8.
func hasValidText(data []byte) bool {
	for len(data) > 0 {
		major := data[0] >> 5
		info := data[0] & 0x1f
		data = data[1:]
		argument := uint64(info)
		if info >= 24 {
			size := 1 << (info - 24)
			var padded [8]byte
			copy(padded[8-size:], data[:size])
			argument = binary.BigEndian.Uint64(padded[:])
			data = data[size:]
		}
		if major != majorBytes && major != majorText {
			continue
		}
		if major == majorText && !utf8.Valid(data[:argument]) {
			return false
		}
		data = data[argument:]
	}
	return true
}
