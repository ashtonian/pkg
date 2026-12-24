package validate

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-playground/validator/v10"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// DefaultRules refuses a validate tag the default validator would meet on
// every validation of a value of T and cannot read — an undefined rule,
// keys without dive, an empty rule — which it would otherwise panic on in
// the middle of a load. Each tag is parsed once per type, and no rule runs.
func DefaultRules(t reflect.Type) error {
	e := schema.EntryOf(t)
	if e.Err != nil {
		return e.Err
	}
	e.Rules.Do(func() { e.RulesErr = unreadableRules(e.Node.Type) })
	return e.RulesErr
}

// unreadableRules parses, with the default validator's own parser (v), the
// validate tag of every field v reads on every validation of a value of
// root, whatever the value holds: the fields of root and of each struct it
// holds by value, as go-playground descends to them —
//
//   - every exported or embedded field not tagged validate:"-", those
//     tagged config:"-" and the structs that decode themselves from text
//     included;
//   - into a field's struct, time.Time and types convertible to it aside,
//     once its rules pass: v reads every tag of a struct it meets, and goes
//     on into the fields' values unless the rules reaching the struct say
//     structonly; nostructlevel stops before it;
//   - through a dive into an array of one or more elements, which holds
//     them whatever the value: each element is walked as a field of the
//     element type with the rules after the dive.
//
// On each of those structs' fields whose values v walks, it also refuses a
// dive v cannot take on the field's type, which v panics on whenever it
// applies it (see [misappliedDive]).
//
// A struct v reaches only when a value puts it there is left to validation
// (see [Default]): one behind a pointer, a map, a slice or an
// interface, one beneath an omitempty or omitzero rule, and one whose value
// v replaces with its own ValidatorValue. An array of no elements is never
// walked.
func unreadableRules(root reflect.Type) error {
	w := ruleWalk{read: map[reflect.Type]bool{}, walked: map[reflect.Type]bool{}}
	w.fields(root, true)
	err := errors.Join(w.errs...)
	return err
}

// ruleWalk is one unreadableRules walk. read holds the structs whose tags
// it has read, and walked those whose fields' values it has walked: a
// type's tags do not depend on the path reaching it.
type ruleWalk struct {
	read   map[reflect.Type]bool
	walked map[reflect.Type]bool
	errs   []error
}

// value walks what a field of type t holds by value — a struct, or the
// elements a dive reaches in an array — which v meets on every validation
// unless rules, the field's rules, stop it first.
func (w *ruleWalk) value(t reflect.Type, rules []string) {
	if validatedAsOther(t) {
		return
	}
	for i, rule := range rules {
		step := stepOf(rule)
		switch step {
		case stepStop, stepWhenSet:
			// Whether v reads on past omitempty or omitzero is the value's.
			return
		case stepStructOnly:
			if walksFields(t) {
				w.fields(t, false)
			}
			return
		case stepDive:
			// A slice, a map or a pointer may hold no element; an array
			// holds its length's worth whatever the value.
			matched := t.Kind() == reflect.Array && t.Len() > 0
			if matched {
				w.value(t.Elem(), rules[i+1:])
			}
			return
		}
	}
	if walksFields(t) {
		w.fields(t, true)
	}
}

// fields reads the validate tags of struct t's fields as v does on meeting
// t, and, when descend, walks the fields' values.
func (w *ruleWalk) fields(t reflect.Type, descend bool) {
	read := validatorFields(t)
	if !w.read[t] {
		w.read[t] = true
		w.errs = append(w.errs, read.problems...)
	}
	if !descend || w.walked[t] {
		return
	}
	w.walked[t] = true
	for _, f := range read.fields {
		problem := misappliedDive(f.typ, f.rules)
		if problem != "" {
			w.errs = append(w.errs, fmt.Errorf("%w: field %s of %s has a validate tag the validator cannot apply: %s", cfgerr.ErrSchema, f.name, gowalker.TypeText(t), problem))
			continue
		}
		w.value(f.typ, f.rules)
	}
}

// ruleStep is what go-playground does with a field's value at one of the
// field's rules, as its traverseField reads them in order.
type ruleStep int

const (
	// stepRun runs the rule and reads the next.
	stepRun ruleStep = iota
	// stepStop walks nothing beneath the value: nostructlevel, endkeys.
	stepStop
	// stepWhenSet reads on only when the value is set: omitempty, omitzero.
	// A value they stop at holds no pointer, map or slice element.
	stepWhenSet
	// stepStructOnly reads a struct's tags and walks none of its fields'
	// values.
	stepStructOnly
	// stepDive walks each element of a slice, an array or a map with the
	// rules after the dive, and ends the field's own rules.
	stepDive
)

func stepOf(rule string) ruleStep {
	switch rule {
	case "nostructlevel", "endkeys":
		return stepStop
	case "omitempty", "omitzero":
		return stepWhenSet
	case "structonly":
		return stepStructOnly
	case "dive":
		return stepDive
	}
	return stepRun
}

// walksFields reports whether v, meeting a value of type t once a field's
// rules are read, goes on into its fields: a struct, time.Time and the
// types convertible to it aside.
func walksFields(t reflect.Type) bool {
	ok := t.Kind() == reflect.Struct && !t.ConvertibleTo(reflect.TypeFor[time.Time]())
	return ok
}

// structRules is a struct type as the default validator reads it on first
// meeting a value of it: the fields it walks, in order, and the tags it
// cannot read, on any of which it panics before walking a field.
type structRules struct {
	fields   []readRules
	problems []error
}

// readRules is a field whose validate tag v reads, and its rules: name is
// its Go name and alt the validator's (see [schema.FieldName]), as its namespaces
// spell them.
type readRules struct {
	index int
	name  string
	alt   string
	typ   reflect.Type
	rules []string
}

// validatorFields is struct type t as the default validator reads it, read
// once per type for the life of the process, as the validator's own cache
// keeps it.
func validatorFields(t reflect.Type) *structRules {
	read, ok := readStructs.Load(t)
	if ok {
		fields := read.(*structRules)
		return fields
	}
	read, _ = readStructs.LoadOrStore(t, readStruct(t))
	fields := read.(*structRules)
	return fields
}

// readStructs holds each struct type's rules: reflect.Type → *structRules.
var readStructs sync.Map //nolint:gochecknoglobals // process-wide cache of immutable per-type data, bounded by the program's types

// misappliedDive is the dive in rules, a field's rules, that v cannot take
// on t, the field's type, through pointers as v follows them: a dive on a
// kind that is not a slice, an array or a map, or keys after a dive on a
// slice or an array. v panics on one whenever it applies it, so the tag is
// wrong whatever the field holds: a collection's dive is applied to each
// element it holds. It is "" when the dives apply, where a value decides
// what v walks — an interface, a type v validates as its ValidatorValue —
// and past a dive into an array of no elements, which v never applies.
func misappliedDive(t reflect.Type, rules []string) string {
	for i, rule := range rules {
		if validatedAsOther(t) {
			return ""
		}
		t = schema.DerefType(t)
		step := stepOf(rule)
		switch step {
		case stepStop, stepStructOnly:
			return "" // v goes no further
		case stepDive:
		default:
			continue
		}
		after := rules[i+1:]
		keys := len(after) > 0 && after[0] == "keys"
		kind := t.Kind()
		switch kind {
		case reflect.Interface:
			return ""
		case reflect.Slice, reflect.Array:
			matched := t.Kind() == reflect.Array && t.Len() == 0
			if matched {
				return ""
			}
			if keys {
				dive := fmt.Sprintf("keys after a dive on %s, which is not a map", gowalker.TypeText(t))
				return dive
			}
			dive := misappliedDive(t.Elem(), after)
			return dive
		case reflect.Map:
			if !keys {
				dive := misappliedDive(t.Elem(), after)
				return dive
			}
			// The keys' rules run to endkeys or to the tag's end; the rest
			// are the values'.
			end := slices.Index(after, "endkeys")
			if end < 0 {
				end = len(after)
			}
			problem := misappliedDive(t.Key(), after[1:end])
			if problem != "" || end == len(after) {
				return problem
			}
			dive := misappliedDive(t.Elem(), after[end+1:])
			return dive
		default:
			dive := fmt.Sprintf("dive on %s, which is not a slice, an array or a map", gowalker.TypeText(t))
			return dive
		}
	}
	return ""
}

// validatedAsOther reports whether v validates a value of t, or a value t
// points to, as the ValidatorValue it returns rather than as itself.
func validatedAsOther(t reflect.Type) bool {
	base := schema.DerefType(t)
	for {
		typeFor := reflect.TypeFor[validator.Valuer]()
		if t.Implements(typeFor) {
			return true
		}
		if t == base {
			return false
		}
		t = t.Elem()
	}
}

// readStruct reads the validate tag of each field of struct t that the
// default validator reads, recording each tag it cannot read. The fields
// it returns are those whose tags read.
func readStruct(t reflect.Type) *structRules {
	read := &structRules{}
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("validate")
		if !f.IsExported() && !f.Anonymous || tag == "-" {
			continue
		}
		var rules []string
		if tag != "" {
			problem := unreadableRule(DefaultValidator(), tag)
			if problem != "" {
				// The validator's complaint names the rule by the part before
				// '=', and the field; a tag holds the source's own text, never
				// a field's value.
				read.problems = append(read.problems, fmt.Errorf("%w: field %s of %s has a validate tag the validator cannot read: %s", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t), problem))
				continue
			}
			rules = strings.Split(tag, ",")
		}
		read.fields = append(read.fields, readRules{index: i, name: f.Name, alt: schema.FieldName(f), typ: f.Type, rules: rules})
	}
	return read
}

// unreadableRule parses tag as v does when it first meets a struct, and
// returns what v panicked with when it could not. Validating a nil value
// reaches no rule, so nothing but the parse runs.
func unreadableRule(v *validator.Validate, tag string) (problem string) {
	defer func() {
		r := recover()
		if r != nil {
			problem = strings.TrimSuffix(fmt.Sprint(r), " on field ''")
		}
	}()
	_ = v.Var(nil, tag)
	return ""
}
