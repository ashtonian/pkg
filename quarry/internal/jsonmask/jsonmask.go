// Package jsonmask encodes values narrowed to the members a field mask
// keeps, each kept member as the encoder wrote it. It is the one masked
// encoding quarry has: quarry.Partial writes one item through it,
// quarry/exchange a masked row, and MaskPage a page's items.
package jsonmask

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"sync"
)

// Mask is a field mask's JSON members, and the decoders its encodings are
// read back through. It is safe for concurrent use, and is used by pointer.
type Mask struct {
	keep    map[string]bool
	scratch sync.Pool
}

// scratch is what one Append encodes a value into and reads it back with.
type scratch struct {
	encoded bytes.Buffer
	enc     *jsontext.Encoder
	reader  bytes.Reader
	dec     *jsontext.Decoder
	// name is a member's unquoted name.
	name []byte
}

// New is the mask keeping the members named.
func New(members []string) *Mask {
	m := &Mask{keep: make(map[string]bool, len(members))}
	for _, name := range members {
		m.keep[name] = true
	}
	m.scratch.New = func() any {
		s := &scratch{}
		s.enc = jsontext.NewEncoder(&s.encoded)
		s.dec = jsontext.NewDecoder(&s.reader)
		return s
	}
	return m
}

// Append appends to dst the encoding of v under opts, encoding/json's for
// json.DefaultOptionsV1, through v's own methods and its members'
// encoders, keeping the members of that object the mask names in the order
// and with the bytes the encoder wrote them. A value that cannot be
// encoded, or that does not encode as an object (a nil pointer, a scalar),
// is an error.
func (m *Mask) Append(dst []byte, v any, opts ...jsonv2.Options) ([]byte, error) {
	s, _ := m.scratch.Get().(*scratch)
	defer m.scratch.Put(s)
	s.encoded.Reset()
	s.enc.Reset(&s.encoded)
	err := jsonv2.MarshalEncode(s.enc, v, opts...)
	if err != nil {
		err = fmt.Errorf("encoding: %w", err)
		return dst, err
	}
	s.reader.Reset(s.encoded.Bytes())
	// The encoding is encoding/json's: valid JSON, though a MarshalJSON
	// may still write a name twice or text that is not UTF-8, which
	// encoding/json passes through.
	s.dec.Reset(&s.reader, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	kind := s.dec.PeekKind()
	if kind != jsontext.KindBeginObject {
		err = fmt.Errorf("masking: it encodes as %s, not an object", kind)
		return dst, err
	}
	dst, err = m.object(s, dst)
	if err != nil {
		err = fmt.Errorf("masking: %w", err)
		return dst, err
	}
	return dst, nil
}

// object appends the object s.dec is at to out with only the members the
// mask keeps.
func (m *Mask) object(s *scratch, out []byte) ([]byte, error) {
	dec := s.dec
	_, err := dec.ReadToken()
	if err != nil {
		return out, err
	}
	out = append(out, '{')
	kept := 0
	for dec.PeekKind() != jsontext.KindEndObject {
		raw, err := dec.ReadValue()
		if err != nil {
			return out, err
		}
		s.name, err = jsontext.AppendUnquote(s.name[:0], raw)
		if err != nil {
			return out, err
		}
		if !m.keep[string(s.name)] {
			err = dec.SkipValue()
			if err != nil {
				return out, err
			}
			continue
		}
		if kept > 0 {
			out = append(out, ',')
		}
		kept++
		out = append(out, raw...)
		value, err := dec.ReadValue()
		if err != nil {
			return out, err
		}
		out = append(out, ':')
		out = append(out, value...)
	}
	_, err = dec.ReadToken()
	out = append(out, '}')
	return out, err
}
