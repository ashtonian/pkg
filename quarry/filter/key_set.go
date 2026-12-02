package filter

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// KeySet is the set an OpKeyIn node tests a row against: the row's Fields,
// together, equal one of Keys, each holding a canonical value per field in
// field order. Table is the table the fields are columns of: a statement
// may read them under an alias, but PostgreSQL types the bound set by the
// table's own columns, an array per field.
type KeySet struct {
	Table  string
	Fields []*FieldSchema
	Keys   []core.Key
}

// keyNode compiles a key constraint (PolicyConstraint.Fields). One column
// compiles exactly as a constraint on Field does, an empty set as an empty
// `$in`; a key of several columns is an AND of equalities under OpEq and a
// KeySet under OpIn, over stored columns only: a computed column
// (ResourceSchema.Computed) is no column of the table the set is typed by,
// and reading the stored column beneath it would test another
// value than a constraint on the field alone does.
func keyNode(norm *FilterParser, schema *ResourceSchema, c *PolicyConstraint) (*FilterNode, error) {
	if c.Field != "" || c.Member != nil {
		err := fmt.Errorf("%w: a key constraint names its columns in Fields alone, with no Field or Member", ErrPolicyInvalid)
		return nil, err
	}
	if c.Operator != OpEq && c.Operator != OpIn {
		err := fmt.Errorf("%w: key constraint on %s: operator %q; a key constraint is $eq or $in", ErrPolicyInvalid, strings.Join(c.Fields, ", "), c.Operator)
		return nil, err
	}
	keys, err := constraintKeys(c)
	if err != nil {
		return nil, err
	}
	if len(c.Fields) == 1 {
		single := *c
		single.Field, single.Fields = c.Fields[0], nil
		if c.Operator == OpEq {
			single.Value = keys[0][0]
		} else {
			values := make([]any, len(keys))
			for i, k := range keys {
				values[i] = k[0]
			}
			single.Value = values
		}
		var toNode *FilterNode
		toNode, err = constraintToNode(norm, schema, &single)
		return toNode, err
	}
	fields := make([]*FieldSchema, len(c.Fields))
	for i, name := range c.Fields {
		if slices.Contains(c.Fields[:i], name) {
			err = fmt.Errorf("%w: key constraint names %q twice", ErrPolicyInvalid, name)
			return nil, err
		}
		field, ok, err := schema.PolicyField(name)
		if err != nil {
			err = policyFault(name, err)
			return nil, err
		}
		if !ok {
			err = fmt.Errorf("%w: field %q is not a field of %s", ErrPolicyInvalid, name, schema.Name)
			return nil, err
		}
		err = keySetField(field, c.Operator, schema.computes(field.RowColumn()))
		if err != nil {
			err = policyFault(name, err)
			return nil, err
		}
		if i > 0 && field.Table != fields[0].Table {
			err = fmt.Errorf("%w: key constraint spans tables %s and %s", ErrPolicyInvalid, fields[0].Table, field.Table)
			return nil, err
		}
		fields[i] = field
	}
	normalized := make([]core.Key, len(keys))
	for i, k := range keys {
		normalized[i] = make(core.Key, len(fields))
		for j, field := range fields {
			_, v, err := policyValue(norm, field, OpEq, k[j])
			if err != nil {
				if c.UnknownIfInvalid {
					filterNode := unknownNode()
					return filterNode, nil
				}
				err = policyFault(field.ExternalName, err)
				return nil, err
			}
			normalized[i][j] = v
		}
	}
	var node *FilterNode
	switch {
	case c.Operator == OpEq:
		children := make([]*FilterNode, len(fields))
		for j, field := range fields {
			children[j] = &FilterNode{Field: field, Op: OpEq, Value: normalized[0][j]}
		}
		node = &FilterNode{Op: OpAnd, Children: children}
	case len(normalized) == 0:
		// An empty set admits no row, as an empty `$in` does.
		node = &FilterNode{Field: fields[0], Op: OpIn, Value: []any{}}
	default:
		node = &FilterNode{Op: OpKeyIn, Keys: &KeySet{Table: fields[0].Table, Fields: fields, Keys: normalized}}
	}
	if c.Negate {
		negated := &FilterNode{Op: OpNot, Children: []*FilterNode{node}}
		return negated, nil
	}
	return node, nil
}

// constraintKeys are a key constraint's keys, each as long as its Fields:
// one core.Key under OpEq, a []core.Key under OpIn.
func constraintKeys(c *PolicyConstraint) ([]core.Key, error) {
	var keys []core.Key
	switch v := c.Value.(type) {
	case core.Key:
		if c.Operator != OpEq {
			err := fmt.Errorf("%w: key constraint on %s: $in takes a []core.Key", ErrPolicyInvalid, strings.Join(c.Fields, ", "))
			return nil, err
		}
		keys = []core.Key{v}
	case []core.Key:
		if c.Operator != OpIn {
			err := fmt.Errorf("%w: key constraint on %s: $eq takes one core.Key", ErrPolicyInvalid, strings.Join(c.Fields, ", "))
			return nil, err
		}
		keys = v
	default:
		err := fmt.Errorf("%w: key constraint on %s: value %s is no core.Key", ErrPolicyInvalid, strings.Join(c.Fields, ", "), gowalker.TypeText(reflect.TypeOf(c.Value)))
		return nil, err
	}
	for i, k := range keys {
		if len(k) != len(c.Fields) {
			err := fmt.Errorf("%w: key constraint on %s: key %d has %d values; the key has %d columns",
				ErrPolicyInvalid, strings.Join(c.Fields, ", "), i, len(k), len(c.Fields))
			return nil, err
		}
	}
	return keys, nil
}

// keySetField refuses a key column a bound key set cannot test: one that is
// no stored column — a relation, a path, an expression, a computed column —
// or, for a set, one with no equality to compare by (core.IsKeyType).
func keySetField(f *FieldSchema, op FilterOperator, computed bool) error {
	if f.Relation != nil || f.Path != nil || f.Expr != "" || f.Column == "" {
		err := fmt.Errorf("field %s is not a column of %s", f.ExternalName, f.Table)
		return err
	}
	if computed {
		err := fmt.Errorf("field %s is a computed column of %s, which a key of several columns cannot compare; constrain it on its own Field", f.ExternalName, f.Table)
		return err
	}
	if op == OpIn && !core.IsKeyType(f.DataType) {
		err := fmt.Errorf("a key set compares scalar columns, and %s is %s", f.ExternalName, f.DataType)
		return err
	}
	return nil
}

// expand is the OR, over the keys, of the AND of each field's equality:
// what the set means, for a backend that evaluates rows one at a time.
func (ks *KeySet) expand() *FilterNode {
	branches := make([]*FilterNode, len(ks.Keys))
	for i, k := range ks.Keys {
		terms := make([]*FilterNode, len(ks.Fields))
		for j, f := range ks.Fields {
			terms[j] = &FilterNode{Field: f, Op: OpEq, Value: k[j]}
		}
		branches[i] = &FilterNode{Op: OpAnd, Children: terms}
	}
	disjunction := &FilterNode{Op: OpOr, Children: branches}
	return disjunction
}

// checkKeySet refuses a key set no statement renders and no plan
// evaluates (CompileFilter): one of no table, of fewer than two columns,
// of no keys, or of columns of several tables.
func checkKeySet(ks *KeySet) error {
	if ks == nil || len(ks.Fields) < 2 || len(ks.Keys) == 0 || ks.Table == "" {
		err := fmt.Errorf("%w: key set node has no table, columns or keys", ErrPolicyInvalid)
		return err
	}
	for _, f := range ks.Fields {
		if f.Table != ks.Fields[0].Table {
			err := fmt.Errorf("%w: key set spans %s and %s", ErrPolicyInvalid, ks.Fields[0].Table, f.Table)
			return err
		}
	}
	return nil
}

// buildKeySet compiles an OpKeyIn node: the row value of its columns IN the
// set, bound as one parameter whatever its length (Dialect.KeyIn).
func (b *SQLBuilder) buildKeySet(s *buildState, node *FilterNode) (string, error) {
	ks := node.Keys
	err := checkKeySet(ks)
	if err != nil {
		return "", err
	}
	columns := make([]string, len(ks.Fields))
	types := make([]core.TypeInfo, len(ks.Fields))
	for i, f := range ks.Fields {
		if b.exprs.computes(f) {
			err = fmt.Errorf("%w: key set column %s is computed", ErrPolicyInvalid, f.ExternalName)
			return "", err
		}
		columns[i], types[i] = f.Column, core.TypeInfo{Type: f.DataType, NumberKind: f.NumberKind}
	}
	keySet, err := b.dialect.KeyIn(ks.Table, ks.Fields[0].Table, columns, types, ks.Keys, true, s.binder(b.dialect))
	return keySet, err
}

// keyText is the compact JSON array of the expressions' texts, the text
// core.KeyText gives a key of several columns.
func (d PostgresDialect) keyText(exprs []string) string {
	keyText := pgKeyText(d, exprs)
	return keyText
}

func pgKeyText(d postgresFamily, exprs []string) string {
	texts := make([]string, len(exprs))
	for i, e := range exprs {
		texts[i] = d.textKey(e)
	}
	keyText := "array_to_json(ARRAY[" + strings.Join(texts, ", ") + "])::text"
	return keyText
}

// keyText is the compact JSON array of the expressions' texts, the text
// core.KeyText gives a key of several columns.
func (d SQLiteDialect) keyText(exprs []string) string {
	texts := make([]string, len(exprs))
	for i, e := range exprs {
		texts[i] = d.textKey(e)
	}
	keyText := "json_array(" + strings.Join(texts, ", ") + ")"
	return keyText
}
