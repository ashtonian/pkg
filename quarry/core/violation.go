package core

import (
	"errors"
	"strconv"
	"strings"
)

// ErrConflict is a write refused because a unique constraint, or the key,
// already holds one of its rows' values (*ConstraintError of kind
// ConstraintUnique).
var ErrConflict = errors.New("a unique constraint already holds the value")

// ConstraintKind is the kind of database constraint a write violated.
type ConstraintKind uint8

const (
	// ConstraintUnique is a unique constraint or the key: the value is held
	// already. It matches ErrConflict.
	ConstraintUnique ConstraintKind = iota + 1
	// ConstraintReference is a foreign key: a delete its referencing rows
	// restrict, or a write naming a row the referenced table lacks.
	ConstraintReference
	// ConstraintCheck is a check constraint the row does not satisfy.
	ConstraintCheck
)

func (k ConstraintKind) String() string {
	switch k {
	case ConstraintUnique:
		return "unique"
	case ConstraintReference:
		return "foreign key"
	case ConstraintCheck:
		return "check"
	}
	unknown := "constraint kind " + strconv.Itoa(int(k))
	return unknown
}

// ConstraintError is a write the database refused for violating a
// constraint, as a provider classifies it: every provider classifies a
// unique constraint the resource declares (quarry.Unique) by its name
// and its columns, and the key by its columns, alike. Err is the
// driver's error, nil where the provider holds the constraint itself (the
// memory provider). It is the cause of the *quarry.StatementError naming
// the stage whose statement violated it, which names the table.
type ConstraintError struct {
	// Table is the table of the resource whose write it was.
	Table string
	Kind  ConstraintKind
	// Key reports a violation of the key, whose Constraint is empty and
	// whose Columns are the key columns. A provider tells the key by the
	// columns the database reports (SQLite, the memory provider) or by the
	// name of the key's constraint its catalog read (PostgreSQL,
	// CockroachDB), so one that reads no constraint (SkipCatalogCheck)
	// leaves it unset there and names the database's constraint.
	Key bool
	// Constraint is the constraint's name: a declared unique constraint's,
	// or the name the database reports for any other; empty for the key,
	// and where the database reports none (SQLite's foreign keys and
	// undeclared unique indexes).
	Constraint string
	// Relation is the belongs-to whose reference the write broke, where
	// the provider holds references itself (the memory provider): a row
	// naming no target row, or a delete or update of a row others name.
	// Empty where the database's foreign key refused the write.
	Relation string
	// Columns are the constraint's columns: a declared unique
	// constraint's or the key's, in their declared order; otherwise those
	// the database reports, nil where it reports none.
	Columns []string
	// Index is the row of the write's batch that violated it, from zero;
	// -1 where the provider cannot tell, as a SQL provider cannot within a
	// statement of several rows.
	Index int
	Err   error
}

func (e *ConstraintError) Error() string {
	var b strings.Builder
	switch {
	case e.Key:
		b.WriteString("the key (" + strings.Join(e.Columns, ", ") + ") holds the value already")
	case e.Kind == ConstraintUnique:
		b.WriteString("the unique constraint " + e.described() + " holds the value already")
	case e.Kind == ConstraintReference:
		b.WriteString("the foreign key " + e.described() + " refuses the write")
	default:
		b.WriteString("the " + e.Kind.String() + " constraint " + e.described() + " refuses the row")
	}
	if e.Index >= 0 {
		b.WriteString(" (row " + strconv.Itoa(e.Index) + ")")
	}
	if e.Err != nil {
		b.WriteString(": " + e.Err.Error())
	}
	msg := b.String()
	return msg
}

// described is the constraint's name, or its relation's, and its columns,
// as much of either as is known.
func (e *ConstraintError) described() string {
	name := e.Constraint
	switch {
	case name == "" && e.Relation != "":
		name = "of relation " + strconv.Quote(e.Relation)
	case name == "":
		name = "(unnamed)"
	}
	if len(e.Columns) == 0 {
		return name
	}
	described := name + " (" + strings.Join(e.Columns, ", ") + ")"
	return described
}

// Is matches ErrConflict for a unique constraint.
func (e *ConstraintError) Is(target error) bool {
	matched := target == ErrConflict && e.Kind == ConstraintUnique
	return matched
}

func (e *ConstraintError) Unwrap() error { return e.Err }
