package patch

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// documentRules are what a write holds a typed document of one Go type to
// beyond what decoding it checks: the rules its struct members declare by
// their tags (core.Field's MemberRules, Enum and Bounds), at any depth. A
// struct's rules name each of its members; a map's or a list's are its
// values' or elements' rules. A type whose document is its own (an
// interface, json.RawMessage, a type that decodes itself), []byte and a
// scalar have none: nil. They are compiled once per type (rulesOf) and
// read-only after.
type documentRules struct {
	kind reflect.Kind
	// members are a struct's members by JSON name, every one encoding/json
	// writes, and ordered the same in name order, the order their failures
	// are reported in.
	members map[string]*memberRule
	ordered []*memberRule
	// elemType is a map's value type or a list's element type, and elem
	// its rules.
	elemType reflect.Type
	elem     *documentRules
	// fills reports a struct a whole write that leaves a member out gives
	// more than encoding/json's zero value, or refuses: a member with a
	// default, a required member, one whose zero value is written by no
	// value (memberRule.unwritten) and one opened as an object whose own
	// rules fill (memberRule.opens).
	fills bool
	// constrained reports a member with a constraint tag at any depth.
	constrained bool
}

// memberRule is what a write holds one struct member to.
type memberRule struct {
	name  string
	field *core.Field
	// t is the member's declared type, doc its document's rules.
	t   reflect.Type
	doc *documentRules
	// rules are its default and the operations it is defaulted and
	// required on, and defaultValue the default decoded: a document no
	// write changes, copied where it is written.
	rules        core.MemberRules
	defaultValue any
	// info is its value's type as a document's member, wire the form a
	// quoted scalar travels in, validators its enum's and bounds' (as a
	// column's), and items its element counts.
	info       core.TypeInfo
	wire       core.Wire
	validators []Validator
	items      core.Bounds
	// unwritten marks a member whose zero value a document holds by no
	// value (zeroUnwritten), as core.Date's: left out with no default it
	// needs one.
	unwritten bool
	// opens marks a struct member held by value whose zero value its type
	// writes: left out with no default, it is written as an object naming
	// no member, which its own members' rules fill.
	opens bool
}

// constrained reports a constraint on the member itself.
func (m *memberRule) constrained() bool {
	constrained := len(m.validators) > 0 || m.items.CountsItems()
	return constrained
}

// ruleEntry is rulesOf's answer for one type.
type ruleEntry struct {
	rules *documentRules
	err   error
}

// documentRuleCache keeps rulesOf's answer per type: types are finite and
// never unloaded.
var documentRuleCache sync.Map //nolint:gochecknoglobals // process-wide cache of immutable per-type data, bounded by the program's types

// rulesOf is the rules of a document of type t, compiled once: nil for a
// type that has none to hold (documentRules). A member's rule tag that
// cannot be read, a constraint its type cannot hold, and a default that
// does not decode into its member, breaks its constraints or leaves out a
// member its own rules require, on any operation it applies on, are
// errors, naming the member.
func rulesOf(t reflect.Type) (*documentRules, error) {
	t = derefType(t)
	if !holdsRules(t) {
		return nil, nil
	}
	cached, ok := documentRuleCache.Load(t)
	if ok {
		entry, _ := cached.(ruleEntry) // the only type stored
		return entry.rules, entry.err
	}
	b := &rulesBuilder{built: map[reflect.Type]*documentRules{}}
	rules, err := b.of(t)
	if err == nil {
		b.settle()
		err = b.checkDefaults()
	}
	if err != nil {
		rules = nil
	}
	actual, _ := documentRuleCache.LoadOrStore(t, ruleEntry{rules: rules, err: err})
	entry, _ := actual.(ruleEntry)
	return entry.rules, entry.err
}

// holdsRules reports whether a document of t, its pointers stripped, can
// hold members with rules: a struct, a map, or a list other than []byte,
// that is no untyped document and does not decode itself.
func holdsRules(t reflect.Type) bool {
	if t == nil || untypedDocument(t) || core.CustomJSON(t) {
		return false
	}
	kind := t.Kind()
	switch kind {
	case reflect.Struct, reflect.Map:
		return true
	case reflect.Slice, reflect.Array:
		holds := t.Elem().Kind() != reflect.Uint8
		return holds
	}
	return false
}

// rulesBuilder compiles the rules of one type and of every type its
// document reaches, each once, a type that holds itself through a pointer
// or a list sharing its rules.
type rulesBuilder struct {
	built map[reflect.Type]*documentRules
	nodes []*documentRules
}

// of is the rules of t, compiled where they are not yet.
func (b *rulesBuilder) of(t reflect.Type) (*documentRules, error) {
	t = derefType(t)
	if !holdsRules(t) {
		return nil, nil
	}
	built, ok := b.built[t]
	if ok {
		return built, nil
	}
	rules := &documentRules{kind: t.Kind()}
	b.built[t] = rules
	b.nodes = append(b.nodes, rules)
	if rules.kind != reflect.Struct {
		rules.elemType = t.Elem()
		elem, err := b.of(t.Elem())
		if err != nil {
			return nil, err
		}
		rules.elem = elem
		return rules, nil
	}
	walk, err := core.JSONFieldsOf(t)
	if err != nil {
		return nil, err
	}
	rules.members = make(map[string]*memberRule, walk.Len())
	for f := range walk.Fields() {
		member, err := b.member(f)
		if err != nil {
			err = fmt.Errorf("%s member %q: %w", gowalker.TypeText(t), f.External(), err)
			return nil, err
		}
		rules.members[member.name] = member
	}
	rules.ordered = slices.SortedFunc(maps.Values(rules.members), func(x, y *memberRule) int {
		order := strings.Compare(x.name, y.name)
		return order
	})
	return rules, nil
}

// member is the rule of struct member f: its rule tags read, its
// constraints held to its type, and its default decoded.
func (b *rulesBuilder) member(f *core.Field) (*memberRule, error) {
	err := f.CheckMemberRules()
	if err != nil {
		return nil, err
	}
	t := f.Type()
	member := &memberRule{name: f.External(), field: f, t: t, rules: f.MemberRules(), info: core.MemberTypeOf(t), wire: f.Wire()}
	enum := f.Enum()
	if len(enum) > 0 {
		err = core.CheckEnumType(member.info)
		if err != nil {
			return nil, err
		}
		member.validators = append(member.validators, enumValidator(enum))
	}
	bounds := f.Bounds()
	if !bounds.IsZero() {
		err = bounds.Check(member.info)
		if err != nil {
			return nil, err
		}
		if bounds.BoundsValues() {
			member.validators = append(member.validators, boundsValidator(bounds, member.info))
		}
		member.items = core.Bounds{MinItems: bounds.MinItems, MaxItems: bounds.MaxItems}
	}
	if member.rules.DefaultOn != 0 {
		err = decodeJSONDocument([]byte(member.rules.Default), &member.defaultValue)
		if err != nil {
			err = fmt.Errorf("default %s: %w", member.rules.Default, err)
			return nil, err
		}
	}
	member.unwritten = zeroUnwritten(f)
	member.opens = t.Kind() == reflect.Struct && !rewritesNothing(f)
	member.doc, err = b.of(t)
	if err != nil {
		return nil, err
	}
	return member, nil
}

// zeroUnwritten reports whether a document holds struct member f's zero
// value by no value: encoding/json's encoder refuses it, or panics, or its
// decoder refuses what it writes, where the member's options do not leave
// it out.
func zeroUnwritten(f *core.Field) (unwritten bool) {
	defer func() {
		r := recover()
		if r != nil {
			unwritten = true
		}
	}()
	_, _, err := missingJSONMember(f, reflect.Zero(f.Type()))
	unwritten = err != nil
	return unwritten
}

// rewritesNothing reports whether encoding/json leaves struct member f out
// when it holds its zero value (omitzero, or omitempty where that omits
// it).
func rewritesNothing(f *core.Field) bool {
	omitted := jsonFieldOmitted(f, reflect.Zero(f.Type()))
	return omitted
}

// settle decides each compiled type's fills and constrained, which depend
// on the types its members reach and so on each other through a type that
// holds itself: both start from each struct's own members and spread until
// nothing changes.
func (b *rulesBuilder) settle() {
	for _, rules := range b.nodes {
		for _, member := range rules.ordered {
			own := member.rules.DefaultOn != 0 || member.rules.Required != 0 || member.unwritten
			rules.fills = rules.fills || own
			rules.constrained = rules.constrained || member.constrained()
		}
	}
	for changed := true; changed; {
		changed = false
		for _, rules := range b.nodes {
			fills, constrained := rules.fills, rules.constrained
			for _, member := range rules.ordered {
				reached := member.doc != nil
				rules.fills = rules.fills || (member.opens && reached && member.doc.fills)
				rules.constrained = rules.constrained || (reached && member.doc.constrained)
			}
			if rules.elem != nil {
				rules.constrained = rules.constrained || rules.elem.constrained
			}
			changed = changed || fills != rules.fills || constrained != rules.constrained
		}
	}
}

// checkDefaults holds each compiled member's default, on each operation it
// applies on, to what a write of it as the member takes: resolved as a
// whole write resolves its document (resolveDocument), then decoded into
// the member's type and held to its constraints. A default that refuses
// would refuse every write that leaves its member out.
func (b *rulesBuilder) checkDefaults() error {
	for _, rules := range b.nodes {
		for _, member := range rules.ordered {
			err := member.checkDefault()
			if err != nil {
				err = fmt.Errorf("member %q: default %s: %w", member.name, member.rules.Default, err)
				return err
			}
		}
	}
	return nil
}

// checkDefault holds m's default to what a write of it takes on each
// operation it applies on.
func (m *memberRule) checkDefault() error {
	for _, op := range []writeOperation{operationCreate, operationReplace, operationPatch} {
		if !m.rules.DefaultOn.Has(op) {
			continue
		}
		r := newDocumentResolver(op)
		value, _, err := r.missing(m, 1, []string{m.name})
		if err == nil && len(r.failures) > 0 {
			err = r.failures[0]
		}
		if err != nil {
			err = fmt.Errorf("on %s: %w", op, err)
			return err
		}
		written, _, err := writtenMember(m.t, m.field.Tags().FieldNameOptions, value, true, false)
		if err != nil {
			err = fmt.Errorf("on %s: %w", op, err)
			return err
		}
		var failures []stepFailure
		m.check(written, nil, &failures)
		if len(failures) > 0 {
			err = fmt.Errorf("on %s: %w", op, failures[0].cause)
			return err
		}
	}
	return nil
}

// memberRuleOf is the rule of member name of struct type t, nil for one t
// does not name exactly.
func memberRuleOf(t reflect.Type, name string) (*memberRule, error) {
	rules, err := rulesOf(t)
	if err != nil || rules == nil {
		return nil, err
	}
	member := rules.members[name]
	return member, nil
}

// decoded is the rule of the member encoding/json decodes name into: the
// one named name, else one named name in another case. nil for none.
func (rules *documentRules) decoded(name string) *memberRule {
	member, exact := rules.members[name]
	if exact {
		return member
	}
	for _, candidate := range rules.ordered {
		if strings.EqualFold(candidate.name, name) {
			return candidate
		}
	}
	return nil
}

// violations are the constraints value, a document of the rules' type as a
// write leaves it, breaks: each member it holds against its member's tags,
// at any depth below at. A merge's object holds the members it writes, so
// its own members alone are checked.
func (rules *documentRules) violations(value any, at []string, failures *[]stepFailure) {
	if rules == nil || !rules.constrained {
		return
	}
	switch rules.kind {
	case reflect.Struct:
		obj, ok := value.(map[string]any)
		if !ok {
			return
		}
		for _, member := range rules.ordered {
			v, present := obj[member.name]
			if !present {
				continue
			}
			member.check(v, append(slices.Clip(at), member.name), failures)
		}
	case reflect.Map:
		obj, ok := value.(map[string]any)
		if !ok {
			return
		}
		for _, key := range slices.Sorted(maps.Keys(obj)) {
			rules.elem.violations(obj[key], append(slices.Clip(at), key), failures)
		}
	default:
		items, ok := value.([]any)
		if !ok {
			return
		}
		for i, item := range items {
			rules.elem.violations(item, append(slices.Clip(at), strconv.Itoa(i)), failures)
		}
	}
}

// check holds v, the value of member m at at as a write leaves it, to m's
// constraints and its document's: a null holds no element, which a list
// that must hold one refuses, as a column's clear is refused, and passes
// every other.
func (m *memberRule) check(v any, at []string, failures *[]stepFailure) {
	below := core.FormatPointer(at...)
	if m.items.CountsItems() {
		err := m.checkItems(v)
		if err != nil {
			*failures = append(*failures, stepFailure{code: ECodePatchValueInvalid, cause: err, below: below})
		}
	}
	if len(m.validators) > 0 && v != nil {
		m.checkValue(v, m.t, below, failures)
	}
	m.doc.violations(v, at, failures)
}

// checkItems holds v, m's list, to m's element counts.
func (m *memberRule) checkItems(v any) error {
	if v == nil {
		if !mustHoldElement(m.t, m.items) {
			return nil
		}
		err := itemCountFailure(m.items, 0)
		return err
	}
	items, ok := v.([]any)
	if !ok {
		return nil
	}
	err := itemCountFailure(m.items, len(items))
	return err
}

// checkValue holds v, a value of type t as its document holds it, m's
// value or one of its list's elements, to m's enum and bounds, as a
// column's validators hold a column's value: normalized as t takes it
// first.
func (m *memberRule) checkValue(v any, t reflect.Type, below string, failures *[]stepFailure) {
	checked, err := m.normalized(v, t)
	if err != nil {
		*failures = append(*failures, stepFailure{code: ECodePatchValueInvalid, cause: err, below: below})
		return
	}
	for _, validator := range m.validators {
		err = validator(checked)
		if err == nil {
			continue
		}
		for _, failure := range splitFailures(err) {
			failure.below = below
			*failures = append(*failures, failure)
		}
	}
}

// normalized is v, a value of type t as its document holds it, m's value
// or one of its list's elements, as t normalizes it (normalizeTyped): the
// form a validator reads. m's own value travels in m's wire form.
func (m *memberRule) normalized(v any, t reflect.Type) (any, error) {
	if m.wire != "" && t == m.t {
		wire, err := core.FromWire(m.wire, m.info.Type, v)
		if err != nil {
			return nil, err
		}
		v = wire
	}
	normalized, err := normalizeTyped(t, v)
	return normalized, err
}

// violations are the constraints value, as an add or a replace of m writes
// it, breaks: m's own, a struct member's, or its list's, which hold each
// element, and those of the members within it.
func (m *typedMember) violations(value any) ([]stepFailure, error) {
	var failures []stepFailure
	if m.rule != nil {
		m.rule.check(value, nil, &failures)
		return failures, nil
	}
	parentKind := m.parent.Kind()
	element := parentKind == reflect.Slice || parentKind == reflect.Array
	if element && m.holderRule != nil && len(m.holderRule.validators) > 0 && value != nil {
		m.holderRule.checkValue(value, m.t, "", &failures)
	}
	rules, err := rulesOf(m.t)
	if err != nil {
		return nil, err
	}
	rules.violations(value, nil, &failures)
	return failures, nil
}

// checkedDocument is value, what a write sets a typed document to, as a
// decoded JSON document: as it is where it is one, decoded where it is a
// json.RawMessage, and encoded where it is a Go value, such as a database
// value of a type that writes itself.
func checkedDocument(value any) (any, error) {
	switch v := value.(type) {
	case nil, map[string]any, []any, string, bool, json.Number:
		return v, nil
	case json.RawMessage:
		var doc any
		err := decodeJSONDocument(v, &doc)
		if err != nil {
			return nil, err
		}
		return doc, nil
	}
	doc, err := documentOf(value)
	return doc, err
}
