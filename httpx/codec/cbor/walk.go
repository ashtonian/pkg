package cbor

import (
	"reflect"
	"time"
)

// maxWalk is how deep a value is walked before encoding/json, which finds
// cycles, takes over.
const maxWalk = 1000

// survey finds what the values behind interfaces need to be written.
type survey struct {
	codec   *Codec
	needs   needs
	tooDeep bool
}

func (s *survey) visitAny(value any, depth int) {
	if depth > maxWalk {
		s.tooDeep = true
	}
	if s.tooDeep || s.needs.document {
		return
	}
	switch v := value.(type) {
	case nil, bool, string, float64, int, int64:
	case []any:
		for _, element := range v {
			s.visitAny(element, depth+1)
		}
	case map[string]any:
		for _, element := range v {
			s.visitAny(element, depth+1)
		}
	default:
		held := reflect.ValueOf(value)
		sh := s.codec.shapeOf(held.Type(), false)
		s.needs.merge(sh.needs)
		s.visit(held, sh, depth+1)
	}
}

func (s *survey) visit(v reflect.Value, sh *shape, depth int) {
	if depth > maxWalk {
		s.tooDeep = true
	}
	if s.tooDeep || s.needs.document || !sh.walk {
		return
	}
	t := v.Type()
	kind := v.Kind()
	switch kind {
	case reflect.Interface:
		if !v.IsNil() {
			s.visitAny(v.Interface(), depth+1)
		}
	case reflect.Pointer:
		if !v.IsNil() {
			s.visit(v.Elem(), s.codec.shapeOf(t.Elem(), false), depth+1)
		}
	case reflect.Slice, reflect.Array:
		element := s.codec.shapeOf(t.Elem(), false)
		for i := range v.Len() {
			s.visit(v.Index(i), element, depth+1)
		}
	case reflect.Map:
		element := s.codec.shapeOf(t.Elem(), false)
		for entries := v.MapRange(); entries.Next(); {
			s.visit(entries.Value(), element, depth+1)
		}
	case reflect.Struct:
		for _, i := range sh.fields {
			field := v.Field(i)
			s.visit(field, s.codec.shapeOf(field.Type(), false), depth+1)
		}
	}
}

// isFilled reports whether a target already holds a time, or a value behind an
// interface. Once a document is decoded into it, settle could not tell them
// from what the document held.
func (c *Codec) isFilled(v reflect.Value, sh *shape, depth int) bool {
	if !sh.walk {
		return false
	}
	if depth > maxWalk {
		return true
	}
	t := v.Type()
	if isTime(t) {
		isSet := !v.IsZero()
		return isSet
	}
	kind := v.Kind()
	switch kind {
	case reflect.Interface:
		isSet := !v.IsNil()
		return isSet
	case reflect.Pointer:
		isSet := !v.IsNil() && c.isFilled(v.Elem(), c.shapeOf(t.Elem(), true), depth+1)
		return isSet
	case reflect.Slice, reflect.Array:
		element := c.shapeOf(t.Elem(), true)
		for i := range v.Len() {
			isSet := c.isFilled(v.Index(i), element, depth+1)
			if isSet {
				return true
			}
		}
	case reflect.Map:
		element := c.shapeOf(t.Elem(), true)
		for entries := v.MapRange(); entries.Next(); {
			isSet := c.isFilled(entries.Value(), element, depth+1)
			if isSet {
				return true
			}
		}
	case reflect.Struct:
		for _, i := range sh.fields {
			field := v.Field(i)
			isSet := c.isFilled(field, c.shapeOf(field.Type(), true), depth+1)
			if isSet {
				return true
			}
		}
	}
	return false
}

// roundTime undoes the error of a tag 1 float, which is under a microsecond.
func roundTime(t time.Time) time.Time {
	rounded := t.Round(time.Microsecond)
	location := rounded.Location()
	if location == time.Local {
		rounded = rounded.UTC()
	}
	return rounded
}

// settle finishes a decoded value: it gives what is behind its interfaces the
// types encoding/json would, and rounds its times when they are epochs.
func (c *Codec) settle(v reflect.Value, sh *shape, epochs bool) error {
	if !sh.walk {
		return nil
	}
	t := v.Type()
	if isTime(t) {
		if epochs {
			held := v.Addr().Interface().(*time.Time)
			*held = roundTime(*held)
		}
		return nil
	}
	kind := v.Kind()
	switch kind {
	case reflect.Interface:
		if v.IsNil() {
			return nil
		}
		form, err := c.decodedForm(v.Interface(), epochs)
		if err != nil {
			return err
		}
		if form == nil {
			v.SetZero()
			return nil
		}
		v.Set(reflect.ValueOf(form))
	case reflect.Pointer:
		if v.IsNil() {
			return nil
		}
		err := c.settle(v.Elem(), c.shapeOf(t.Elem(), true), epochs)
		return err
	case reflect.Slice, reflect.Array:
		element := c.shapeOf(t.Elem(), true)
		for i := range v.Len() {
			err := c.settle(v.Index(i), element, epochs)
			if err != nil {
				return err
			}
		}
	case reflect.Map:
		element := c.shapeOf(t.Elem(), true)
		for _, key := range v.MapKeys() {
			settled := reflect.New(t.Elem()).Elem()
			settled.Set(v.MapIndex(key))
			err := c.settle(settled, element, epochs)
			if err != nil {
				return err
			}
			v.SetMapIndex(key, settled)
		}
	case reflect.Struct:
		for _, i := range sh.fields {
			field := v.Field(i)
			err := c.settle(field, c.shapeOf(field.Type(), true), epochs)
			if err != nil {
				return err
			}
		}
	}
	return nil
}
