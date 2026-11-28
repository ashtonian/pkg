package filter

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/parse/core"
)

// The evaluator's reading of a Document: a path's member is found by binary
// search and compared as the unboxed core.Scalar its type reads, against an
// operand read once (CompiledFilter.operand) or a set's index by canonical
// value, so a row whose documents are Documents is filtered without boxing
// a member or parsing text. Each reading here answers as compareLeaf
// answers for the member PathValue reads, and falls back to it, boxing the
// member, wherever it does not hold the operand in canonical form.

// pathDocument is the Document row holds f's path in: held is false when
// the row holds the path's document in another form, which Row.Value
// reads, and doc is nil for SQL NULL.
func pathDocument(f *FieldSchema, row Row) (doc *Document, held bool, err error) {
	switch r := row.(type) {
	case ColumnRow:
		if isElementPath(f) {
			return nil, false, nil
		}
		v, err := r.column(f)
		if err != nil {
			return nil, false, err
		}
		doc, held = asDocument(v)
		return doc, held, nil
	case ElementRow:
		if !isElementPath(f) {
			return nil, false, nil
		}
		doc, held = asDocument(r.Element)
		return doc, held, nil
	}
	return nil, false, nil
}

// compareMember is n's truth on doc's member at its path.
func (c *CompiledFilter) compareMember(n *FilterNode, doc *Document) (Truth, error) {
	f := n.Field
	i, found := doc.path(f.Path.Segments)
	if f.DataType == core.FieldTypeArray {
		return c.compareArrayMember(n, doc, i, found)
	}
	var m core.Scalar
	present := false
	if found {
		var err error
		m, present, err = readPathScalar(doc.scalarAt(i), f.DataType)
		if err != nil {
			return False, fmt.Errorf("field %s: %w", f.ExternalName, err)
		}
	}
	return c.compareScalarLeaf(n, m, present, readMember)
}

// compareScalarLeaf is n's truth on s, its field's value read unboxed as
// reading reads it (present false for an absent member): a path's member,
// or a scalar array's element under a condition on the element itself. It
// answers as compareLeaf answers for the value boxed, and falls back to it
// where it holds no operand of the value's kind, or the value is a member
// compared boxed (typedMember).
func (c *CompiledFilter) compareScalarLeaf(n *FilterNode, s core.Scalar, present bool, reading scalarReading) (Truth, error) {
	f, op := n.Field, n.Op
	t, decided, err := decidedLeaf(f, op, n.Value, present)
	if decided || err != nil {
		return t, err
	}
	if reading == readMember && !typedMember(f.DataType) {
		return compareLeaf(f, op, n.Value, boxedMember(s, f.DataType), true, c.memberSet(n))
	}
	switch op {
	case OpEq, OpNe, OpGt, OpGte, OpLt, OpLte:
		operand, ok := c.operand(n, reading)
		if ok {
			order, comparable := core.CompareScalars(s, operand)
			if comparable {
				return truthOf(ordered(order, op)), nil
			}
		}
	case OpIn, OpNin:
		members := c.memberSet(n)
		if members != nil && members.scalars != nil {
			return members.scalarTruth(op, s), nil
		}
	case OpContains, OpLike, OpILike:
		pattern, ok := n.Value.(string)
		if ok && textDomain(f.DataType) {
			if op == OpContains {
				return truthOf(strings.Contains(s.Text(), pattern)), nil
			}
			return truthOf(MatchLike(s.Text(), pattern, op == OpILike)), nil
		}
	}
	return compareLeaf(f, op, n.Value, boxedScalar(s, scalarInfo(f), reading), true, c.memberSet(n))
}

// typedMember reports a member of type t is compared, keyed and sorted by
// its Scalar alone (readPathScalar), which every reading of it holds
// exactly. A
// timestamp member is not: its shape is checked as it is read, but an
// instant that does not exist ("2026-02-30T00:00:00Z") is refused only
// where it is compared, as PostgreSQL refuses the cast, so it is read
// boxed, as compareLeaf, FacetKeys and KeyValue read it.
func typedMember(t core.FieldType) bool { return t != core.FieldTypeTimestamp }

// typedMember reports f's member, or a list member's elements, are read as
// typedMember says.
func (f *FieldSchema) typedMember() bool {
	t := f.DataType
	if t == core.FieldTypeArray {
		t = f.Elem
	}
	return typedMember(t)
}

// textDomain reports Row's domain holds a member or an element of type t
// as its text, a string, which $contains, $like and $ilike match.
func textDomain(t core.FieldType) bool {
	return t != core.FieldTypeBool && t != core.FieldTypeInt && t != core.FieldTypeFloat
}

// operand is n's value as compareScalarLeaf compares a value read as
// reading reads it with it (operandScalar), read once when c compiled n; ok
// is false for a NULL value or one of no Scalar, which compareLeaf decides.
func (c *CompiledFilter) operand(n *FilterNode, reading scalarReading) (core.Scalar, bool) {
	if c != nil {
		o, compiled := c.operands[n]
		if compiled {
			return o.m, o.ok
		}
	}
	s, err := operandScalar(reading, scalarInfo(n.Field), n.Value)
	return s, err == nil
}

// compiledOperand is a comparison's operand as operand reads it.
type compiledOperand struct {
	m  core.Scalar
	ok bool
}

// canonicalMember is lit, a filter value, as a member of type t holds it
// (readPathScalar): the canonical value of its stored value
// (core.StoredValue) in the member's type (memberType). ok is false for
// NULL, for a value of no canonical value, and for a decimal's NaN or
// infinity, which no member holds and compareLeaf orders.
func canonicalMember(t core.FieldType, lit any) (core.Scalar, bool) {
	stored, null, err := core.StoredValue(lit)
	if err != nil || null {
		return core.Scalar{}, false
	}
	typ := memberType(t)
	v, err := core.CanonicalValue(typ, stored)
	if err != nil {
		return core.Scalar{}, false
	}
	switch x := v.(type) {
	case string:
		if typ.Type != core.FieldTypeDecimal {
			return core.TextScalar(x), true
		}
		if !canonicalDecimal(x) {
			return core.Scalar{}, false
		}
		return core.DecimalScalar(x), true
	case bool:
		return core.BoolScalar(x), true
	}
	return core.Scalar{}, false
}

// scalarTruth is the set's `$in` / `$nin` truth for v, a value of the
// field read unboxed as the set's reading reads it, as truth gives it,
// found among the members read so (scalars). Each value has one Scalar, so
// a member found is equal and none is compared again.
func (m *memberIndex) scalarTruth(op FilterOperator, v core.Scalar) Truth {
	in := truthOf(m.scalars.Has(v))
	if in == False && m.null {
		return Unknown
	}
	if op == OpNin {
		return truthOf(in == False)
	}
	return in
}

// compareArrayMember is n's truth on doc's array member at i (found false
// for none): present while it holds an element of its type, as PathValue
// reads it. A `$contains` of elements of a type read unboxed
// (typedMember) compares them so; any other comparison, and one listing an
// element no member compares with unboxed, is compareLeaf's on the
// elements boxed.
func (c *CompiledFilter) compareArrayMember(n *FilterNode, doc *Document, i uint32, found bool) (Truth, error) {
	f := n.Field
	a := memberArray(f, doc, i, found)
	present, err := a.present()
	if err != nil {
		return False, fmt.Errorf("field %s: %w", f.ExternalName, err)
	}
	t, decided, err := decidedLeaf(f, n.Op, n.Value, present)
	if decided || err != nil {
		return t, err
	}
	if n.Op == OpContains && typedMember(f.Elem) {
		o := c.containsOperand(n, readMember)
		if o.err == nil {
			t, err := o.truth(&a)
			if err == nil {
				return t, nil
			}
		}
	}
	v, _, err := doc.arrayValue(i, f.Elem)
	if err != nil {
		return False, fmt.Errorf("field %s: %w", f.ExternalName, err)
	}
	return compareLeaf(f, n.Op, n.Value, v, true, c.memberSet(n))
}

// documentElements is `$some` / `$none` of n on doc, a JSON array document,
// each element read in place as a Document of its own.
func (c *CompiledFilter) documentElements(n *FilterNode, doc *Document) (Truth, error) {
	child, direct := elementCondition(n)
	found := false
	a, ok := doc.entry(doc.top())
	if ok && a.kind == nodeArray {
		elem := doc.element(a.at)
		for e := a.at; e < a.at+a.n && !found; e++ {
			if len(n.Children) == 0 {
				found = true
				break
			}
			var t Truth
			var err error
			if direct {
				var v any
				v, err = doc.decoded(e)
				if err == nil {
					t, err = compareLeaf(child.Field, child.Op, child.Value, v, v != nil, c.memberSet(child))
				}
			} else {
				elem.root = e
				t, err = c.evaluate(child, ElementRow{Element: &elem})
			}
			if err != nil {
				return False, err
			}
			found = t == True
		}
	}
	return truthOf(found == (n.Op == OpSome)), nil
}

// documentTruth is compareDocument's truth for a Document.
func documentTruth(f *FieldSchema, op FilterOperator, lit any, d *Document) (Truth, error) {
	top := d.top()
	switch op {
	case OpEq:
		return truthOf(d.equal(top, lit)), nil
	case OpNe:
		return truthOf(!d.equal(top, lit)), nil
	case OpContains:
		return truthOf(d.containsDocument(top, lit)), nil
	case OpHasKey:
		key, ok := lit.(string)
		if !ok {
			return False, hasKeyOperand(f, lit)
		}
		return truthOf(d.hasKey(top, key)), nil
	}
	return False, unsupportedOperator(f, op)
}

func hasKeyOperand(f *FieldSchema, lit any) error {
	return fmt.Errorf("field %s: $has_key takes a string, got %s", f.ExternalName, gowalker.TypeText(reflect.TypeOf(lit)))
}

// equal is core.JSONEqual of entry i and lit, a decoded document.
func (d *Document) equal(i uint32, lit any) bool {
	n, ok := d.entry(i)
	kind := nodeNull
	if ok {
		kind = n.kind
	}
	switch x := lit.(type) {
	case map[string]any:
		if kind != nodeObject || int(n.n) != len(x) {
			return false
		}
		for k, v := range x {
			m, found := d.member(i, k)
			if !found || !d.equal(m, v) {
				return false
			}
		}
		return true
	case []any:
		if kind != nodeArray || int(n.n) != len(x) {
			return false
		}
		for j, v := range x {
			if !d.equal(n.at+uint32(j), v) {
				return false
			}
		}
		return true
	case string:
		return kind == nodeString && d.str(n) == x
	case bool:
		return kind == nodeTrue && x || kind == nodeFalse && !x
	case nil:
		return kind == nodeNull
	}
	if kind != nodeNumber {
		return false
	}
	c, comparable := core.CompareNumbers(n.number(), lit)
	return comparable && c == 0
}

// containsDocument is JSONContains of the document at entry i and needle.
func (d *Document) containsDocument(i uint32, needle any) bool {
	a, _ := d.entry(i)
	if d.kindAt(i) == nodeArray && isJSONScalar(needle) {
		for e := a.at; e < a.at+a.n; e++ {
			if d.equal(e, needle) {
				return true
			}
		}
		return false
	}
	return d.contains(i, needle)
}

// contains is jsonContains of entry i and needle.
func (d *Document) contains(i uint32, needle any) bool {
	n, _ := d.entry(i)
	kind := d.kindAt(i)
	switch x := needle.(type) {
	case map[string]any:
		if kind != nodeObject {
			return false
		}
		for k, v := range x {
			m, found := d.member(i, k)
			if !found || !d.contains(m, v) {
				return false
			}
		}
		return true
	case []any:
		if kind != nodeArray {
			return false
		}
		for _, v := range x {
			found := false
			for e := n.at; e < n.at+n.n && !found; e++ {
				found = d.contains(e, v)
			}
			if !found {
				return false
			}
		}
		return true
	}
	return kind != nodeObject && kind != nodeArray && d.equal(i, needle)
}

// hasKey is JSONHasKey of the document at entry i and key.
func (d *Document) hasKey(i uint32, key string) bool {
	n, ok := d.entry(i)
	if !ok {
		return false
	}
	switch n.kind {
	case nodeObject:
		_, found := d.member(i, key)
		return found
	case nodeArray:
		for e := n.at; e < n.at+n.n; e++ {
			m := &d.nodes[e]
			if m.kind == nodeString && d.str(m) == key {
				return true
			}
		}
	case nodeString:
		return d.str(n) == key
	}
	return false
}
