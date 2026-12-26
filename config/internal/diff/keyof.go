package diff

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"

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
	// Built here and not by IndexTargets: an index that never leaves this
	// call keeps its map on the stack, which a returned one cannot.
	index := Targets{
		values: targets,
		first:  map[schema.Visit]int{},
		next:   make([]int, len(targets)),
	}
	index.chain()
	matches, err := index.match(cfg)
	if err != nil {
		return nil, err
	}
	results := make([]F, len(targets))
	for _, match := range matches {
		results[match.target] = F(schema.CloneField(match.field))
	}
	return results, nil
}

// Targets is a set of values indexed by address and type, for matching many
// configs against (see config.TargetIndex). Its zero value holds none.
type Targets struct {
	// values is the slice the index was built from. Holding it keeps the
	// memory the addresses point into from being freed and reused by a
	// config matched later.
	values []reflect.Value
	// first is the position in values of the first target at an address,
	// and next[p] the position of the one after p at p's address, or
	// noTarget: two allocations for the whole index, however many targets
	// share addresses.
	first map[schema.Visit]int
	next  []int
}

// noTarget ends the chain of the targets at one address.
const noTarget = -1

// IndexTargets indexes targets, which may hold values that are invalid or
// have no address: they keep their position and match no field. The index
// keeps the slice, which the caller leaves unchanged from then on.
func IndexTargets(targets []reflect.Value) Targets {
	index := Targets{
		values: targets,
		first:  make(map[schema.Visit]int, len(targets)),
		next:   make([]int, len(targets)),
	}
	index.chain()
	return index
}

// chain fills first and next, which the caller has made, from values.
func (t *Targets) chain() {
	// Backwards, so that each address's chain runs from its lowest position
	// up.
	for position := len(t.values) - 1; position >= 0; position-- {
		t.next[position] = noTarget
		target := t.values[position]
		if !target.IsValid() || !target.CanAddr() {
			continue
		}
		at := schema.Visit{Ptr: target.Addr().Pointer(), Type: target.Type()}
		later, found := t.first[at]
		if found {
			t.next[position] = later
		}
		t.first[at] = position
	}
}

// MatchTargets is the targets that are fields of the config cfg points at,
// each as the caller declares a match (see config.MatchTargets).
func MatchTargets[M any](cfg reflect.Value, targets *Targets, as func(target int, field schema.Field) M) ([]M, error) {
	matches, err := targets.match(cfg)
	if err != nil {
		return nil, err
	}
	results := make([]M, len(matches))
	for i, match := range matches {
		field := schema.CloneField(match.field)
		results[i] = as(match.target, field)
	}
	return results, nil
}

// targetMatch is a target, by its position, and the field at its address.
type targetMatch struct {
	target int
	field  schema.Field
}

// match walks the config cfg points at once and returns the targets that
// are fields of it, in the order of their positions. The fields' indexes are
// the walk's: a caller that returns one clones it.
func (t *Targets) match(cfg reflect.Value) ([]targetMatch, error) {
	if cfg.IsNil() {
		err := fmt.Errorf("%w: nil config", cfgerr.ErrKey)
		return nil, err
	}
	root, err := schema.RootMetadata(cfg.Type().Elem())
	if err != nil {
		return nil, err
	}
	if len(t.first) == 0 {
		return nil, nil
	}
	// Room for a target at each of the config's own fields, the usual case,
	// and for no more than the config has: the index may hold thousands of
	// targets that belong to other configs.
	room := min(len(t.next), len(root.Fields))
	matches := make([]targetMatch, 0, room)
	walk := fieldWalk{targets: t, visiting: map[schema.Visit]bool{}}
	matches = walk.branch(matches, schema.Cursor{}, root, cfg.Elem())
	slices.SortFunc(matches, func(a, b targetMatch) int {
		order := cmp.Compare(a.target, b.target)
		return order
	})
	// Two fields of one type at one address, zero-sized ones or the same
	// section behind two pointers, both match a target there.
	for i := 1; i < len(matches); i++ {
		target := matches[i].target
		if matches[i-1].target != target {
			continue
		}
		count := 2
		for _, later := range matches[i+1:] {
			if later.target != target {
				break
			}
			count++
		}
		err = fmt.Errorf("%w: target %d matches %d config fields sharing an address", cfgerr.ErrKey, target, count)
		return nil, err
	}
	return matches, nil
}

// fieldWalk is one walk of a config for the fields that targets address.
// The matches are not kept here: a walk that stored them in itself would
// move its maps, and the index's, to the heap.
type fieldWalk struct {
	targets  *Targets
	visiting map[schema.Visit]bool
}

// branch appends to matches the targets that are fields of the struct v, of
// the node n at the cursor c, or of the structs beneath it.
func (w *fieldWalk) branch(matches []targetMatch, c schema.Cursor, n *schema.Node, v reflect.Value) []targetMatch {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return matches
		}
		v = v.Elem()
	}
	at := schema.Visit{Ptr: v.Addr().Pointer(), Type: v.Type()}
	if w.visiting[at] {
		return matches
	}
	w.visiting[at] = true
	defer delete(w.visiting, at)
	for _, sf := range n.Fields {
		fv, err := sf.Value(v)
		if err != nil {
			continue
		}
		position, wanted := w.targets.first[schema.Visit{Ptr: fv.Addr().Pointer(), Type: fv.Type()}]
		if !wanted && sf.Node.Kind != schema.NodeBranch {
			continue
		}
		next := c.IntoField(sf)
		if wanted {
			for ; position != noTarget; position = w.targets.next[position] {
				matches = append(matches, targetMatch{target: position, field: next.Owner})
			}
		}
		if sf.Node.Kind == schema.NodeBranch {
			matches = w.branch(matches, next, sf.Node, fv)
		}
	}
	return matches
}

// KeyRef is a key with its walk position.
type KeyRef struct {
	Path keypath.Path
	Ord  []schema.OrdSeg
}
