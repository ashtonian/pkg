package core

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// StorageEnum is the storage tag that declares a string field's column a
// database enum (SQLEnum), whose labels the field's enum tag lists in the
// order the type declares them: `storage:"enum" enum:"low,medium,high"`.
const StorageEnum = "enum"

// Enum is a database enum's labels in the order its type declares them,
// which orders the enum's values on every provider: by their label's
// position, not by their text. PostgreSQL and CockroachDB order an enum
// column so themselves; SQLite and the memory provider, which hold the
// labels as text, order by the position Enum gives each. Its labels are
// fixed when it is built, so a TypeInfo holds it by pointer.
type Enum struct {
	labels    []string
	positions map[string]int
}

// NewEnum is the enum of labels, listed in the order the type declares
// them. No label, a label listed twice and a label holding NUL, which no
// database's text holds, are errors.
func NewEnum(labels []string) (*Enum, error) {
	if len(labels) == 0 {
		err := errors.New("an enum declares no labels")
		return nil, err
	}
	positions := make(map[string]int, len(labels))
	for i, label := range labels {
		if strings.ContainsRune(label, 0) {
			err := fmt.Errorf("enum label %d, %q, holds NUL", i+1, label)
			return nil, err
		}
		_, listed := positions[label]
		if listed {
			err := fmt.Errorf("enum label %q is listed twice", label)
			return nil, err
		}
		positions[label] = i
	}
	e := &Enum{labels: slices.Clone(labels), positions: positions}
	return e, nil
}

// Labels are e's labels in their order.
func (e *Enum) Labels() []string {
	labels := slices.Clone(e.labels)
	return labels
}

// Position is label's position among e's labels, the first's 0; false for
// a value that is no label of e.
func (e *Enum) Position(label string) (int, bool) {
	at, ok := e.positions[label]
	return at, ok
}

// Equal reports whether e and other list the same labels in the same
// order. Two nil enums are equal, and a nil one equals no other.
func (e *Enum) Equal(other *Enum) bool {
	if e == nil || other == nil {
		bothNil := e == other
		return bothNil
	}
	equal := slices.Equal(e.labels, other.labels)
	return equal
}

// String is e's labels in their order, each quoted, as an error names
// them.
func (e *Enum) String() string {
	quoted := make([]string, len(e.labels))
	for i, label := range e.labels {
		quoted[i] = strconv.Quote(label)
	}
	s := strings.Join(quoted, ", ")
	return s
}

// scalar is text, a value of a column of e, as the Scalar it orders as: its
// label's position. A value that is no label is an error.
func (e *Enum) scalar(text string) (Scalar, error) {
	at, ok := e.positions[text]
	if !ok {
		err := fmt.Errorf("%q is no label of the enum (%s)", text, e)
		return Scalar{}, err
	}
	s := Scalar{text: text, bits: uint64(at), kind: scalarEnum}
	return s, nil
}
