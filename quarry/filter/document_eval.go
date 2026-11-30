package filter

import "github.com/ashtonian/pkg/quarry/core"

// typedMember reports a member of type t is compared, keyed and sorted by
// its Scalar alone (readPathScalar), which every reading of it holds
// exactly. A timestamp member is not: its shape is checked as it is read,
// but an instant that does not exist ("2026-02-30T00:00:00Z") is refused
// only where it is compared, as PostgreSQL refuses the cast, so a filter
// checks its instant as it compares it (checkedInstant), a sort key as it
// reads it (KeyValueOrder.Read), and FacetKeys reads it boxed.
func typedMember(t core.FieldType) bool {
	ok := t != core.FieldTypeTimestamp
	return ok
}

// typedMember reports f's member, or a list member's elements, are read as
// typedMember says.
func (f *FieldSchema) typedMember() bool {
	t := f.DataType
	if t == core.FieldTypeArray {
		t = f.Elem
	}
	ok := typedMember(t)
	return ok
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
			truth := truthOf(d.equal(top, lit))
			return truth
		case OpNe:
			truth := truthOf(!d.equal(top, lit))
			return truth
		case OpContains:
			truth := truthOf(d.containsDocument(top, lit))
			return truth
		}
		truth := truthOf(d.hasKey(top, key))
		return truth
	}
	switch op {
	case OpEq:
		truth := truthOf(core.JSONEqual(doc, lit))
		return truth
	case OpNe:
		truth := truthOf(!core.JSONEqual(doc, lit))
		return truth
	case OpContains:
		truth := truthOf(JSONContains(doc, lit))
		return truth
	}
	truth := truthOf(JSONHasKey(doc, key))
	return truth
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
		equal := kind == nodeString && d.str(n) == x
		return equal
	case bool:
		equal := kind == nodeTrue && x || kind == nodeFalse && !x
		return equal
	case nil:
		equal := kind == nodeNull
		return equal
	}
	if kind != nodeNumber {
		return false
	}
	c, comparable := core.CompareNumbers(n.number(), lit)
	equal := comparable && c == 0
	return equal
}

// containsDocument is JSONContains of the document at entry i and needle.
func (d *Document) containsDocument(i uint32, needle any) bool {
	a, _ := d.entry(i)
	kindAt := d.kindAt(i)
	if kindAt == nodeArray && isJSONScalar(needle) {
		for e := a.at; e < a.at+a.n; e++ {
			if d.equal(e, needle) {
				return true
			}
		}
		return false
	}
	containsDocument := d.contains(i, needle)
	return containsDocument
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
	contains := kind != nodeObject && kind != nodeArray && d.equal(i, needle)
	return contains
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
			matched := m.kind == nodeString && d.str(m) == key
			if matched {
				return true
			}
		}
	case nodeString:
		hasKey := d.str(n) == key
		return hasKey
	}
	return false
}
