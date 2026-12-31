package config

import (
	"reflect"

	"github.com/ashtonian/pkg/config/internal/deepcopy"
)

// Clone returns a copy of v that can be changed without changing v. A config
// a reloader has published is shared by every reader, so a caller that wants
// to change one changes a Clone of it.
//
// The copy has its own maps, slices, array elements, pointer targets and
// interface values, wherever v's exported fields lead to them, those an
// unexported embedded struct promotes included. What v shares with itself,
// cycles included, the copy shares with itself in the same way.
//
// Other unexported fields, channels and functions are not looked into: the
// copy holds the same value as v, and with it whatever that value points at. A
// *time.Location is kept as well, since nothing can change one.
func Clone[T any](v T) T {
	var clone T
	copied := deepcopy.Value(reflect.ValueOf(&v).Elem())
	reflect.ValueOf(&clone).Elem().Set(copied)
	return clone
}
