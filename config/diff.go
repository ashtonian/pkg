package config

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/config/internal/diff"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// Value is one side of a [Change]: whether a value is there, and its text
// when it may be shown.
type Value struct {
	// Present is false when the key does not exist on this side: an entry
	// not in the map, an element past the list's end, a field beneath a nil
	// struct pointer.
	Present bool `json:"present"`
	// Nil reports a nil pointer, map, slice or interface.
	Nil bool `json:"nil,omitempty"`
	// Type is the value's Go type, with struct tags omitted: the dynamic
	// type for an interface.
	Type string `json:"type,omitempty"`
	// Text is the value's %v text. It is empty for a structural change, and
	// "[REDACTED]" when withheld whole, or text with recognized credentials
	// replaced when Redacted reports partial shape-based redaction.
	Text string `json:"text,omitempty"`
	// Redacted reports a value inspect.PrintRedacted would redact.
	Redacted bool `json:"redacted,omitempty"`
}

// Change is one key whose value differs between two configs.
type Change struct {
	// Key is the runtime key (db.host, items[0].port, named["primary"].port).
	// One kind of change holds a pattern: section[*], the keys a sensitive
	// config:",remain" field collects, compared whole. It is the remain
	// field's own Field.Path; ParseKey reads it, and it is Within section,
	// but CanonicalKey refuses it as not concrete, since it names no one
	// key. A remain field that is not sensitive has a change per key it
	// collects (plugins.foo), with no pattern.
	Key string `json:"key"`
	// Structural reports a change to a struct, map, list or interface itself
	// rather than to a value inside it: it appeared, disappeared, became nil
	// or non-nil, or an interface's value changed to or from a struct, map or
	// list of another type. Old and New then describe presence and type
	// only; the keys beneath it that changed are changes of their own.
	Structural bool `json:"structural,omitempty"`
	// Field is the declared field Key belongs to, as [FieldFor] reports it.
	// Its Tag is metadata for code: printing a Change withholds the tag of a
	// sensitive field, as [Field.Format] does.
	Field Field `json:"-"`
	Old   Value `json:"old"`
	New   Value `json:"new"`
}

// Diff compares two configs of type T, a struct, and returns every key whose
// value differs, in walk order: fields as declared, map entries by their
// keys' sorted text (ports["80"], levels["WARN"]), list elements by index.
// Keys are spelled as CanonicalKey spells them, a key beneath an interface
// as a field wherever it can be one (extra.x). A nil config has no keys. It
// compares decoded values, never their text, and neither input is changed.
//
//   - Lists compare by index: removing the first of three elements changes
//     the first two and removes the third. Map entries compare by key; an
//     added or removed entry is a change of every key beneath it.
//   - A struct, map, list or interface that appears, disappears or turns
//     nil, or a nil collection becoming empty, is a Structural change at its
//     key, followed by the keys beneath it that changed. An interface whose
//     value changes type, or turns nil, is compared whole: one change at its
//     key, Structural when either value is a struct, map or list.
//   - Values decoded whole — scalars, self-decoding structs, maps whose
//     keys have no text — compare with reflect.DeepEqual: no Equal or String
//     method decides, so two time.Time values for one instant in different
//     locations differ, and NaN never equals itself.
//   - A value inspect.PrintRedacted would redact is redacted on both sides; a
//     sensitive map, list or interface is compared whole, so the keys it
//     holds, which may themselves be secrets, are never listed.
//   - A pointer, map or slice that leads back to one it lies within, on
//     either side, is compared whole there, so a cycle ends.
//   - A key a config:",remain" field collects is a key of its struct
//     (plugins.foo), after the struct's fields and by name, whose Field is
//     the remain field. A sensitive remain field is compared whole, as a
//     sensitive map is: one change at section[*], redacted, there while the
//     field collects a key, so an empty one and a nil one are alike. Its
//     Key is the one that holds a pattern, so [CanonicalKey] refuses it as
//     not concrete; ParseKey reads it.
//
// A T that is not a struct, a struct whose keys cannot be told apart, an
// interface holding such a struct, and a non-nil func, channel or unsafe
// pointer anywhere in either config — inside a value compared whole
// included — are ErrSchema errors.
func Diff[T any](old, next *T) ([]Change, error) {
	changes, err := diff.Configs(old, next, asChange)
	return changes, err
}

// RestartChanges returns caller-owned changes whose resolved class is restart.
// It is an offline declaration check, independent of runtime applier ownership.
func RestartChanges(changes []Change) []Change {
	if changes == nil {
		return nil
	}
	restart := []Change{}
	for _, c := range changes {
		if c.Field.Reload != ReloadRestart {
			continue
		}
		c.Field.Index = slices.Clone(c.Field.Index)
		restart = append(restart, c)
	}
	return restart
}

// asChange is c as the public API declares it.
func asChange(c diff.Change) Change {
	change := Change{
		Key:        c.Key,
		Structural: c.Structural,
		Field:      Field(c.Field),
		Old:        Value(c.Old),
		New:        Value(c.New),
	}
	return change
}

// KeyOf returns the key of the field that field points at inside cfg:
//
//	key, err := config.KeyOf(&cfg, &cfg.DB.MaxConns) // "db.max_conns"
//
// It reads addresses, never values, so the field's contents do not matter,
// and never creates pointer targets: a field behind a nil pointer has no address in
// cfg and is an error. A struct, map or list field has a key of its own; an
// element of a map or list does not. A pointer to cfg itself, to memory
// outside it, to a field that is not a key (unexported, config:"-",
// config:",remain", a squashed struct) or to an address two fields of one type
// share (zero-sized fields) is an ErrKey error. Field must point into cfg —
// not into a copy of it.
func KeyOf[T, F any](cfg *T, field *F) (string, error) {
	if field == nil {
		err := fmt.Errorf("%w: nil field pointer", ErrKey)
		return "", err
	}
	key, err := KeyOfValue(cfg, reflect.ValueOf(field).Elem())
	return key, err
}

// KeyOfValue is [KeyOf] for a field known by reflection: field is the field
// itself, addressable, as reflect.Value.Field or a flag target gives it.
func KeyOfValue[T any](cfg *T, field reflect.Value) (string, error) {
	key, err := diff.KeyOf(reflect.ValueOf(cfg), field)
	return key, err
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
//
// Each call indexes its targets. To match several configs against the same
// targets, index them once with [IndexTargets] and call [MatchTargets].
func MatchFields[T any](cfg *T, targets []reflect.Value) ([]Field, error) {
	fields, err := diff.MatchFields[Field](reflect.ValueOf(cfg), targets)
	return fields, err
}

// TargetIndex is a set of reflected targets, such as the destinations of
// every flag of a CLI, indexed by address for [MatchTargets]. One index
// serves any number of configs, of any types, and each match costs the
// config's own fields whatever the number of targets.
//
// A TargetIndex never changes and is safe for concurrent use. It holds the
// targets, so the memory they point into stays allocated while the index is
// in use. Build another after replacing a target or a pointer that leads to
// one. The zero value holds no targets.
type TargetIndex struct {
	targets diff.Targets
}

// IndexTargets returns the index of targets. Building it costs time and
// memory in proportion to len(targets). An invalid or unaddressable value
// keeps its position and matches no field.
func IndexTargets(targets []reflect.Value) *TargetIndex {
	owned := slices.Clone(targets)
	index := &TargetIndex{targets: diff.IndexTargets(owned)}
	return index
}

// TargetMatch is one target of a [TargetIndex] and the field of a config it
// is.
type TargetMatch struct {
	// Target is the target's position in the slice [IndexTargets] took.
	Target int
	// Field is the config field at the target's address, as [MatchFields]
	// returns it.
	Field Field
}

// MatchTargets returns the targets of index that are fields of cfg, by
// ascending position. It matches what [MatchFields] matches and fails as it
// does, and leaves out the targets MatchFields returns an empty Field for,
// so its time and memory follow the number of cfg's fields and not the
// number of targets:
//
//	index := config.IndexTargets(targets) // once, for every config
//	matches, err := config.MatchTargets(&cfg, index)
//
// Targets that share an address each have a match. Results and their indexes
// are caller-owned, and describe cfg as it is during the call. A nil index
// holds no targets.
func MatchTargets[T any](cfg *T, index *TargetIndex) ([]TargetMatch, error) {
	if index == nil {
		index = &TargetIndex{}
	}
	matches, err := diff.MatchTargets(reflect.ValueOf(cfg), &index.targets, asTargetMatch)
	return matches, err
}

// asTargetMatch is a match as the public API declares it.
func asTargetMatch(target int, field schema.Field) TargetMatch {
	match := TargetMatch{Target: target, Field: Field(field)}
	return match
}
