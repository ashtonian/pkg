package filter

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/parse/core"
)

// The evaluator's reading of a Document: a path's member is found by binary
// search and compared as the unboxed pathScalar its type reads, against an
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
	var m pathScalar
	present := false
	if found {
		var err error
		m, present, err = readPathScalar(doc.scalarAt(i), f.DataType)
		if err != nil {
			return False, fmt.Errorf("field %s: %w", f.ExternalName, err)
		}
	}
	return c.compareScalarMember(n, m, present)
}

// compareScalarMember is n's truth on m, a member of n's field's type
// (present false for an absent one): a path's member, or a scalar array
// path's element under a condition on the element itself.
func (c *CompiledFilter) compareScalarMember(n *FilterNode, m pathScalar, present bool) (Truth, error) {
	f, op := n.Field, n.Op
	t, decided, err := decidedLeaf(f, op, n.Value, present)
	if decided || err != nil {
		return t, err
	}
	if !typedMember(f.DataType) {
		return compareLeaf(f, op, n.Value, m.boxed(f.DataType), true, c.memberSet(n))
	}
	switch op {
	case OpEq, OpNe, OpGt, OpGte, OpLt, OpLte:
		operand, ok := c.operand(n)
		if ok {
			return truthOf(ordered(compareMembers(f.DataType, m, operand), op)), nil
		}
	case OpIn, OpNin:
		members := c.memberSet(n)
		if members != nil {
			return members.memberTruth(f.DataType, op, m), nil
		}
	case OpContains, OpLike, OpILike:
		pattern, ok := n.Value.(string)
		if ok && m.isText(f.DataType) {
			if op == OpContains {
				return truthOf(strings.Contains(m.text, pattern)), nil
			}
			return truthOf(MatchLike(m.text, pattern, op == OpILike)), nil
		}
	}
	return compareLeaf(f, op, n.Value, m.boxed(f.DataType), true, c.memberSet(n))
}

// typedMember reports a member of type t is compared, keyed and sorted by
// its pathScalar alone, which every reading of it holds exactly. A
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

// isText reports Row's domain holds a member of type t as its text, a
// string, which $contains, $like and $ilike match.
func (m pathScalar) isText(t core.FieldType) bool {
	return t != core.FieldTypeBool && t != core.FieldTypeInt && t != core.FieldTypeFloat
}

// compareMembers orders a and b, two members of type t, as compareScalar
// orders the values Row's domain holds them as: a number member exactly as
// a decimal, by its canonical text; a boolean false first; any other by
// its canonical text's code points, which order as its values do
// (core.TextOrdered).
func compareMembers(t core.FieldType, a, b pathScalar) int {
	switch memberType(t).Type {
	case core.FieldTypeBool:
		switch {
		case a.b == b.b:
			return 0
		case b.b:
			return -1
		}
		return 1
	case core.FieldTypeDecimal:
		return core.CompareDecimalTexts(a.text, b.text)
	}
	return strings.Compare(a.text, b.text)
}

// operand is n's value as compareMembers compares a member with it, read
// once when c compiled n; ok is false for a NULL value or one of no
// canonical value, which compareLeaf decides.
func (c *CompiledFilter) operand(n *FilterNode) (pathScalar, bool) {
	if c != nil {
		o, compiled := c.operands[n]
		if compiled {
			return o.m, o.ok
		}
	}
	return canonicalMember(n.Field.DataType, n.Value)
}

// compiledOperand is a comparison's operand as operand reads it.
type compiledOperand struct {
	m  pathScalar
	ok bool
}

// canonicalMember is lit, a filter value, as a member of type t holds it
// (pathScalar): the canonical value of its stored value (core.StoredValue)
// in the member's type (memberType). ok is false for NULL, for a value of no
// canonical value, and for a decimal's NaN or infinity, which no member
// holds and compareLeaf orders.
func canonicalMember(t core.FieldType, lit any) (pathScalar, bool) {
	stored, null, err := core.StoredValue(lit)
	if err != nil || null {
		return pathScalar{}, false
	}
	typ := memberType(t)
	v, err := core.CanonicalValue(typ, stored)
	if err != nil {
		return pathScalar{}, false
	}
	var m pathScalar
	switch x := v.(type) {
	case string:
		if typ.Type == core.FieldTypeDecimal && !canonicalDecimal(x) {
			return pathScalar{}, false
		}
		m.text = x
	case bool:
		m.b = x
	default:
		return pathScalar{}, false
	}
	return m, true
}

// memberTruth is the set's `$in` / `$nin` truth for v, a document member's
// non-NULL value of type t, as truth gives it, found by the canonical value
// the set indexes its members by (core.CanonicalValue). A member's types
// have one canonical value per value, so a member found is equal and none
// is compared again.
func (m *memberIndex) memberTruth(t core.FieldType, op FilterOperator, v pathScalar) Truth {
	var key any = v.text
	if t == core.FieldTypeBool {
		key = v.b
	}
	_, found := m.member.members[key]
	in := truthOf(found)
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
// reads it.
func (c *CompiledFilter) compareArrayMember(n *FilterNode, doc *Document, i uint32, found bool) (Truth, error) {
	f := n.Field
	present := false
	if found {
		var err error
		present, err = doc.holdsElementOf(i, f.Elem)
		if err != nil {
			return False, fmt.Errorf("field %s: %w", f.ExternalName, err)
		}
	}
	t, decided, err := decidedLeaf(f, n.Op, n.Value, present)
	if decided || err != nil {
		return t, err
	}
	if n.Op == OpContains && typedMember(f.Elem) {
		t, ok := doc.arrayContains(i, f.Elem, n.Value)
		if ok {
			return t, nil
		}
	}
	v, _, err := doc.arrayValue(i, f.Elem)
	if err != nil {
		return False, fmt.Errorf("field %s: %w", f.ExternalName, err)
	}
	return compareLeaf(f, n.Op, n.Value, v, true, c.memberSet(n))
}

// holdsElementOf reports entry i is an array holding an element of type
// elem.
func (d *Document) holdsElementOf(i uint32, elem core.FieldType) (bool, error) {
	a, _ := d.entry(i)
	if a.kind != nodeArray {
		return false, nil
	}
	for e := a.at; e < a.at+a.n; e++ {
		_, present, err := readPathScalar(d.scalarAt(e), elem)
		if err != nil || present {
			return present, err
		}
	}
	return false, nil
}

// arrayContains is arrayContains of entry i, an array member of elements of
// type elem, unboxed; ok is false where a listed element has no canonical
// value, which arrayContains decides.
func (d *Document) arrayContains(i uint32, elem core.FieldType, lit any) (Truth, bool) {
	want, isList := core.AnySlice(lit)
	if !isList {
		want = []any{lit}
	}
	a, _ := d.entry(i)
	for _, w := range want {
		operand, ok := canonicalMember(elem, w)
		if !ok {
			return False, false
		}
		found := false
		for e := a.at; e < a.at+a.n && !found; e++ {
			m, present, err := readPathScalar(d.scalarAt(e), elem)
			if err != nil {
				return False, false
			}
			found = present && compareMembers(elem, m, operand) == 0
		}
		if !found {
			return False, true
		}
	}
	return True, true
}

// memberElements is `$some` / `$none` of n on doc's scalar array member,
// each element of its type tested as evaluateElements tests it.
func (c *CompiledFilter) memberElements(n *FilterNode, doc *Document) (Truth, error) {
	f := n.Field
	child, direct := elementCondition(n)
	found := false
	i, ok := doc.path(f.Path.Segments)
	a, _ := doc.entry(i)
	if ok && a.kind == nodeArray {
		for e := a.at; e < a.at+a.n && !found; e++ {
			m, present, err := readPathScalar(doc.scalarAt(e), f.Elem)
			if err != nil {
				return False, fmt.Errorf("field %s: %w", f.ExternalName, err)
			}
			if !present {
				continue
			}
			if len(n.Children) == 0 {
				found = true
				break
			}
			var t Truth
			if direct {
				t, err = c.compareScalarMember(child, m, true)
			} else {
				t, err = c.evaluate(child, ElementRow{Element: m.boxed(f.Elem)})
			}
			if err != nil {
				return False, err
			}
			found = t == True
		}
	}
	return truthOf(found == (n.Op == OpSome)), nil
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
