package sqlplan

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// ErrNoLockedKeys is For's refusal of a statement bound to locked keys
// when none are given: the write's first statement locked no row, so the
// statement would write none, and the write does not run it.
var ErrNoLockedKeys = errors.New("no locked keys")

// Bound is a statement of a write that may be bound to the rows the
// write's first statement locked (Update.Current or Lock, Delete.Lock):
// under READ COMMITTED each statement reads its own snapshot, so a row
// that comes to match the write's WHERE after that statement ran, restored
// or written by another transaction, would be reached by the later ones,
// which would lock it after rows of higher keys and outside the key order
// that keeps two writes from deadlocking. A statement Keyed to those rows
// reaches no other: its SQL is head, ANDed with the condition that the row
// of the write's table holds one of their keys, then tail. Its own
// parameters number first and the keys' after them, which every dialect's
// numbered placeholders bind wherever the condition stands.
type Bound struct {
	// table is the write's table, which For's refusals name.
	table      string
	head, tail string
	args       []any
	// keyed is the write's table, whose key columns the condition
	// compares, and the dialect it compiles for; nil for a statement of a
	// write without a first locking statement, which binds no keys.
	keyed *keyedOn
}

// keyedOn is what a Bound's key condition is compiled from.
type keyedOn struct {
	d   filter.Dialect
	res *backend.Resource
}

// unbound is the statement head followed by tail binding args, a write's
// of table, bound to no keys.
func unbound(table, head, tail string, args []any) Bound {
	b := Bound{table: table, head: head, tail: tail, args: args}
	return b
}

// keyedTo is the statement head followed by tail binding args, bound to
// the locked keys of res's rows when locks holds, compiled for d.
func keyedTo(d filter.Dialect, res *backend.Resource, locks bool, head, tail string, args []any) Bound {
	b := unbound(res.Table, head, tail, args)
	if locks {
		b.keyed = &keyedOn{d: d, res: res}
	}
	return b
}

// Keyed reports whether the statement is bound to the keys of the rows
// the write's first statement locked (For).
func (b Bound) Keyed() bool {
	keyed := b.keyed != nil
	return keyed
}

// SQL is the statement's text as compiled, without the key condition of
// a Keyed statement: what a description or a test reads of it.
func (b Bound) SQL() string {
	text := b.head + b.tail
	return text
}

// Args are the parameters the statement binds besides a Keyed
// statement's locked keys.
func (b Bound) Args() []any {
	return b.args
}

// For is the statement over the rows with keys locked, normalized to the
// key columns' types (backend.LockSink.LockedKeys): a Keyed statement
// reaches those rows alone and refuses no keys (ErrNoLockedKeys); any
// other is the statement as compiled and refuses keys, which it cannot
// bind.
func (b Bound) For(locked []core.Key) (Statement, error) {
	if b.keyed == nil {
		if len(locked) > 0 {
			err := fmt.Errorf("quarry: %s: %d locked keys given to a statement that binds none", b.table, len(locked))
			return Statement{}, err
		}
		stmt := Statement{SQL: b.head + b.tail, Args: b.args}
		return stmt, nil
	}
	if len(locked) == 0 {
		err := fmt.Errorf("quarry: %s: %w", b.table, ErrNoLockedKeys)
		return Statement{}, err
	}
	where, keyArgs, err := keysWhere(b.keyed.d, b.keyed.res, &filter.PolicyConstraints{}, locked, len(b.args))
	if err != nil {
		err = fmt.Errorf("quarry: %s: locked keys: %w", b.table, err)
		return Statement{}, err
	}
	args := make([]any, 0, len(b.args)+len(keyArgs))
	args = append(args, b.args...)
	args = append(args, keyArgs...)
	stmt := Statement{SQL: b.head + " AND " + where + b.tail, Args: args}
	return stmt, nil
}

// keysWhere is the WHERE that holds res's rows to base and to keys,
// compiled for d with its placeholders after offset ones: keys bind as one
// parameter per key column however many there are (filter.PolicyConstraint
// Fields). It reads no deleted column or policy beyond base: the keys are
// rows the write already reached.
func keysWhere(d filter.Dialect, res *backend.Resource, base *filter.PolicyConstraints, keys []core.Key, offset int) (string, []any, error) {
	base.Constraints = append(base.Constraints, &filter.PolicyConstraint{Fields: res.Key, Operator: filter.OpIn, Value: keys})
	ast, err := filter.ApplyPolicyConstraints(res.Schema, nil, base)
	if err != nil {
		return "", nil, err
	}
	where, err := filter.NewSQLBuilder(res.Schema, d, filter.WithStartParam(offset)).Build(ast)
	if err != nil {
		return "", nil, err
	}
	return where.Where, where.Args, nil
}

// keyProjection selects res's key columns in key order, each as the
// resource reads it (backend.SQLResource.Terms): what a write's Lock
// returns, which the sink scans as the keys it locked
// (backend.LockSink.Locked).
func keyProjection(res *backend.Resource, sql *backend.SQLResource) (string, error) {
	terms := make([]string, len(res.Key))
	for i, column := range res.Key {
		at := slices.Index(res.Columns, column)
		if at < 0 {
			err := fmt.Errorf("quarry: %s: key column %s is not a column the resource reads", res.Table, column)
			return "", err
		}
		terms[i] = sql.Terms[at]
	}
	joined := strings.Join(terms, ", ")
	return joined, nil
}
