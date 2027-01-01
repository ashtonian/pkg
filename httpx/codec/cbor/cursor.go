package cbor

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"reflect"
	"unicode/utf8"
)

const (
	majorUnsigned = 0
	majorNegative = 1
	majorBytes    = 2
	majorText     = 3
	majorArray    = 4
	majorMap      = 5
	majorTag      = 6
	majorSimple   = 7

	infoFalse      = 20
	infoTrue       = 21
	infoNull       = 22
	infoUndefined  = 23
	infoFloat16    = 25
	infoFloat32    = 26
	infoFloat64    = 27
	infoIndefinite = 31

	breakCode = 0xff

	tagTimeText       = 0
	tagEpoch          = 1
	tagUnsignedBignum = 2
	tagNegativeBignum = 3
	tagUUID           = 37
	tagEmbeddedJSON   = 262
	// tagNumber marks a json.Number until Encode writes the number. The tag is
	// registered as always invalid, so no document has it.
	tagNumber = 65535
)

// cursor steps through CBOR that the library has written, or has found to be
// well formed. It does not check bounds.
type cursor struct{ data []byte }

type head struct {
	major    byte
	info     byte
	argument uint64
}

func (c *cursor) head() head {
	h, size := readHead(c.data)
	c.data = c.data[size:]
	return h
}

// readHead returns the head that data starts with, and its size.
func readHead(data []byte) (h head, size int) {
	h = head{major: data[0] >> 5, info: data[0] & 0x1f}
	h.argument = uint64(h.info)
	size = 1
	switch h.info {
	case 24:
		h.argument = uint64(data[1])
		size = 2
	case 25:
		h.argument = uint64(binary.BigEndian.Uint16(data[1:]))
		size = 3
	case 26:
		h.argument = uint64(binary.BigEndian.Uint32(data[1:]))
		size = 5
	case 27:
		h.argument = binary.BigEndian.Uint64(data[1:])
		size = 9
	}
	return h, size
}

func appendHead(dst []byte, major byte, argument uint64) []byte {
	major <<= 5
	switch {
	case argument < 24:
		dst = append(dst, major|byte(argument))
	case argument <= math.MaxUint8:
		dst = append(dst, major|24, byte(argument))
	case argument <= math.MaxUint16:
		dst = append(dst, major|25)
		dst = binary.BigEndian.AppendUint16(dst, uint16(argument))
	case argument <= math.MaxUint32:
		dst = append(dst, major|26)
		dst = binary.BigEndian.AppendUint32(dst, uint32(argument))
	default:
		dst = append(dst, major|27)
		dst = binary.BigEndian.AppendUint64(dst, argument)
	}
	return dst
}

// next reports whether the container h, whose contents the cursor is in, has
// another element.
func (c *cursor) next(h *head) bool {
	if h.info == infoIndefinite {
		if c.data[0] != breakCode {
			return true
		}
		c.data = c.data[1:]
		return false
	}
	if h.argument == 0 {
		return false
	}
	h.argument--
	return true
}

// content returns the bytes of the byte or text string h.
func (c *cursor) content(h head) []byte {
	if h.info != infoIndefinite {
		content := c.data[:h.argument]
		c.data = c.data[h.argument:]
		return content
	}
	var joined []byte
	for c.next(&h) {
		chunk := c.head()
		joined = append(joined, c.content(chunk)...)
	}
	return joined
}

func (c *cursor) skip() {
	h := c.head()
	c.skipContent(h)
}

func (c *cursor) skipContent(h head) {
	switch h.major {
	case majorBytes, majorText:
		if h.info != infoIndefinite {
			c.data = c.data[h.argument:]
			return
		}
		for c.next(&h) {
			c.skip()
		}
	case majorArray:
		for c.next(&h) {
			c.skip()
		}
	case majorMap:
		for c.next(&h) {
			c.skip()
			c.skip()
		}
	case majorTag:
		c.skip()
	}
}

// embeddedHead is the encoding of tagEmbeddedJSON.
const embeddedHead = "\xd9\x01\x06"

// exactSeconds is how far from 1970 a float64 of seconds tells every
// microsecond from the next: beyond it, floats are over a microsecond apart.
const exactSeconds = 1 << 33

// findings is what the library can write that the codec does not send.
type findings struct {
	badText   bool // a text string that is not UTF-8
	roughTime bool // a float under tag 1 too large to hold its microseconds
	zeroUUID  bool // a UUID of zeros, which can have a text of its own
}

// review looks through a document the library has just written. It reads every
// document Encode returns, so it steps by index and calls readHead only for a
// head of more than one byte.
func review(data []byte) findings {
	found := findings{}
	tag := uint64(0)
	isTagged := false // the item follows tag
	for i := 0; i < len(data); {
		h := head{major: data[i] >> 5, info: data[i] & 0x1f}
		h.argument = uint64(h.info)
		size := 1
		if h.info >= 24 {
			h, size = readHead(data[i:])
		}
		i += size
		if h.major == majorTag {
			tag = h.argument
			isTagged = true
			continue
		}
		isEpoch := isTagged && tag == tagEpoch
		isID := isTagged && tag == tagUUID
		isTagged = false
		if isEpoch && h.major == majorSimple && h.info == infoFloat64 {
			seconds := math.Float64frombits(h.argument)
			found.roughTime = found.roughTime || math.Abs(seconds) >= exactSeconds
		}
		isString := h.major == majorBytes || h.major == majorText
		if !isString || h.info == infoIndefinite {
			continue
		}
		content := data[i : i+int(h.argument)]
		i += len(content)
		if h.major == majorText && !isUTF8(content) {
			found.badText = true
			return found
		}
		if h.major == majorBytes && isID {
			found.zeroUUID = found.zeroUUID || isZero(content)
		}
	}
	return found
}

// isUTF8 is utf8.Valid, faster for a short text in ASCII, as most field names
// and values are.
func isUTF8(text []byte) bool {
	if len(text) > 32 {
		isValid := utf8.Valid(text)
		return isValid
	}
	bits := byte(0)
	for _, b := range text {
		bits |= b
	}
	isValid := bits < utf8.RuneSelf || utf8.Valid(text)
	return isValid
}

func isZero(id []byte) bool {
	digits := bytes.TrimLeft(id, "\x00")
	isZero := len(digits) == 0
	return isZero
}

// errNoText reports a value whose text encoding/json has to write.
var errNoText = errors.New("a value has no text to write")

// replaceZeroUUIDs returns a document the library has written with the text of
// the zero value of t in place of each UUID of zeros.
func replaceZeroUUIDs(data []byte, t reflect.Type) ([]byte, error) {
	text, isText := zeroText(t)
	if !isText {
		return nil, errNoText
	}
	write := func(out, id []byte) ([]byte, error) {
		if isZero(id) {
			out = appendHead(out, majorText, uint64(len(text)))
			out = append(out, text...)
			return out, nil
		}
		out = appendHead(out, majorTag, tagUUID)
		out = appendHead(out, majorBytes, uint64(len(id)))
		out = append(out, id...)
		return out, nil
	}
	replaced, err := replaceTagged(data, tagUUID, write)
	return replaced, err
}

// replaceTagged returns a document the library has written with what write
// appends for its content in place of each string under tag.
func replaceTagged(data []byte, tag uint64, write func(out, content []byte) ([]byte, error)) ([]byte, error) {
	out := make([]byte, 0, len(data))
	c := cursor{data: data}
	copied := 0
	for len(c.data) > 0 {
		start := len(data) - len(c.data)
		h := c.head()
		isString := h.major == majorBytes || h.major == majorText
		if isString && h.info != infoIndefinite {
			c.data = c.data[h.argument:]
		}
		if h.major != majorTag || h.argument != tag {
			continue
		}
		after := c
		content := after.head()
		isTagged := content.major == majorBytes || content.major == majorText
		if !isTagged {
			continue
		}
		var err error
		out = append(out, data[copied:start]...)
		out, err = write(out, after.content(content))
		if err != nil {
			return nil, err
		}
		c = after
		copied = len(data) - len(c.data)
	}
	out = append(out, data[copied:]...)
	return out, nil
}

// hasEpoch reports whether data has a time under tag 1.
func hasEpoch(data []byte) bool {
	tagHead := []byte{majorTag<<5 | tagEpoch}
	if !bytes.Contains(data, tagHead) {
		return false
	}
	// The byte can also be inside a string or a number.
	c := cursor{data: data}
	for len(c.data) > 0 {
		h := c.head()
		if h.major == majorTag && h.argument == tagEpoch {
			return true
		}
		isString := h.major == majorBytes || h.major == majorText
		if isString && h.info != infoIndefinite {
			c.data = c.data[h.argument:]
		}
	}
	return false
}
