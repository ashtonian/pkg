package config

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// KeyOf returns the key of the field that field points at inside cfg:
//
//	key, err := config.KeyOf(&cfg, &cfg.DB.MaxConns) // "db.max_conns"
//
// It reads addresses, never values, so the field's contents do not matter,
// and never creates pointer targets: a field behind a nil pointer has no address in
// cfg and is an error. A struct, map or list field has a key of its own; an
// element of a map or list does not. A pointer to cfg itself, to memory
// outside it, to a field that is not a key (unexported, koanf:"-",
// koanf:",remain", a squashed struct) or to an address two fields of one type
// share (zero-sized fields) is an ErrKey error. Field must point into cfg —
// not into a copy of it.
func KeyOf[T, F any](cfg *T, field *F) (string, error) {
	if field == nil {
		err := fmt.Errorf("%w: nil field pointer", ErrKey)
		return "", err
	}
	keyOf, err := KeyOfValue(cfg, reflect.ValueOf(field).Elem())
	return keyOf, err
}

// KeyOfValue is [KeyOf] for a field known by reflection: field is the field
// itself, addressable, as reflect.Value.Field or a flag target gives it.
func KeyOfValue[T any](cfg *T, field reflect.Value) (string, error) {
	matches, err := MatchFields(cfg, []reflect.Value{field})
	if err != nil {
		return "", err
	}
	if matches[0].Path == "" {
		err = fmt.Errorf("%w: target is not an addressable config field", ErrKey)
		return "", err
	}
	keyOfValue := matches[0].Path
	return keyOfValue, nil
}

// MatchFields associates reflected targets, such as CLI flag destinations, with
// fields in cfg in one traversal. Results correspond to targets in the same
// order. A result with an empty Path means the target is not a config field:
// invalid/unaddressable values, cfg itself, skipped fields, collection elements
// and values outside cfg do not match. A field behind a nil pointer has no address.
//
// Matching reads addresses, not contents, and does not decode tags. It returns
// ErrSchema for invalid config metadata and ErrKey for nil cfg or ambiguous
// addresses (including shared zero-sized fields). Results and their indexes are
// caller-owned. They describe this call's cfg; call again after replacing pointers
// or targets. No instance addresses are retained in the metadata cache.
func MatchFields[T any](cfg *T, targets []reflect.Value) ([]Field, error) {
	if cfg == nil {
		err := fmt.Errorf("%w: nil config", ErrKey)
		return nil, err
	}
	root, err := schema.RootMetadata(reflect.TypeFor[T]())
	if err != nil {
		return nil, err
	}
	self := schema.Visit{Ptr: reflect.ValueOf(cfg).Pointer(), Type: reflect.TypeFor[T]()}
	matcher := fieldMatcher{wanted: map[schema.Visit]*fieldMatch{}, visiting: map[schema.Visit]bool{}}
	slots := make([]*fieldMatch, len(targets))
	for i, target := range targets {
		if !target.IsValid() || !target.CanAddr() {
			continue
		}
		at := schema.Visit{Ptr: target.Addr().Pointer(), Type: target.Type()}
		if at == self {
			continue
		}
		match := matcher.wanted[at]
		if match == nil {
			match = &fieldMatch{}
			matcher.wanted[at] = match
		}
		slots[i] = match
	}
	if len(matcher.wanted) > 0 {
		matcher.branch(schema.Cursor{}, root, reflect.ValueOf(cfg).Elem())
	}
	results := make([]Field, len(targets))
	for i, match := range slots {
		if match == nil || match.count == 0 {
			continue
		}
		if match.count > 1 {
			err = fmt.Errorf("%w: target %d matches %d config fields sharing an address", ErrKey, i, match.count)
			return nil, err
		}
		results[i] = Field(match.field)
		results[i].Index = slices.Clone(match.field.Index)
	}
	return results, nil
}

type fieldMatch struct {
	field schema.Field
	count int
}

type fieldMatcher struct {
	wanted   map[schema.Visit]*fieldMatch
	visiting map[schema.Visit]bool
}

func (f *fieldMatcher) branch(c schema.Cursor, n *schema.Node, v reflect.Value) {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	at := schema.Visit{Ptr: v.Addr().Pointer(), Type: v.Type()}
	if f.visiting[at] {
		return
	}
	f.visiting[at] = true
	defer delete(f.visiting, at)
	for _, sf := range n.Fields {
		fv, err := sf.Value(v)
		if err != nil {
			continue
		}
		match := f.wanted[schema.Visit{Ptr: fv.Addr().Pointer(), Type: fv.Type()}]
		if match == nil && sf.Node.Kind != schema.NodeBranch {
			continue
		}
		next := c.IntoField(sf)
		if match != nil {
			match.field = next.Owner
			match.count++
		}
		if sf.Node.Kind == schema.NodeBranch {
			f.branch(next, sf.Node, fv)
		}
	}
}

// keyRef is a key with its walk position.
type keyRef struct {
	path keypath.Path
	ord  []schema.OrdSeg
}
