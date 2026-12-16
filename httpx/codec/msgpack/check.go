package msgpack

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"unicode/utf8"
)

// maxJSONDepth is the nesting encoding/json allows. It bounds recursion over
// a peer's document and over a Go value that contains itself.
const maxJSONDepth = 10000

// pairwiseKeys is the number of keys up to which comparing each pair costs
// less than sorting them.
const pairwiseKeys = 16

var errNesting = fmt.Errorf("nesting exceeds %d", maxJSONDepth)

// span is a range of the document.
type span struct {
	start, end int
}

// checker walks a document before any of it reaches the caller's value, so
// that a malformed one changes nothing and decoding can trust every count
// and string it reads.
type checker struct {
	data []byte
	pos  int
	// keys holds the keys read so far of every map still open, the
	// innermost map's last.
	keys []span
}

// document checks that data is one value the JSON data model can hold.
func (c *checker) document(data []byte) error {
	c.data, c.pos, c.keys = data, 0, c.keys[:0]
	err := c.value(0)
	if err != nil {
		return err
	}
	if c.pos != len(data) {
		err = errors.New("trailing data")
		return err
	}
	return nil
}

func (c *checker) value(depth int) error {
	h, pos, err := readHead(c.data, c.pos)
	if err != nil {
		return err
	}
	c.pos = pos
	switch h.kind {
	case wireFloat32:
		f := math.Float32frombits(uint32(h.n))
		err = checkFinite(float64(f))
	case wireFloat64:
		f := math.Float64frombits(h.n)
		err = checkFinite(f)
	case wireString:
		_, err = c.text(h)
	case wireBinary:
		_, err = c.take(h.n)
	case wireExtension:
		err = c.extension(h)
	case wireArray:
		err = c.array(h, depth)
	case wireMap:
		err = c.members(h, depth)
	}
	return err
}

func checkFinite(f float64) error {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		err := fmt.Errorf("%v has no JSON form", f)
		return err
	}
	return nil
}

// take consumes the next n bytes.
func (c *checker) take(n uint64) ([]byte, error) {
	if n > uint64(len(c.data)-c.pos) {
		return nil, errTruncated
	}
	end := c.pos + int(n)
	taken := c.data[c.pos:end]
	c.pos = end
	return taken, nil
}

func (c *checker) text(h head) ([]byte, error) {
	text, err := c.take(h.n)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(text) {
		err = errors.New("invalid UTF-8 string")
		return nil, err
	}
	return text, nil
}

func (c *checker) extension(h head) error {
	content, err := c.take(1 + h.n)
	if err != nil {
		return err
	}
	if content[0] != timestampExtension {
		err = fmt.Errorf("extension type %d has no JSON form", int8(content[0]))
		return err
	}
	_, err = readTimestamp(content[1:])
	return err
}

func (c *checker) array(h head, depth int) error {
	if depth == maxJSONDepth {
		return errNesting
	}
	// Every element takes at least a byte. Once this walk has read them
	// all, the count is safe to allocate from.
	if h.n > uint64(len(c.data)-c.pos) {
		return errTruncated
	}
	for range h.n {
		err := c.value(depth + 1)
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *checker) members(h head, depth int) error {
	if depth == maxJSONDepth {
		return errNesting
	}
	if h.n > uint64(len(c.data)-c.pos)/2 {
		return errTruncated
	}
	outer := len(c.keys)
	ascending := true
	var previous []byte
	for i := range h.n {
		key, err := c.key()
		if err != nil {
			return err
		}
		ascending = ascending && (i == 0 || bytes.Compare(previous, key) < 0)
		previous = key
		err = c.value(depth + 1)
		if err != nil {
			return err
		}
	}
	if !ascending {
		err := c.unique(c.keys[outer:])
		if err != nil {
			return err
		}
	}
	c.keys = c.keys[:outer]
	return nil
}

// key reads a map key and adds it to keys.
func (c *checker) key() ([]byte, error) {
	h, pos, err := readHead(c.data, c.pos)
	if err != nil {
		return nil, err
	}
	if h.kind != wireString {
		err = errors.New("map key is not a JSON string")
		return nil, err
	}
	c.pos = pos
	key, err := c.text(h)
	if err != nil {
		return nil, err
	}
	c.keys = append(c.keys, span{start: pos, end: c.pos})
	return key, nil
}

// unique refuses a key that appears twice. It may reorder keys.
func (c *checker) unique(keys []span) error {
	if len(keys) <= pairwiseKeys {
		for i, key := range keys {
			text := c.data[key.start:key.end]
			for _, earlier := range keys[:i] {
				if bytes.Equal(text, c.data[earlier.start:earlier.end]) {
					err := repeatedKeyError(text)
					return err
				}
			}
		}
		return nil
	}
	slices.SortFunc(keys, func(a, b span) int {
		order := bytes.Compare(c.data[a.start:a.end], c.data[b.start:b.end])
		return order
	})
	for i, key := range keys[1:] {
		text := c.data[key.start:key.end]
		before := keys[i]
		if bytes.Equal(text, c.data[before.start:before.end]) {
			err := repeatedKeyError(text)
			return err
		}
	}
	return nil
}

func repeatedKeyError(key []byte) error {
	err := fmt.Errorf("repeated map key %q", key)
	return err
}
