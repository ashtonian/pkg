package filter

import (
	"encoding/json"
	"errors"

	"github.com/ashtonian/pkg/parse/core"
)

// CompiledFilter is a filter prepared to evaluate many rows: Evaluate's
// truth on every row in Row's domain, with each `$in` / `$nin` set and key
// set (OpKeyIn) indexed once by its members' canonical values
// (core.CanonicalValue), so a row's value is found among a set's members
// by one lookup a column, where Evaluate compares it with each member, and
// each comparison of a document member or a scalar array's element read
// once as the value it compares with is read (core.Scalar), so a
// Document's members and an array's elements are compared without boxing.
// A backend that evaluates its rows in Go compiles a request's filter once
// and evaluates every row through it. A CompiledFilter is safe for
// concurrent use.
type CompiledFilter struct {
	root    *FilterNode
	members map[*FilterNode]*memberIndex
	keys    map[*FilterNode]*keySetIndex
	// operands are each comparison of a document member's or an element's
	// operand, read once (CompiledFilter.operand).
	operands map[*FilterNode]compiledOperand
	// contains are each `$contains` on a scalar array's listed elements,
	// read once (CompiledFilter.containsOperand).
	contains map[*FilterNode]*containsOperand
}

// CompileFilter compiles root, nil for the filter that selects every row.
// A set holding a member of no canonical value, or a key set of more than
// maxKeySetColumns columns, is evaluated as Evaluate evaluates it, and a
// key set's expansion is built once rather than for every row. A
// comparison of a document member or a scalar array's element, and a
// scalar array's `$contains`, reads its operand once.
func CompileFilter(root *FilterNode) *CompiledFilter {
	c := &CompiledFilter{root: root}
	c.compile(root, readNone)
	return c
}

// Evaluate is the filter's truth on row, as Evaluate gives it.
func (c *CompiledFilter) Evaluate(row Row) (Truth, error) {
	if c.root == nil {
		return True, nil
	}
	return c.evaluate(c.root, row)
}

// compile compiles n, a condition within a `$some` / `$none` whose array's
// elements are read as elements says (readNone outside one).
func (c *CompiledFilter) compile(n *FilterNode, elements scalarReading) {
	if n == nil {
		return
	}
	reading := readingOf(n.Field, elements)
	switch n.Op {
	case OpKeyIn:
		if n.Keys != nil {
			c.compileKeySet(n)
		}
		return
	case OpIn, OpNin:
		c.compileMembers(n, reading)
	case OpEq, OpNe, OpGt, OpGte, OpLt, OpLte:
		c.compileOperand(n, reading)
	case OpContains:
		c.compileContains(n)
	case OpSome, OpNone:
		elements = elementReading(n.Field)
	}
	for _, child := range n.Children {
		c.compile(child, elements)
	}
}

// compileOperand reads the operand of a comparison of a value read unboxed
// as reading reads it (compareScalarLeaf) once.
func (c *CompiledFilter) compileOperand(n *FilterNode, reading scalarReading) {
	if reading == readNone {
		return
	}
	m, err := operandScalar(reading, scalarInfo(n.Field), n.Value)
	if c.operands == nil {
		c.operands = map[*FilterNode]compiledOperand{}
	}
	c.operands[n] = compiledOperand{m: m, ok: err == nil}
}

// compileContains reads the listed elements of a `$contains` on a scalar
// array (containsOperand) once.
func (c *CompiledFilter) compileContains(n *FilterNode) {
	f := n.Field
	if f == nil {
		return
	}
	reading := elementReading(f)
	if reading == readNone {
		return
	}
	if c.contains == nil {
		c.contains = map[*FilterNode]*containsOperand{}
	}
	c.contains[n] = newContainsOperand(reading, elementInfo(f), n.Value)
}

// memberSet is n's compiled set, nil when n has none or c is nil: Evaluate
// compiles nothing.
func (c *CompiledFilter) memberSet(n *FilterNode) *memberIndex {
	if c == nil || c.members == nil || (n.Op != OpIn && n.Op != OpNin) {
		return nil
	}
	return c.members[n]
}

// keySet is n's compiled key set, nil when c is nil.
func (c *CompiledFilter) keySet(n *FilterNode) *keySetIndex {
	if c == nil {
		return nil
	}
	return c.keys[n]
}

// memberIndex is a `$in` / `$nin` set's non-NULL members by canonical
// value: column as the field's type, for a column's value, and member as a
// document member's (memberType), for a path's json.Number, one index when
// both are; null reports a NULL member. Members of one canonical value are
// kept together and told apart by the comparison Evaluate makes
// (compareScalar): a float's canonical value is rounded to its precision,
// where the comparison is exact. scalars are the members as a value read
// unboxed is (operandScalar), for a set on a document member or a scalar
// array's element, nil for a set on a column or one holding a member of no
// Scalar.
type memberIndex struct {
	column, member *valueIndex
	scalars        *core.ScalarSet
	null           bool
}

// valueIndex holds each member, as the statement binds it, by canonical
// value: the first of a value in members, any other in more, which is nil
// until two share one.
type valueIndex struct {
	typ     core.TypeInfo
	members map[any]any
	more    map[any][]any
}

func newValueIndex(t core.TypeInfo, size int) *valueIndex {
	x := &valueIndex{typ: t, members: make(map[any]any, size)}
	return x
}

// add indexes operand, reporting false when it has no canonical value.
func (x *valueIndex) add(operand any) bool {
	key, err := core.CanonicalValue(x.typ, operand)
	if err != nil {
		return false
	}
	_, shared := x.members[key]
	if !shared {
		x.members[key] = operand
		return true
	}
	if x.more == nil {
		x.more = map[any][]any{}
	}
	x.more[key] = append(x.more[key], operand)
	return true
}

// holds reports a member of canonical value key equal to v, f's value, as
// Evaluate compares them (compareScalar).
func (x *valueIndex) holds(f *FieldSchema, key, v any) (bool, error) {
	member, ok := x.members[key]
	if !ok {
		return false, nil
	}
	c, err := compareScalar(f, f.DataType, v, member)
	if err != nil || c == 0 {
		return err == nil, err
	}
	for _, member := range x.more[key] {
		c, err := compareScalar(f, f.DataType, v, member)
		if err != nil || c == 0 {
			return err == nil, err
		}
	}
	return false, nil
}

// compileMembers indexes a `$in` / `$nin` on a scalar field: a set
// membershipTruth reaches, of members that each have a canonical value,
// and, where the field's value is read unboxed as reading reads it, the
// members read so. An empty set is decided before any member is read
// (compareLeaf).
func (c *CompiledFilter) compileMembers(n *FilterNode, reading scalarReading) {
	f := n.Field
	if f == nil || f.Relation != nil || !core.IsKeyType(f.DataType) {
		return
	}
	set, ok := core.AnySlice(n.Value)
	if !ok || len(set) == 0 {
		return
	}
	m := &memberIndex{column: newValueIndex(scalarInfo(f), len(set))}
	m.member = m.column
	if f.DataType == core.FieldTypeInt || f.DataType == core.FieldTypeFloat {
		m.member = newValueIndex(memberType(f.DataType), len(set))
	}
	if reading != readNone {
		m.scalars = &core.ScalarSet{}
	}
	for _, lit := range set {
		operand, null, err := storedOperand(f, lit)
		if err != nil {
			return
		}
		if null {
			m.null = true
			continue
		}
		if !m.column.add(operand) {
			return
		}
		if m.member != m.column && !m.member.add(operand) {
			return
		}
		m.addScalar(reading, f, operand)
	}
	if c.members == nil {
		c.members = map[*FilterNode]*memberIndex{}
	}
	c.members[n] = m
}

// addScalar adds operand, a non-NULL member of a canonical value, to the
// set's scalars as reading reads it. A member no document member compares
// with unboxed, a decimal's NaN or infinity, equals none and is left out;
// any other of no Scalar leaves the set none, so its truth is compareLeaf's.
func (m *memberIndex) addScalar(reading scalarReading, f *FieldSchema, operand any) {
	if m.scalars == nil {
		return
	}
	s, err := operandScalar(reading, scalarInfo(f), operand)
	switch {
	case errors.Is(err, errNoMemberOperand):
		return
	case err != nil:
		m.scalars = nil
		return
	}
	m.scalars.Add(s)
}

// truth is the set's `$in` / `$nin` truth for v, the row's non-NULL value,
// as membershipTruth gives it. decided is false when v has no canonical
// value, which membershipTruth then decides.
func (m *memberIndex) truth(f *FieldSchema, op FilterOperator, v any) (t Truth, decided bool, err error) {
	x := m.column
	_, member := v.(json.Number)
	if member {
		x = m.member
	}
	key, err := core.CanonicalValue(x.typ, v)
	if err != nil {
		return False, false, nil
	}
	found, err := x.holds(f, key, v)
	if err != nil {
		return False, true, err
	}
	in := truthOf(found)
	if in == False && m.null {
		return Unknown, true, nil
	}
	if op == OpNin {
		return truthOf(in == False), true, nil
	}
	return in, true, nil
}

// maxKeySetColumns is the most columns of a key an index holds by its
// canonical values (keyValues); a key set of more is evaluated expanded.
const maxKeySetColumns = 8

// keyValues are a key's values, by column: a comparable array, so a key
// of several columns is a map key without writing its text.
type keyValues [maxKeySetColumns]any

// keySetIndex is a key set's keys (KeySet.Keys) by their columns'
// canonical values, each held as the statement binds it, to compare by:
// the first of a canonical key in keys, any other in more, which is nil
// until two share one. keys is nil for a set holding a value of no
// canonical value. expanded is the set as Evaluate reads it
// (KeySet.expand), built once, for such a set and for a row holding NULL,
// which can leave the set unknown, or a value of no canonical value.
type keySetIndex struct {
	set      *KeySet
	types    []core.TypeInfo
	keys     map[keyValues]keyValues
	more     map[keyValues][]keyValues
	expanded *FilterNode
}

func (c *CompiledFilter) compileKeySet(n *FilterNode) {
	ks := n.Keys
	k := &keySetIndex{set: ks, expanded: ks.expand()}
	if c.keys == nil {
		c.keys = map[*FilterNode]*keySetIndex{}
	}
	c.keys[n] = k
	if len(ks.Fields) > maxKeySetColumns {
		return
	}
	types := make([]core.TypeInfo, len(ks.Fields))
	for j, f := range ks.Fields {
		if f.Path != nil || !core.IsKeyType(f.DataType) {
			return
		}
		types[j] = core.TypeInfo{Type: f.DataType, NumberKind: f.NumberKind}
	}
	keys := make(map[keyValues]keyValues, len(ks.Keys))
	var more map[keyValues][]keyValues
	for _, key := range ks.Keys {
		var at, operands keyValues
		for j, f := range ks.Fields {
			operand, null, err := storedOperand(f, key[j])
			if err != nil || null {
				return
			}
			canonical, err := core.CanonicalValue(types[j], operand)
			if err != nil {
				return
			}
			at[j], operands[j] = canonical, operand
		}
		_, shared := keys[at]
		if !shared {
			keys[at] = operands
			continue
		}
		if more == nil {
			more = map[keyValues][]keyValues{}
		}
		more[at] = append(more[at], operands)
	}
	k.types, k.keys, k.more = types, keys, more
}

// evaluateKeySet is the key set's truth on row: True when the row's
// columns equal one of its keys, found by their canonical values and told
// apart by the comparison Evaluate makes (compareScalar), False
// otherwise. A row holding NULL or a value of no canonical value, or one
// whose read fails, is evaluated on the expanded set, as Evaluate reads it.
func (c *CompiledFilter) evaluateKeySet(k *keySetIndex, row Row) (Truth, error) {
	if k.keys == nil {
		return c.evaluate(k.expanded, row)
	}
	var at, held keyValues
	for j, f := range k.set.Fields {
		v, present, err := row.Value(f)
		if err != nil || !present {
			return c.evaluate(k.expanded, row)
		}
		canonical, err := core.CanonicalValue(k.types[j], v)
		if err != nil {
			return c.evaluate(k.expanded, row)
		}
		at[j], held[j] = canonical, v
	}
	operands, ok := k.keys[at]
	if !ok {
		return False, nil
	}
	equal, err := keyEqual(k.set.Fields, held, operands)
	if err != nil || equal {
		return truthOf(equal), err
	}
	for _, operands := range k.more[at] {
		equal, err := keyEqual(k.set.Fields, held, operands)
		if err != nil || equal {
			return truthOf(equal), err
		}
	}
	return False, nil
}

// keyEqual reports the row's values held equal, column by column, a key's
// operands, as the expanded set's equalities compare them.
func keyEqual(fields []*FieldSchema, held, operands keyValues) (bool, error) {
	for j, f := range fields {
		c, err := compareScalar(f, f.DataType, held[j], operands[j])
		if err != nil || c != 0 {
			return false, err
		}
	}
	return true, nil
}
