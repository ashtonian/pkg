package config

import (
	"reflect"

	"github.com/ashtonian/pkg/config/internal/decode"
)

// decodeHookOf is hook, a function of one of the three shapes [WithDecodeHook]
// takes, as the decoder calls one. It is nil for a nil function and for
// anything else.
func decodeHookOf(hook any) decode.Hook {
	v := reflect.ValueOf(hook)
	isFunc := v.Kind() == reflect.Func && !v.IsNil()
	if !isFunc {
		return nil
	}
	byValue := reflect.TypeFor[decode.Hook]()
	byType := reflect.TypeFor[func(reflect.Type, reflect.Type, any) (any, error)]()
	byKind := reflect.TypeFor[func(reflect.Kind, reflect.Kind, any) (any, error)]()
	given := v.Type()
	switch {
	case given.ConvertibleTo(byValue):
		h := v.Convert(byValue).Interface().(decode.Hook)
		return h
	case given.ConvertibleTo(byType):
		typed := v.Convert(byType).Interface().(func(reflect.Type, reflect.Type, any) (any, error))
		h := func(from, to reflect.Value) (any, error) {
			if !from.IsValid() {
				out, err := typed(reflect.TypeFor[any](), to.Type(), nil)
				return out, err
			}
			out, err := typed(from.Type(), to.Type(), from.Interface())
			return out, err
		}
		return h
	case given.ConvertibleTo(byKind):
		kinded := v.Convert(byKind).Interface().(func(reflect.Kind, reflect.Kind, any) (any, error))
		h := func(from, to reflect.Value) (any, error) {
			if !from.IsValid() {
				out, err := kinded(reflect.Invalid, to.Kind(), nil)
				return out, err
			}
			out, err := kinded(from.Kind(), to.Kind(), from.Interface())
			return out, err
		}
		return h
	}
	return nil
}

// composeDecodeHooks is hooks as one, each handed what the one before it
// returned: nil for none. from is not valid after one that returned nil.
func composeDecodeHooks(hooks []decode.Hook) decode.Hook {
	if len(hooks) == 0 {
		return nil
	}
	composed := func(from, to reflect.Value) (any, error) {
		var data any
		for _, hook := range hooks {
			out, err := hook(from, to)
			if err != nil {
				return nil, err
			}
			held, isValue := out.(reflect.Value)
			if !isValue {
				held = reflect.ValueOf(out)
			}
			data, from = out, held
		}
		return data, nil
	}
	return composed
}
