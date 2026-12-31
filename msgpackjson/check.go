package msgpackjson

import (
	"errors"
	"fmt"
	"math"
	"unicode/utf8"
)

// maxJSONDepth is the nesting encoding/json allows. It bounds recursion over
// a peer's document and over a Go value that contains itself.
const maxJSONDepth = 10000

var errNesting = fmt.Errorf("nesting exceeds %d", maxJSONDepth)

// checker walks a document before any of it reaches the caller's value, so
// that a malformed one changes nothing and decoding can trust every count
// and string it reads.
type checker struct {
	data []byte
	pos  int
}

// document checks that data is one value the JSON data model can hold.
func (c *checker) document(data []byte) error {
	c.data, c.pos = data, 0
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

// value checks the value at pos. When it is refused, pos is left at the first
// byte of the innermost value at fault.
func (c *checker) value(depth int) error {
	start := c.pos
	h, pos, err := readHead(c.data, start)
	if err != nil {
		return err
	}
	c.pos = pos
	switch h.kind {
	case wireArray, wireMap:
		err = c.enter(h, depth)
		if err != nil {
			c.pos = start
			return err
		}
		if h.kind == wireMap {
			err = c.members(h, depth+1)
			return err
		}
		err = c.elements(h, depth+1)
		return err
	case wireFloat32:
		f := math.Float32frombits(uint32(h.n))
		err = checkFinite(float64(f))
	case wireFloat64:
		f := math.Float64frombits(h.n)
		err = checkFinite(f)
	case wireString:
		err = c.text(h)
	case wireBinary:
		_, err = c.take(h.n)
	case wireExtension:
		err = c.extension(h)
	}
	if err != nil {
		c.pos = start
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

func (c *checker) text(h head) error {
	text, err := c.take(h.n)
	if err != nil {
		return err
	}
	if !utf8.Valid(text) {
		err = errors.New("invalid UTF-8 string")
		return err
	}
	return nil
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

// enter refuses a container nested past the bound, or with more elements than
// the data can hold. Every element takes at least a byte, so once the walk has
// read them all the count is safe to allocate from.
func (c *checker) enter(h head, depth int) error {
	if depth == maxJSONDepth {
		return errNesting
	}
	most := uint64(len(c.data) - c.pos)
	if h.kind == wireMap {
		most /= 2 // a member is two values
	}
	if h.n > most {
		return errTruncated
	}
	return nil
}

func (c *checker) elements(h head, depth int) error {
	for range h.n {
		err := c.value(depth)
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *checker) members(h head, depth int) error {
	for range h.n {
		err := c.key()
		if err != nil {
			return err
		}
		err = c.value(depth)
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *checker) key() error {
	start := c.pos
	h, pos, err := readHead(c.data, start)
	if err != nil {
		return err
	}
	if h.kind != wireString {
		err = errors.New("map key is not a JSON string")
		return err
	}
	c.pos = pos
	err = c.text(h)
	if err != nil {
		c.pos = start
	}
	return err
}
