package filter

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// Lookup is the set a membership constraint tests a row's field against: the
// Project column (or ProjectKey columns) of the rows of Table that Where
// selects. SQL backends compile it to
// `field IN (SELECT project FROM table WHERE …)`; a
// backend that holds rows in memory resolves it once per request with
// ResolveMemberships. Identifiers are quoted, so they match names as created:
// Table is a table or view, optionally schema-qualified; Project and every
// condition column are plain column names.
type Lookup struct {
	Table   string
	Project string
	// ProjectKey, in place of Project, projects a key of several columns:
	// each value the lookup answers is a core.Key of a value per column, in
	// ProjectKey's order, a NULL column's value nil. A membership tests
	// one field, so only WhereKeyMember tests such a lookup in SQL;
	// ResolveMemberships asks one of a store to resolve a relation that
	// correlates keys of several columns.
	ProjectKey []string
	// Where selects the lookup rows; nil selects every row.
	Where *LookupCond
	// Filter further selects the lookup rows by a filter over the lookup
	// table's own schema: a relation's target filter, its tenancy, soft
	// deletion and policy composed in. SQL renders it in the
	// subquery's WHERE; ResolveMemberships sends a lookup with a Filter
	// only to a RelationLookup, so a store that cannot evaluate it refuses
	// the request instead of ignoring it.
	Filter *ParsedFilter
}

// LookupOp is the comparison a LookupCond leaf makes.
type LookupOp string

const (
	// LookupOpEq selects rows whose column equals Value.
	LookupOpEq LookupOp = "eq"
	// LookupOpIn selects rows whose column is one of Values; an empty list
	// selects no row.
	LookupOpIn LookupOp = "in"
	// LookupOpNull selects rows whose column is NULL.
	LookupOpNull LookupOp = "null"
	// LookupOpNotNull selects rows whose column is not NULL.
	LookupOpNotNull LookupOp = "not_null"
	// LookupOpMember selects rows whose column is among the values Lookup
	// projects. ResolveMemberships answers the inner lookup first, so a
	// store sees LookupOpIn in its place.
	LookupOpMember LookupOp = "member"
	// LookupOpKeyIn selects rows whose Columns, together, equal one of Keys,
	// each a value per column in Columns' order; no keys select no row.
	LookupOpKeyIn LookupOp = "key_in"
	// LookupOpKeyMember selects rows whose Columns, together, are among the
	// keys Lookup projects (Lookup.ProjectKey). ResolveMemberships answers
	// the inner lookup first, so a store sees LookupOpKeyIn in its place.
	LookupOpKeyMember LookupOp = "key_member"
)

// LookupCond is a condition over one lookup row: a leaf comparing Column,
// or the key of several Columns, or a group of conditions all of which
// (And) or one of which (Or) hold. It has no negation, so a comparison with
// a NULL column selects nothing, exactly as in SQL. Build one with WhereEq,
// WhereIn, WhereNull, WhereNotNull, WhereMember, WhereKeyIn,
// WhereKeyMember, WhereAll and WhereAny.
type LookupCond struct {
	Column  string
	Columns []string // LookupOpKeyIn, LookupOpKeyMember
	Op      LookupOp
	Value   any        // LookupOpEq
	Values  []any      // LookupOpIn
	Keys    []core.Key // LookupOpKeyIn
	Lookup  *Lookup    // LookupOpMember, LookupOpKeyMember

	// Types, when set, types a comparison's column, or each of Columns in
	// order, as scalars: the column and its values compare as a filter
	// compares the type, a decimal by value and a timestamp at its
	// instant, whatever Go types hold them, and a member's column and the
	// inner lookup's projection likewise. Unset, a comparison takes its
	// type from its values' Go types and a member compares as stored. A
	// relation resolved outside SQL types every condition by its columns'
	// types (core.RelationSchema), so pairs stored under another spelling
	// relate as in SQL.
	Types []core.TypeInfo

	And []*LookupCond
	Or  []*LookupCond
}

// typed is c with its compared columns typed by types (LookupCond.Types).
func (c *LookupCond) typed(types []core.TypeInfo) *LookupCond {
	c.Types = types
	return c
}

// WhereEq selects rows whose column equals v.
func WhereEq(column string, v any) *LookupCond {
	whereEq := &LookupCond{Column: column, Op: LookupOpEq, Value: v}
	return whereEq
}

// WhereIn selects rows whose column is one of vs; no values select no row.
func WhereIn(column string, vs ...any) *LookupCond {
	whereIn := &LookupCond{Column: column, Op: LookupOpIn, Values: vs}
	return whereIn
}

// WhereNull selects rows whose column is NULL.
func WhereNull(column string) *LookupCond {
	whereNull := &LookupCond{Column: column, Op: LookupOpNull}
	return whereNull
}

// WhereNotNull selects rows whose column is not NULL.
func WhereNotNull(column string) *LookupCond {
	whereNotNull := &LookupCond{Column: column, Op: LookupOpNotNull}
	return whereNotNull
}

// WhereMember selects rows whose column is among the values l projects.
func WhereMember(column string, l *Lookup) *LookupCond {
	whereMember := &LookupCond{Column: column, Op: LookupOpMember, Lookup: l}
	return whereMember
}

// WhereKeyIn selects rows whose columns, together, equal one of keys, each a
// value per column in columns' order; no keys select no row. A key of one
// column is WhereIn's.
func WhereKeyIn(columns []string, keys ...core.Key) *LookupCond {
	cond := &LookupCond{Columns: columns, Op: LookupOpKeyIn, Keys: keys}
	return cond
}

// WhereKeyMember selects rows whose columns, together, are among the keys l
// projects (Lookup.ProjectKey, of as many columns). A key of one column is
// WhereMember's.
func WhereKeyMember(columns []string, l *Lookup) *LookupCond {
	cond := &LookupCond{Columns: columns, Op: LookupOpKeyMember, Lookup: l}
	return cond
}

// WhereAll selects rows every condition selects.
func WhereAll(conds ...*LookupCond) *LookupCond {
	whereAll := &LookupCond{And: conds}
	return whereAll
}

// WhereAny selects rows at least one condition selects.
func WhereAny(conds ...*LookupCond) *LookupCond {
	whereAny := &LookupCond{Or: conds}
	return whereAny
}

var (
	lookupIdent      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	lookupQualifiedT = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)
)

func (l *Lookup) validate() error {
	if l == nil {
		err := invalidLookup("a membership constraint needs a lookup")
		return err
	}
	if !lookupQualifiedT.MatchString(l.Table) {
		err := invalidLookup(fmt.Sprintf("lookup table %q is not an identifier", l.Table))
		return err
	}
	if l.ProjectKey == nil {
		if !lookupIdent.MatchString(l.Project) {
			err := invalidLookup(fmt.Sprintf("lookup column %q is not an identifier", l.Project))
			return err
		}
	} else {
		if l.Project != "" {
			err := invalidLookup(fmt.Sprintf("lookup on %s projects both Project and ProjectKey", l.Table))
			return err
		}
		err := checkLookupKey(l.ProjectKey)
		if err != nil {
			return err
		}
	}
	if l.Where != nil {
		err := l.Where.validate()
		if err != nil {
			return err
		}
	}
	if l.Filter != nil && l.Filter.ast != nil && hasRelation(l.Filter.ast.Root) {
		err := invalidLookup(fmt.Sprintf("lookup on %s filters by a relation; resolve it first", l.Table))
		return err
	}
	return nil
}

// validateProjecting is validate, with l projecting n columns: one for a
// membership, a key's for a key member.
func (l *Lookup) validateProjecting(n int) error {
	err := l.validate()
	if err != nil {
		return err
	}
	projected := l.projected()
	if len(projected) == n {
		return nil
	}
	if n == 1 {
		err = invalidLookup(fmt.Sprintf("lookup on %s projects the key (%s); a membership tests one field", l.Table, strings.Join(projected, ", ")))
		return err
	}
	err = invalidLookup(fmt.Sprintf("lookup on %s projects %d columns (%s) for a key of %d", l.Table, len(projected), strings.Join(projected, ", "), n))
	return err
}

// addTables adds the tables l reads to tables: its own, and those of the
// lookups its condition and its filter test membership in
// (PolicyConstraints.LookupTables). A nil l reads none.
func (l *Lookup) addTables(tables *[]string) {
	if l == nil {
		return
	}
	*tables = append(*tables, l.Table)
	l.Where.addTables(tables)
	if l.Filter != nil && l.Filter.ast != nil {
		addNodeLookupTables(l.Filter.ast.Root, tables)
	}
}

// addTables adds the tables of the lookups c and its children test
// membership in to tables.
func (c *LookupCond) addTables(tables *[]string) {
	if c == nil {
		return
	}
	c.Lookup.addTables(tables)
	for _, child := range c.And {
		child.addTables(tables)
	}
	for _, child := range c.Or {
		child.addTables(tables)
	}
}

// addNodeLookupTables adds the tables of the lookups n and its children
// test membership in to tables.
func addNodeLookupTables(n *FilterNode, tables *[]string) {
	if n == nil {
		return
	}
	n.Member.addTables(tables)
	for _, child := range n.Children {
		addNodeLookupTables(child, tables)
	}
}

// projected are the columns l projects: Project alone, or ProjectKey.
func (l *Lookup) projected() []string {
	if l.ProjectKey != nil {
		return l.ProjectKey
	}
	columns := []string{l.Project}
	return columns
}

// checkLookupKey refuses the columns of a key of several that are fewer
// than two, name a column twice or name one that is no identifier.
func checkLookupKey(columns []string) error {
	if len(columns) < 2 {
		err := invalidLookup(fmt.Sprintf("lookup key (%s) has %d columns; a key of one column is the column itself", strings.Join(columns, ", "), len(columns)))
		return err
	}
	for i, c := range columns {
		if !lookupIdent.MatchString(c) {
			err := invalidLookup(fmt.Sprintf("lookup column %q is not an identifier", c))
			return err
		}
		if slices.Contains(columns[:i], c) {
			err := invalidLookup(fmt.Sprintf("lookup key (%s) names %q twice", strings.Join(columns, ", "), c))
			return err
		}
	}
	return nil
}

// validateTypes refuses Types on a NULL test, which compares nothing, and
// Types that do not type each compared column as a scalar, or whose type a
// compared value cannot take.
func (c *LookupCond) validateTypes() error {
	if c.Types == nil {
		return nil
	}
	compared := []string{c.Column}
	switch c.Op {
	case LookupOpKeyIn, LookupOpKeyMember:
		compared = c.Columns
	case LookupOpNull, LookupOpNotNull:
		err := invalidLookup(fmt.Sprintf("lookup column %q: a NULL test has no type to compare by", c.Column))
		return err
	}
	if len(c.Types) != len(compared) {
		err := invalidLookup(fmt.Sprintf("lookup condition on (%s) types %d of its %d columns", strings.Join(compared, ", "), len(c.Types), len(compared)))
		return err
	}
	for i, t := range c.Types {
		if !core.IsKeyType(t.Type) {
			err := invalidLookup(fmt.Sprintf("lookup column %q is typed %s; a comparison compares scalars", compared[i], t.Type))
			return err
		}
	}
	var values [][]any
	switch c.Op {
	case LookupOpEq:
		values = [][]any{{c.Value}}
	case LookupOpIn:
		for _, v := range c.Values {
			values = append(values, []any{v})
		}
	case LookupOpKeyIn:
		for _, k := range c.Keys {
			values = append(values, k)
		}
	}
	for _, row := range values {
		for i, v := range row {
			if i >= len(c.Types) {
				continue
			}
			stored, err := lookupStored(compared[i], v)
			if err != nil {
				return err
			}
			if stored == nil {
				continue
			}
			_, err = core.NormalizeScalar(c.Types[i].Type, c.Types[i].NumberKind, projectedValue(stored))
			if err != nil {
				err = invalidLookup(fmt.Sprintf("lookup column %q: %v", compared[i], err))
				return err
			}
		}
	}
	return nil
}

// validateKey checks a key condition: its Columns, and its Keys of a NULL-free
// value per column, or its Lookup projecting as many columns.
func (c *LookupCond) validateKey() error {
	if c.Column != "" {
		err := invalidLookup(fmt.Sprintf("lookup key condition names column %q; a key's columns are its Columns", c.Column))
		return err
	}
	err := checkLookupKey(c.Columns)
	if err != nil {
		return err
	}
	key := strings.Join(c.Columns, ", ")
	if c.Op == LookupOpKeyMember {
		if c.Lookup == nil {
			err = invalidLookup(fmt.Sprintf("lookup key (%s) is a member of no lookup", key))
			return err
		}
		err = c.Lookup.validateProjecting(len(c.Columns))
		return err
	}
	for i, k := range c.Keys {
		if len(k) != len(c.Columns) {
			err = invalidLookup(fmt.Sprintf("lookup key (%s): key %d has %d values", key, i, len(k)))
			return err
		}
		for j, v := range k {
			stored, err := lookupStored(c.Columns[j], v)
			if err != nil {
				return err
			}
			if stored == nil {
				err = invalidLookup(fmt.Sprintf("lookup key (%s): key %d holds NULL, which equals no row", key, i))
				return err
			}
		}
	}
	return nil
}

func (c *LookupCond) validate() error {
	if c == nil {
		err := invalidLookup("lookup condition is nil")
		return err
	}
	forms := 0
	if c.Column != "" || len(c.Columns) > 0 || c.Op != "" {
		forms++
	}
	if len(c.And) > 0 {
		forms++
	}
	if len(c.Or) > 0 {
		forms++
	}
	if forms != 1 {
		err := invalidLookup("a lookup condition is exactly one of a comparison, And or Or")
		return err
	}
	for _, g := range [][]*LookupCond{c.And, c.Or} {
		for _, child := range g {
			err := child.validate()
			if err != nil {
				return err
			}
		}
	}
	if len(c.And) > 0 || len(c.Or) > 0 {
		return nil
	}
	err := c.validateTypes()
	if err != nil {
		return err
	}
	if c.Op == LookupOpKeyIn || c.Op == LookupOpKeyMember {
		err = c.validateKey()
		return err
	}
	if c.Columns != nil {
		err = invalidLookup(fmt.Sprintf("lookup condition on %q is %s, which compares one column; Columns are a key condition's", c.Column, c.Op))
		return err
	}
	if !lookupIdent.MatchString(c.Column) {
		err = invalidLookup(fmt.Sprintf("lookup column %q is not an identifier", c.Column))
		return err
	}
	switch c.Op {
	case LookupOpEq:
		stored, err := lookupStored(c.Column, c.Value)
		if err != nil {
			return err
		}
		if stored == nil {
			err = invalidLookup(fmt.Sprintf("lookup column %q compares with NULL; use WhereNull", c.Column))
			return err
		}
	case LookupOpIn:
		for _, v := range c.Values {
			stored, err := lookupStored(c.Column, v)
			if err != nil {
				return err
			}
			if stored == nil {
				err = invalidLookup(fmt.Sprintf("lookup column %q lists NULL; use WhereNull", c.Column))
				return err
			}
		}
	case LookupOpNull, LookupOpNotNull:
	case LookupOpMember:
		if c.Lookup == nil {
			invalidLookupErr := invalidLookup(fmt.Sprintf("lookup column %q is a member of no lookup", c.Column))
			return invalidLookupErr
		}
		validateProjectingErr := c.Lookup.validateProjecting(1)
		return validateProjectingErr
	default:
		invalidLookupErr := invalidLookup(fmt.Sprintf("lookup column %q has unknown operator %q", c.Column, c.Op))
		return invalidLookupErr
	}
	return nil
}

// invalidLookup is a membership lookup that cannot be built or answered.
// Only a policy declares one, so it is the server's fault.
func invalidLookup(msg string) error {
	err := fmt.Errorf("%w: %s", ErrPolicyInvalid, msg)
	return err
}

// memberNode is the AST node of a membership constraint on field.
func memberNode(field *FieldSchema, l *Lookup) (*FilterNode, error) {
	err := l.validateProjecting(1)
	if err != nil {
		return nil, err
	}
	if !core.IsKeyType(field.DataType) {
		err = invalidLookup(fmt.Sprintf("membership on %s field '%s'; a membership tests a scalar field",
			field.DataType, field.ExternalName))
		return nil, err
	}
	node := &FilterNode{Field: field, Op: OpMember, Member: l}
	return node, nil
}
