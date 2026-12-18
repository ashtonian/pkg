package patch

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/quarry/core"
)

// DocumentValue is a value within a typed document as a whole write of one
// operation holds it, as a schema document publishes it: its type, and
// those of its members, elements or values that hold a rule on the
// operation, or hold values that do.
type DocumentValue struct {
	// Type is the value's declared Go type, Info its type as a document
	// member (core.MemberTypeOf), and Nullable whether it holds a JSON
	// null: a pointer, a map, a slice, an interface or a type that writes
	// null itself.
	Type     reflect.Type
	Info     core.TypeInfo
	Nullable bool
	// Members are a struct's members by JSON name.
	Members map[string]DocumentMember
	// Elem is a list's element, or a map's value.
	Elem *DocumentValue
}

// DocumentMember is one struct member of a DocumentValue: its value, and its
// rules on the operation.
type DocumentMember struct {
	DocumentValue
	// Wire is the form a quoted scalar travels in.
	Wire core.Wire
	// Default is the value a whole write of the operation that leaves the
	// member out gives it beyond its type's zero value, as its type writes
	// it, JSON: its default on the operation, or, for a struct held by
	// value, the object its own members' rules fill. nil where there is
	// none.
	Default json.RawMessage
	// Required reports a member a whole write of the operation refuses to
	// leave out: its required tag lists the operation, its type writes no
	// zero value (core.Date's), a struct held by value would be filled
	// with a member that is required, or the zero value it would be
	// written with breaks its constraints.
	Required bool
	// Enum and Bounds are its constraint tags.
	Enum   []string
	Bounds core.Bounds
}

// DocumentRulesOf is what a whole write of op holds a typed document of type
// t to (DocumentValue), nil where it holds no rule on op. A type the walk
// reaches again below itself is described to its first recurrence, whose
// members' rules are its own. A type whose rules cannot be compiled is the
// error Define gives for it (rulesOf).
func DocumentRulesOf(t reflect.Type, op core.WriteOperations) (*DocumentValue, error) {
	rules, err := rulesOf(t)
	if err != nil {
		return nil, err
	}
	walk := documentRulesWalk{op: op, onPath: map[*documentRules]bool{}}
	value, err := walk.value(rules, t)
	return value, err
}

// documentRulesWalk builds the DocumentValues of op, onPath the rules of
// the documents being described.
type documentRulesWalk struct {
	op     core.WriteOperations
	onPath map[*documentRules]bool
}

// describe is the DocumentValue of a value of type t, without the rules
// below it.
func describe(t reflect.Type) DocumentValue {
	value := DocumentValue{Type: t, Info: core.MemberTypeOf(t), Nullable: holdsJSONNull(t)}
	return value
}

// value is the DocumentValue of rules, a document of type t's, nil where
// they hold nothing to publish.
func (w documentRulesWalk) value(rules *documentRules, t reflect.Type) (*DocumentValue, error) {
	if rules == nil || w.onPath[rules] {
		return nil, nil
	}
	w.onPath[rules] = true
	defer delete(w.onPath, rules)
	value := describe(t)
	if rules.kind != reflect.Struct {
		elem, err := w.value(rules.elem, rules.elemType)
		if err != nil || elem == nil {
			return nil, err
		}
		value.Elem = elem
		withElem := &value
		return withElem, nil
	}
	members := map[string]DocumentMember{}
	for _, m := range rules.ordered {
		member, published, err := w.member(m)
		if err != nil {
			err = fmt.Errorf("member %q: %w", m.name, err)
			return nil, err
		}
		if published {
			members[m.name] = member
		}
	}
	if len(members) == 0 {
		return nil, nil
	}
	value.Members = members
	withMembers := &value
	return withMembers, nil
}

// member is m's DocumentMember, and whether it has anything to publish: a
// default or a requirement on the operation, a constraint, or a value below
// it that does.
func (w documentRulesWalk) member(m *memberRule) (DocumentMember, bool, error) {
	member := DocumentMember{DocumentValue: describe(m.t), Wire: m.wire, Enum: m.field.Enum(), Bounds: m.field.Bounds()}
	var err error
	member.Default, member.Required, err = m.leftOut(w.op)
	if err != nil {
		return DocumentMember{}, false, err
	}
	below, err := w.value(m.doc, m.t)
	if err != nil {
		return DocumentMember{}, false, err
	}
	if below != nil {
		member.Members, member.Elem = below.Members, below.Elem
	}
	published := member.Default != nil || member.Required || len(member.Enum) > 0 || !member.Bounds.IsZero() || below != nil
	return member, published, nil
}

// leftOut is what a whole write of op does with m where it leaves m out,
// as resolveDocument and the constraint walk decide it: the value it gives
// m beyond its type's zero value, as m's type writes it, JSON (nil for
// none), or whether it refuses to.
func (m *memberRule) leftOut(op core.WriteOperations) (json.RawMessage, bool, error) {
	r := newDocumentResolver(op)
	value, present, err := r.missing(m, 1, []string{m.name})
	if err != nil {
		return nil, false, err
	}
	if len(r.failures) > 0 {
		return nil, true, nil
	}
	written, kept, err := writtenMember(m.t, m.field.Tags().FieldNameOptions, value, present, false)
	if err != nil {
		return nil, false, err
	}
	if !kept {
		return nil, false, nil
	}
	var failures []stepFailure
	m.check(written, nil, &failures)
	if len(failures) > 0 {
		return nil, true, nil
	}
	if !present {
		return nil, false, nil
	}
	encoded, err := json.Marshal(written)
	if err != nil {
		err = fmt.Errorf("encoding the value of member %q left out: %w", m.name, err)
		return nil, false, err
	}
	document := json.RawMessage(encoded)
	return document, false, nil
}
