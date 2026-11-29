package filter

import "github.com/ashtonian/pkg/parse/core"

// typedMember reports a member of type t is compared, keyed and sorted by
// its Scalar alone (readPathScalar), which every reading of it holds
// exactly. A timestamp member is not: its shape is checked as it is read,
// but an instant that does not exist ("2026-02-30T00:00:00Z") is refused
// only where it is compared, as PostgreSQL refuses the cast, so a filter
// checks its instant as it compares it (checkedInstant), a sort key as it
// reads it (KeyValueOrder.Read), and FacetKeys reads it boxed.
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

// documentTruth is op's truth on doc, a document column's present value,
// as jsonb decides it: decoded JSON as core.JSONEqual, JSONContains and
// JSONHasKey read it, a Document on its entries alike. lit is the filter's
// document, key a `$has_key`'s key.
func documentTruth(op FilterOperator, lit any, key string, doc any) Truth {
	d, held := asDocument(doc)
	if held {
		top := d.top()
		switch op {
		case OpEq:
			return truthOf(d.equal(top, lit))
		case OpNe:
			return truthOf(!d.equal(top, lit))
		case OpContains:
			return truthOf(d.containsDocument(top, lit))
		}
		return truthOf(d.hasKey(top, key))
	}
	switch op {
	case OpEq:
		return truthOf(core.JSONEqual(doc, lit))
	case OpNe:
		return truthOf(!core.JSONEqual(doc, lit))
	case OpContains:
		return truthOf(JSONContains(doc, lit))
	}
	return truthOf(JSONHasKey(doc, key))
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
