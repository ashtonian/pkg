package validate

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// Validatable is what config.Validatable has, as this layer calls it.
type Validatable interface {
	Validate() error
}

var validatableType = reflect.TypeFor[Validatable]() //nolint:gochecknoglobals // immutable reflect type

// Methods runs the Validate method of everything cfg, a pointer to a config
// struct, holds under a key, and then cfg's own. A value's method runs after
// those of what it holds, and not at all when one of them failed: it may rely
// on what they check. The error is every failure, each named by its key, cut
// short above the keys of a sensitive container.
func Methods(cfg any) error {
	v := reflect.ValueOf(cfg)
	root, err := schema.Root(schema.DerefType(v.Type()))
	if err != nil {
		return err
	}
	w := &methodWalk{root: root, onPath: map[schema.Visit]bool{}}
	w.value(v, root, nil)
	if w.err != nil {
		return w.err
	}
	if len(w.failures) == 0 {
		return nil
	}
	texts := make([]string, len(w.failures))
	causes := make([]error, len(w.failures))
	for i, failed := range w.failures {
		texts[i], causes[i] = failed.text, failed.cause
	}
	cause := causes[0]
	if len(causes) > 1 {
		cause = errors.Join(causes...)
	}
	violation := &Error{
		Msg:   fmt.Sprintf("%s: %s", cfgerr.ErrValidation, strings.Join(texts, "; ")),
		Cause: cause,
	}
	return violation
}

// methodFailure is what a Validate method returned, and how the load says it.
type methodFailure struct {
	text  string
	cause error
}

// methodWalk runs the Validate methods of a config value.
type methodWalk struct {
	root *schema.Node
	// onPath holds the pointers the walk is inside of: a hook can leave a cycle.
	onPath   map[schema.Visit]bool
	failures []methodFailure
	err      error // why a type has no schema
}

// value runs the methods of what v, at key at, holds, then v's own. It reports
// whether every one passed.
func (w *methodWalk) value(v reflect.Value, node *schema.Node, at keypath.Path) bool {
	kind := v.Kind()
	for kind == reflect.Pointer {
		if v.IsNil() {
			return true
		}
		visit := schema.VisitOf(v)
		if w.onPath[visit] {
			return true
		}
		w.onPath[visit] = true
		defer delete(w.onPath, visit)
		v = v.Elem()
		kind = v.Kind()
	}
	if kind == reflect.Interface {
		return true
	}
	passed := true
	switch node.Kind {
	case schema.NodeBranch:
		passed = w.branch(v, node, at)
	case schema.NodeMap:
		if hasMethod(node.Elem.Type) {
			passed = w.entries(v, node, at)
		}
	case schema.NodeList:
		if hasMethod(node.Elem.Type) {
			passed = w.elements(v, node, at)
		}
	}
	if !passed || w.err != nil {
		return false
	}
	passed = w.run(v, at)
	return passed
}

// branch runs the methods beneath struct v: its keys' values, then the structs
// it embeds without a key of their own, the innermost first. Their keys are
// v's, and so is the key a failure of theirs is named by.
func (w *methodWalk) branch(v reflect.Value, node *schema.Node, at keypath.Path) bool {
	passed := true
	for member, held := range node.Members(schema.Side{}, schema.Resolve(v), false) {
		declared := schema.DerefType(member.Declared())
		if !held[1].IsValid() || !hasMethod(declared) {
			continue
		}
		memberNode, err := member.Node(schema.MetadataOf)
		if err != nil {
			w.err = err
			return false
		}
		memberPassed := w.value(held[1], memberNode, at.Child(member.Seg))
		passed = passed && memberPassed
	}
	for _, index := range embedded(node) {
		owner, err := v.FieldByIndexErr(index)
		if err != nil {
			continue // a nil embedded pointer is on the way
		}
		owner = schema.DerefValue(owner)
		if !owner.IsValid() {
			continue
		}
		ownerPassed := w.run(owner, at)
		passed = passed && ownerPassed
	}
	return passed
}

// embedded is the index of each struct a branch squashes into itself, the
// innermost first.
func embedded(node *schema.Node) [][]int {
	var owners [][]int
	for _, declared := range node.View.Root().Declarations() {
		if declared.State == gowalker.InlineOwner {
			owners = append(owners, declared.Index)
		}
	}
	slices.SortStableFunc(owners, func(a, b []int) int {
		deeper := len(b) - len(a)
		return deeper
	})
	return owners
}

func (w *methodWalk) entries(v reflect.Value, node *schema.Node, at keypath.Path) bool {
	passed := true
	for name, held := range schema.JoinEntries(schema.MapRead{}, schema.ReadMap(node.Keys, schema.Resolve(v))) {
		entryPassed := w.value(held[1], node.Elem, at.Key(name))
		passed = passed && entryPassed
	}
	return passed
}

func (w *methodWalk) elements(v reflect.Value, node *schema.Node, at keypath.Path) bool {
	passed := true
	for i := range v.Len() {
		elementPassed := w.value(v.Index(i), node.Elem, at.Index(i))
		passed = passed && elementPassed
	}
	return passed
}

// run calls v's own Validate method, with a value or a pointer receiver. A
// value read through an unexported field has none that can be called.
func (w *methodWalk) run(v reflect.Value, at keypath.Path) bool {
	if !v.CanInterface() {
		return true
	}
	if !v.CanAddr() {
		held := reflect.New(v.Type()).Elem()
		held.Set(v)
		v = held
	}
	own, ok := v.Addr().Interface().(Validatable)
	if !ok {
		return true
	}
	err := own.Validate()
	if err == nil {
		return true
	}
	text := err.Error()
	if len(at) > 0 {
		text = fmt.Sprintf("%s: %s", schema.DiagnosticPath(w.root, at).OrRoot(), text)
	}
	w.failures = append(w.failures, methodFailure{text: text, cause: err})
	return false
}

// hasMethod reports whether a value of t can have a Validate method the walk
// runs: its own, or one of something it holds.
func hasMethod(t reflect.Type) bool {
	known, ok := hasMethodCache.Load(t)
	if ok {
		has := known.(bool)
		return has
	}
	has := reachesMethod(t, map[reflect.Type]bool{})
	hasMethodCache.Store(t, has)
	return has
}

// hasMethodCache maps a reflect.Type to a bool.
var hasMethodCache sync.Map //nolint:gochecknoglobals // process-wide cache of immutable per-type data, bounded by the program's types

func reachesMethod(t reflect.Type, seen map[reflect.Type]bool) bool {
	t = schema.DerefType(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	kind := t.Kind()
	if kind == reflect.Interface {
		return false
	}
	pointer := reflect.PointerTo(t)
	if pointer.Implements(validatableType) {
		return true
	}
	switch kind {
	case reflect.Map, reflect.Slice, reflect.Array:
		reaches := reachesMethod(t.Elem(), seen)
		return reaches
	case reflect.Struct:
		for i := range t.NumField() {
			field := t.Field(i)
			reaches := reachesMethod(field.Type, seen)
			if reaches {
				return true
			}
		}
	}
	return false
}
