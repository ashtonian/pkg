package cbor

import (
	"reflect"
	"time"
)

// maxWalk is how deep a value is walked before encoding/json, which finds
// cycles, takes over.
const maxWalk = 1000

// survey finds what the values behind interfaces need.
type survey struct {
	codec   *Codec
	needs   needs
	pointer bool // an interface holds a pointer, which decoding must follow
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
		s.pointer = s.pointer || held.Kind() == reflect.Pointer
		sh := s.codec.shapeOf(held.Type())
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
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			s.visitAny(v.Interface(), depth+1)
		}
	case reflect.Pointer:
		if !v.IsNil() {
			s.visit(v.Elem(), s.codec.shapeOf(v.Type().Elem()), depth+1)
		}
	case reflect.Slice, reflect.Array:
		element := s.codec.shapeOf(v.Type().Elem())
		for i := range v.Len() {
			s.visit(v.Index(i), element, depth+1)
		}
	case reflect.Map:
		element := s.codec.shapeOf(v.Type().Elem())
		for entries := v.MapRange(); entries.Next(); {
			s.visit(entries.Value(), element, depth+1)
		}
	case reflect.Struct:
		for _, i := range sh.walked {
			field := v.Field(i)
			s.visit(field, s.codec.shapeOf(field.Type()), depth+1)
		}
	}
}

// roundTime undoes the error of a tag 1 float, which is under a microsecond.
func roundTime(t time.Time) time.Time {
	rounded := t.Round(time.Microsecond)
	if rounded.Location() == time.Local {
		rounded = rounded.UTC()
	}
	return rounded
}

// settle rounds the times in a decoded value, and gives what is behind its
// interfaces the types encoding/json would.
func (c *Codec) settle(v reflect.Value, sh *shape) error {
	if !sh.settle {
		return nil
	}
	if isTime(v.Type()) {
		t := v.Addr().Interface().(*time.Time)
		*t = roundTime(*t)
		return nil
	}
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return nil
		}
		form, err := decodedForm(v.Interface())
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
		err := c.settle(v.Elem(), c.shapeOf(v.Type().Elem()))
		return err
	case reflect.Slice, reflect.Array:
		element := c.shapeOf(v.Type().Elem())
		for i := range v.Len() {
			err := c.settle(v.Index(i), element)
			if err != nil {
				return err
			}
		}
	case reflect.Map:
		element := c.shapeOf(v.Type().Elem())
		for _, key := range v.MapKeys() {
			settled := reflect.New(v.Type().Elem()).Elem()
			settled.Set(v.MapIndex(key))
			err := c.settle(settled, element)
			if err != nil {
				return err
			}
			v.SetMapIndex(key, settled)
		}
	case reflect.Struct:
		for _, i := range sh.settled {
			field := v.Field(i)
			err := c.settle(field, c.shapeOf(field.Type()))
			if err != nil {
				return err
			}
		}
	}
	return nil
}
