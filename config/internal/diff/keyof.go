package diff

import (
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// KeyOf is the key of field, addressable, in the config cfg points at (see
// config.KeyOf).
func KeyOf(cfg, field reflect.Value) (string, error) {
	matches, err := MatchFields[schema.Field](cfg, []reflect.Value{field})
	if err != nil {
		return "", err
	}
	if matches[0].Path == "" {
		err = fmt.Errorf("%w: target is not an addressable config field", cfgerr.ErrKey)
		return "", err
	}
	key := matches[0].Path
	return key, nil
}

// MatchFields is the field of the config cfg points at that each target is,
// as the caller declares a field (see config.MatchFields).
func MatchFields[F schema.FieldType](cfg reflect.Value, targets []reflect.Value) ([]F, error) {
	if cfg.IsNil() {
		err := fmt.Errorf("%w: nil config", cfgerr.ErrKey)
		return nil, err
	}
	root, err := schema.RootMetadata(cfg.Type().Elem())
	if err != nil {
		return nil, err
	}
	self := schema.Visit{Ptr: cfg.Pointer(), Type: cfg.Type().Elem()}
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
		matcher.branch(schema.Cursor{}, root, cfg.Elem())
	}
	results := make([]F, len(targets))
	for i, match := range slots {
		if match == nil || match.count == 0 {
			continue
		}
		if match.count > 1 {
			err = fmt.Errorf("%w: target %d matches %d config fields sharing an address", cfgerr.ErrKey, i, match.count)
			return nil, err
		}
		results[i] = F(schema.CloneField(match.field))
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

// KeyRef is a key with its walk position.
type KeyRef struct {
	Path keypath.Path
	Ord  []schema.OrdSeg
}
