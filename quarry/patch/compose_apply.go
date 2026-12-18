package patch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/canonical"
	"github.com/ashtonian/pkg/quarry/internal/jsonmerge"
)

// StoredRow reads one row's stored values: column's value in the form a
// row stores it (core.StorageValue), nil for NULL, and false for a column
// the row does not have.
type StoredRow func(column string) (value any, ok bool)

// RowWrite is what a composed update writes to one row.
type RowWrite struct {
	// Values are the stored values of the columns the update assigns
	// (ComposedPatch.Columns), in that order: each in the form a row
	// stores it, nil for NULL.
	Values []any
	// Changed reports whether a patch column or a set (WithSetTimestamp,
	// WithSetNull) reads back other than the row held it: the rows
	// WithChangePredicate's condition holds for. The stamps and the
	// increments are left out, so an update that skips unchanged rows
	// writes none of Values to a row it does not change.
	Changed bool
}

// Apply is the update applied to row, the stored values of one target: the
// values it writes, as the SQL BuildPatchSQL renders writes them, and
// whether the patch changes the row. An update that assigns no column
// writes nothing.
//
// A row that does not hold what a member operation needs (Preconditions)
// is one the patch does not apply to: Apply returns the first such
// operation's Precondition.Err, as a SQL update reports it, and writes
// nothing. A stamp of a SQL expression (WithAutoTimestampSQL) is an error,
// since only a database evaluates it, and so is a stored value that is not
// one of its column's type: a document or array that is not JSON text, or
// a counter that is not an integer.
//
// Each column is written as the database writes it:
//   - a value as core.StorageValue stores it for the type its path
//     declares, a clear as NULL or its path's empty value;
//   - a merge as RFC 7396 merges into the stored document, a NULL or
//     non-object one as {};
//   - appends onto the stored array, a NULL one as [];
//   - member writes over the stored document, in patch order;
//   - after a merge or the member writes, a map or a list they leave empty
//     that the document's type leaves out when empty, dropped;
//   - each stamp as its canonical timestamp text (core.FormatTimestamp), a
//     monotonic one (WithMonotonicTimestamp) at the later of its time and
//     the stored stamp plus its step, and each counter one more than it
//     holds, a NULL one left NULL.
//
// Changed compares each patch column's stored and written values null-safe:
// a document as jsonb's equality compares it (member order aside, a number
// by its value, exactly) and a native array element by element, each by its
// type's value, in the forms SQLite's change predicate compares
// (canonical.Text); a float with its zero's sign; an interval by its
// canonical text, so P30D written over a stored P1M, one value, changes the
// row as it does on every SQL provider; and any other value as its column's
// type orders it (core.CompareCanonical): a timestamp by its instant, a
// decimal by its value. What a document or array type writes itself
// (core.TypeInfo.WritesItself), and a scalar that holds no value of its
// column's type, compare as stored, as SQLite compares them. PostgreSQL and
// CockroachDB reach another verdict where a column keeps more of a number
// than its value: a document's at another scale, 1.0 over 1, and an array's
// float zero of the other sign change their row.
func (c *ComposedPatch) Apply(row StoredRow) (RowWrite, error) {
	if !c.Assigns() {
		return RowWrite{}, nil
	}
	r := &storedRow{row: row, documents: map[string]any{}}
	for _, need := range c.preconditions {
		doc, err := r.document(need.Column)
		if err != nil {
			return RowWrite{}, err
		}
		if !need.holds(doc) {
			err = need.Err()
			return RowWrite{}, err
		}
	}
	stamps, increments := c.written()
	write := RowWrite{Values: make([]any, 0, len(c.columns)+len(c.sets)+len(stamps)+len(increments))}
	for _, ch := range c.columns {
		before, err := r.value(ch.column)
		if err != nil {
			return RowWrite{}, err
		}
		after, err := ch.apply(r)
		if err != nil {
			return RowWrite{}, err
		}
		same, err := storedEqual(ch.compareType(), before, after)
		if err != nil {
			err = fmt.Errorf("patch: comparing column %s: %w", ch.column, err)
			return RowWrite{}, err
		}
		write.Changed = write.Changed || !same
		write.Values = append(write.Values, after)
	}
	for _, set := range c.sets {
		before, err := r.value(set.column)
		if err != nil {
			return RowWrite{}, err
		}
		after := set.stored()
		same, err := storedEqual(core.TypeInfo{Type: core.FieldTypeTimestamp}, before, after)
		if err != nil {
			err = fmt.Errorf("patch: comparing column %s: %w", set.column, err)
			return RowWrite{}, err
		}
		write.Changed = write.Changed || !same
		write.Values = append(write.Values, after)
	}
	for _, stamp := range stamps {
		stamped, err := r.stamp(stamp)
		if err != nil {
			return RowWrite{}, err
		}
		write.Values = append(write.Values, stamped)
	}
	for _, col := range increments {
		counted, err := r.increment(col)
		if err != nil {
			return RowWrite{}, err
		}
		write.Values = append(write.Values, counted)
	}
	return write, nil
}

// holds reports whether doc, a stored document as encoding/json decodes
// it, nil for NULL, holds what p needs, reading members through objects
// only, as the SQL dialects read them.
func (p Precondition) holds(doc any) bool {
	if p.Exists {
		_, found := documentMember(doc, p.Member)
		return found
	}
	parent, found := documentMember(doc, p.Member[:len(p.Member)-1])
	if !found {
		return false
	}
	_, object := parent.(map[string]any)
	return object
}

// storedRow reads a row's stored values, each document decoded once.
type storedRow struct {
	row       StoredRow
	documents map[string]any
}

func (r *storedRow) value(column string) (any, error) {
	v, ok := r.row(column)
	if !ok {
		err := fmt.Errorf("patch: the row holds no column %s", column)
		return nil, err
	}
	return v, nil
}

// document is the stored document column holds, decoded; nil for NULL.
// Member writes edit it in place, after every precondition has read it.
func (r *storedRow) document(column string) (any, error) {
	doc, ok := r.documents[column]
	if ok {
		return doc, nil
	}
	v, err := r.value(column)
	if err != nil {
		return nil, err
	}
	doc, err = canonical.Decode(v)
	if err != nil {
		err = fmt.Errorf("patch: column %s: %w", column, err)
		return nil, err
	}
	r.documents[column] = doc
	return doc, nil
}

// stamp is the stored value s stamps its column with: its time's
// canonical text, or for a monotonic stamp (WithMonotonicTimestamp) the
// later of it and the stored stamp plus its step (core.StampAfter), as
// sqlwrite.Dialect.MonotonicStamp renders it.
func (r *storedRow) stamp(s stampedColumn) (string, error) {
	if s.sql != "" {
		err := fmt.Errorf("patch: column %s is stamped by the SQL expression %s, which only a database evaluates", s.column, s.sql)
		return "", err
	}
	if s.step == 0 {
		stamp := core.FormatTimestamp(s.at)
		return stamp, nil
	}
	stored, err := r.value(s.column)
	if err != nil {
		return "", err
	}
	stamp, err := core.StampAfter(s.at, stored, s.step)
	if err != nil {
		err = fmt.Errorf("patch: column %s: %w", s.column, err)
		return "", err
	}
	return stamp, nil
}

// increment is one more than the counter column holds, NULL for NULL, as
// SQL adds.
func (r *storedRow) increment(column string) (any, error) {
	v, err := r.value(column)
	if err != nil || v == nil {
		return nil, err
	}
	n, ok := v.(int64)
	if !ok {
		err = fmt.Errorf("patch: counter column %s holds %s, not an integer", column, gowalker.TypeText(reflect.TypeOf(v)))
		return nil, err
	}
	if n == math.MaxInt64 {
		err = fmt.Errorf("patch: counter column %s holds %d, the largest integer it can", column, n)
		return nil, err
	}
	increment := n + 1
	return increment, nil
}

// apply is the value ch writes over the row's stored one.
func (ch *columnChange) apply(r *storedRow) (any, error) {
	switch ch.kind {
	case changeMerge:
		doc, err := r.document(ch.column)
		if err != nil {
			return nil, err
		}
		_, object := doc.(map[string]any)
		if ch.whole != nil && !object {
			whole, wholeErr := ch.whole.apply(r)
			return whole, wholeErr
		}
		patch, err := ch.mergeDocument()
		if err != nil {
			err = fmt.Errorf("%s for %s: %w", ch.ops[0].Op, ch.ops[0].Path, err)
			return nil, err
		}
		// The merge rebuilds every object on the way to a member it may
		// empty, so dropping one changes neither the row nor the patch.
		merged := jsonmerge.Apply(doc, patch)
		dropEmptied(merged, ch.drops)
		text, err := documentText(merged)
		return text, err
	case changeAppend:
		appendTo, err := ch.appendTo(r)
		return appendTo, err
	case changeMembers:
		doc, err := r.document(ch.column)
		if err != nil {
			return nil, err
		}
		for _, e := range ch.edits {
			var value any
			if e.op.Op != PatchOpRemove {
				// Decoded for each row: a later edit writes into the value
				// an earlier one set.
				err := decodeJSONDocument(e.value, &value)
				if err != nil {
					err = fmt.Errorf("%s for %s: %w", e.op.Op, e.op.Path, err)
					return nil, err
				}
			}
			var applied bool
			doc, applied = applyMember(doc, e.op.Op, e.member, value)
			if !applied {
				needErr := e.need.Err()
				return nil, needErr
			}
		}
		dropEmptied(doc, ch.drops)
		text, documentTextErr := documentText(doc)
		return text, documentTextErr
	}
	if ch.stored == nil {
		return nil, nil
	}
	v, err := ch.stored()
	if err != nil {
		err = storageError(ch.base.Path, err)
		return nil, err
	}
	return v, nil
}

// appendTo is the stored array with ch's elements appended, a NULL array
// as an empty one.
func (ch *columnChange) appendTo(r *storedRow) (any, error) {
	doc, err := r.document(ch.column)
	if err != nil {
		return nil, err
	}
	var elems []any
	if doc != nil {
		arr, ok := doc.([]any)
		if !ok {
			err = fmt.Errorf("patch: column %s holds %s, not an array, to append to", ch.column, jsonKind(doc))
			return nil, err
		}
		elems = arr
	}
	for _, op := range ch.appends {
		// An element no store holds names the operation appending it, as
		// the statement's append of it does.
		err := core.StoredInteger(op.appended())
		if err != nil {
			err = storageError(op.Path, err)
			return nil, err
		}
		elems = append(elems, op.appended())
	}
	v, err := core.StorageValue(ch.t, elems)
	if err != nil {
		err = storageError(ch.ops[0].Path, err)
		return nil, err
	}
	return v, nil
}

// compareType is the type ch's column is compared, and stored, as: a
// merged or member-written one as a document, and one written whole or
// appended to as its path declares.
func (ch *columnChange) compareType() core.TypeInfo {
	switch ch.kind {
	case changeMerge, changeMembers:
		document := core.TypeInfo{Type: core.FieldTypeJSON}
		return document
	}
	return ch.t
}

// storedEqual reports whether a and b, two stored values of a column of
// type t, are one value as Apply's Changed compares them.
func storedEqual(t core.TypeInfo, a, b any) (bool, error) {
	if a == nil || b == nil {
		ok := a == nil && b == nil
		return ok, nil
	}
	kind, byForm := canonical.StoredKind(t)
	if byForm && (kind == canonical.Document || kind.IsArray()) {
		x, err := canonical.Text(kind, a)
		if err != nil {
			return false, err
		}
		y, err := canonical.Text(kind, b)
		if err != nil {
			return false, err
		}
		ok := x == y
		return ok, nil
	}
	switch t.Type {
	case core.FieldTypeGeo, core.FieldTypeAny:
		// No order: equal as stored.
		ok := storedBytesEqual(a, b)
		return ok, nil
	case core.FieldTypeInterval:
		// By its canonical text, as the SQL providers' change predicates
		// compare it: P1M and P30D are one value, which PostgreSQL holds
		// and reads back apart, so writing one over the other changes the
		// row.
		x, xerr := canonical.Text(kind, a)
		y, yerr := canonical.Text(kind, b)
		if xerr != nil || yerr != nil {
			ok := storedBytesEqual(a, b)
			return ok, nil
		}
		ok := x == y
		return ok, nil
	case core.FieldTypeFloat:
		x, xok := a.(float64)
		y, yok := b.(float64)
		if xok && yok && x == 0 && y == 0 {
			ok := math.Signbit(x) == math.Signbit(y)
			return ok, nil
		}
	}
	order, err := core.CompareCanonical(t, a, b)
	if err != nil {
		// A stored value that holds no value of the column's type, which
		// only SQLite stores (text that is no UUID, a legacy midnight
		// timestamp in a date column), compares as stored, as SQLite's
		// change predicate compares it; an undeclared type orders scalars
		// of one kind, and values of two kinds differ.
		ok := storedBytesEqual(a, b)
		return ok, nil
	}
	ok := order == 0
	return ok, nil
}

// storedBytesEqual reports whether a and b are equal as stored, text and
// bytes alike.
func storedBytesEqual(a, b any) bool {
	x, xbytes := a.([]byte)
	y, ybytes := b.([]byte)
	switch {
	case xbytes && ybytes:
		equal := bytes.Equal(x, y)
		return equal
	case xbytes:
		deepEqual := reflect.DeepEqual(string(x), b)
		return deepEqual
	case ybytes:
		deepEqual := reflect.DeepEqual(a, string(y))
		return deepEqual
	}
	deepEqual := reflect.DeepEqual(a, b)
	return deepEqual
}

// documentText is doc, a document as encoding/json decodes one, as a row
// stores it: its JSON text.
func documentText(doc any) (any, error) {
	text, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	s := string(text)
	return s, nil
}

// jsonKind names the JSON type of v, a decoded document.
func jsonKind(v any) string {
	switch v.(type) {
	case map[string]any:
		return "an object"
	case []any:
		return "an array"
	case string:
		return "a string"
	case json.Number:
		return "a number"
	case bool:
		return "a boolean"
	}
	return "null"
}
