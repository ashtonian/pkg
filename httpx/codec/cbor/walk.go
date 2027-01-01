package cbor

import (
	"reflect"
	"time"
	"unsafe"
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

// settler finishes a decoded value: it gives what is behind its interfaces the
// types encoding/json would, and rounds its times when they are epochs.
type settler struct {
	codec  *Codec
	epochs bool
	// followed is set for a value that encoding/json has read, and that may have
	// held pointers, to itself even, before. Only its numbers are not settled.
	followed map[pointee]bool
}

// pointee is what a pointer points to. A struct has the address of its first
// field, so the address alone does not tell.
type pointee struct {
	address unsafe.Pointer
	held    reflect.Type
}

func (s *settler) settle(v reflect.Value, sh *shape) error {
	if !sh.walk {
		return nil
	}
	t := v.Type()
	if isTime(t) {
		if s.epochs {
			held := v.Addr().Interface().(*time.Time)
			*held = roundTime(*held)
		}
		return nil
	}
	kind := v.Kind()
	switch kind {
	case reflect.Interface:
		err := s.settleInterface(v)
		return err
	case reflect.Pointer:
		err := s.settlePointer(v)
		return err
	case reflect.Slice, reflect.Array:
		element := s.codec.shapeOf(t.Elem(), true)
		for i := range v.Len() {
			err := s.settle(v.Index(i), element)
			if err != nil {
				return err
			}
		}
	case reflect.Map:
		element := s.codec.shapeOf(t.Elem(), true)
		for _, key := range v.MapKeys() {
			settled := reflect.New(t.Elem()).Elem()
			settled.Set(v.MapIndex(key))
			err := s.settle(settled, element)
			if err != nil {
				return err
			}
			v.SetMapIndex(key, settled)
		}
	case reflect.Struct:
		for _, i := range sh.fields {
			field := v.Field(i)
			err := s.settle(field, s.codec.shapeOf(field.Type(), true))
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *settler) settlePointer(v reflect.Value) error {
	if v.IsNil() {
		return nil
	}
	if s.followed != nil {
		to := pointee{address: v.UnsafePointer(), held: v.Type().Elem()}
		if s.followed[to] {
			return nil
		}
		s.followed[to] = true
	}
	err := s.settle(v.Elem(), s.codec.shapeOf(v.Type().Elem(), true))
	return err
}

func (s *settler) settleInterface(v reflect.Value) error {
	if v.IsNil() {
		return nil
	}
	var form any
	var err error
	held := v.Elem()
	switch {
	case s.followed == nil:
		form, err = s.codec.decodedForm(v.Interface(), s.epochs)
	case held.Kind() == reflect.Pointer:
		err = s.settlePointer(held)
		return err
	default:
		form = typedFromJSON(v.Interface())
	}
	if err != nil {
		return err
	}
	if form == nil {
		v.SetZero()
		return nil
	}
	v.Set(reflect.ValueOf(form))
	return nil
}
