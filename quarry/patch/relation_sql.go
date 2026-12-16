package patch

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/sqlwrite"
)

// RenderedRelationStatement is one DELETE or INSERT emitted for a
// relation patch op. The repository decorator runs each statement on
// the open transaction in slice order; statements within one rendered
// op are atomic with the owner UPDATE that produced the owner keys.
type RenderedRelationStatement struct {
	SQL  string
	Args []any
}

// RenderRelationOpOptions configures RenderRelationOp.
type RenderRelationOpOptions struct {
	// TenantValue is bound into every junction statement as the value of
	// RelationSchema.TenantColumn, and completes the keys a relation names
	// within the tenant (RelationSchema.TargetKeyTenant). Required when the
	// schema declares either: rendering fails without it unless Unscoped is
	// set, which completes no key. Ignored for other junctions.
	TenantValue any
	// Unscoped deliberately renders a tenant-scoped junction without a
	// tenant predicate. Never set it on a request path.
	Unscoped bool
	// Owner names the owner table, key and tenant column. A many-to-many
	// with a target (RelationSchema.TargetTable) needs it: its inserts
	// select the owner rows and the visible target rows instead of binding
	// raw values, so no pair names a target the request cannot see.
	Owner RelationOwner
	// TargetVisible renders the predicate (starting " AND ", or "") that
	// holds the target rows under alias to those the request may relate,
	// binding values with bind (filter.VisibleRelated). Required with a
	// TargetTable: inserts pair only visible targets, and deletes remove
	// only pairs to them.
	TargetVisible func(alias string, bind func(any) string) (string, error)
}

// RelationOwner is the table a relation's owners are rows of: Key are its
// key columns, paired by position with the relation's source columns.
//
// Tenant is their tenant column, which a pair table may hold in one column
// with the pair's own (core.RelationSchema.CheckPairs).
type RelationOwner struct {
	Table  string
	Key    []string
	Tenant string
}

// relationTarget is the alias the guarded statements read target rows by.
const relationTarget = "target__"

// RenderRelationOp renders the statements that apply a membership change to
// the pair table for the owners ownerKeys, for the caller to run in order in
// one transaction with the owner statement. Owners and values each bind as
// one parameter, so a statement's parameter count is independent of both
// counts; pairs written are owners times values.
//
//	replace with values:  DELETE FROM j AS pairs__ WHERE <source in owners> [AND tenant = t] AND <target not in values>
//	                      INSERT INTO j (source, target [, tenant]) SELECT … owners × values … ON CONFLICT DO NOTHING
//	replace with none:    DELETE FROM j AS pairs__ WHERE <source in owners> [AND tenant = t]
//	add:                  INSERT … ON CONFLICT DO NOTHING
//	remove:               DELETE FROM j AS pairs__ WHERE <source in owners> [AND tenant = t] AND <target in values>
//
// A set of keys is the row value of its columns IN / NOT IN the keys,
// bound as one parameter (filter.Dialect.KeyIn): each column and each
// key's value compare as a filter compares the column's type
// (RelationSchema.SourceTypes, TargetTypes), so a decimal stored as "1.50"
// is the pair of 1.5. Each op value is a target key: a scalar for a
// one-column target key, a core.Key of a value per target column for a
// longer one, and without the target's tenant column where the relation
// reads one tenant (RelationSchema.TargetKeyTenant), which TenantValue
// fills. Every key is written in its type's canonical form
// (core.NormalizeScalar), the form the pair table's unique key compares.
// With a target table (RelationSchema.TargetTable) the values name target
// rows, compared with the target's key as a filter compares its type: the
// insert selects the owner rows and the visible target rows, writing each
// pair with the target row's own key, and a delete's <target in values>
// holds the pairs to the visible target rows they join whose keys the
// values name (relationRenderer.joinedTargets), so pairs the request cannot
// see stay, and a value spelling a case-insensitive key otherwise than its
// row does names the row alike on both.
// Without one, the insert reads the owners and the values as the rows the
// dialect renders for them, each key typed as its column.
//
// No owners need no statements. An operation it cannot render is an error: a
// relation whose columns do not pair or are not typed
// (core.RelationSchema.Check), a tenant-scoped pair table without
// RenderRelationOpOptions.TenantValue (or Unscoped), target keys the tenant
// completes without TenantValue, an add or remove with no values, a null
// value, a key of another length than its columns, or a value its column's
// type cannot hold.
func RenderRelationOp(op RelationPatchOp, dialect filter.Dialect, ownerKeys []core.Key, opts RenderRelationOpOptions) ([]RenderedRelationStatement, error) {
	if op.Schema == nil {
		err := errors.New("patch: relation patch op has nil schema")
		return nil, err
	}
	if len(ownerKeys) == 0 {
		return nil, nil
	}
	err := op.check()
	if err != nil {
		return nil, err
	}
	rel := op.Schema
	err = opts.check(op.Field, rel)
	if err != nil {
		return nil, err
	}
	owners, err := relationKeys(ownerKeys, rel.SourceColumns, rel.SourceTypes)
	if err != nil {
		err = fmt.Errorf("patch: relation %s: owner keys: %w", op.Field, err)
		return nil, err
	}
	values, err := op.targetKeys(opts.TenantValue)
	if err != nil {
		return nil, err
	}
	d, err := sqlwrite.Of(dialect)
	if err != nil {
		return nil, err
	}
	r := relationRenderer{
		rel: rel, d: d, opts: opts, owners: owners, values: values,
		hasTenant: rel.TenantColumn != "" && !opts.Unscoped,
	}

	var stmts []RenderedRelationStatement
	if op.Verb != RelationVerbAdd {
		st, err := r.delete(op.Verb == RelationVerbReplace)
		if err != nil {
			err = fmt.Errorf("relation %s: %w", op.Field, err)
			return nil, err
		}
		stmts = append(stmts, st)
	}
	if op.Verb != RelationVerbRemove && len(values) > 0 {
		st, err := r.insert()
		if err != nil {
			err = fmt.Errorf("relation %s: %w", op.Field, err)
			return nil, err
		}
		stmts = append(stmts, st)
	}
	return stmts, nil
}

// check refuses options a relation's statements cannot be rendered with: a
// tenant-scoped pair table without TenantValue (or Unscoped), target keys
// the tenant completes (core.RelationSchema.TargetKeyTenant) without
// TenantValue, a pair table with one column for two of a pair's parts
// (core.RelationSchema.CheckPairs), and a relation through a target table
// without the owner table, an owner key pairing with its source columns, and
// the target's visibility.
func (opts RenderRelationOpOptions) check(field string, rel *core.RelationSchema) error {
	if rel.TenantColumn != "" && opts.TenantValue == nil && !opts.Unscoped {
		err := fmt.Errorf("relation junction %s is tenant-scoped (%s): set TenantValue or Unscoped", rel.JoinTable, rel.TenantColumn)
		return err
	}
	if rel.TargetKeyTenant != "" && opts.TenantValue == nil {
		err := fmt.Errorf("relation %s: its keys name a row within the tenant %s.%s holds: set TenantValue", field, rel.JoinTable, rel.TargetKeyTenant)
		return err
	}
	err := rel.CheckPairs(opts.Owner.Tenant)
	if err != nil {
		err = fmt.Errorf("relation %s: %w", field, err)
		return err
	}
	if rel.TargetTable == "" {
		return nil
	}
	if opts.Owner.Table == "" || len(opts.Owner.Key) == 0 || opts.TargetVisible == nil {
		err := fmt.Errorf("relation %s: a membership change through a target needs the owner table and the target's visibility", field)
		return err
	}
	if len(opts.Owner.Key) != len(rel.SourceColumns) {
		err := fmt.Errorf("relation %s: the owner key (%s) does not pair with the source columns (%s)",
			field, strings.Join(opts.Owner.Key, ", "), strings.Join(rel.SourceColumns, ", "))
		return err
	}
	return nil
}

// check refuses a membership change no store applies: one without a valid
// relation schema (core.RelationSchema.Check), an add or a remove of no
// value, and an unknown verb. RenderRelationOp refuses them.
func (op RelationPatchOp) check() error {
	if op.Schema == nil {
		err := errors.New("patch: relation patch op has nil schema")
		return err
	}
	err := op.Schema.Check()
	if err != nil {
		err = fmt.Errorf("patch: relation %s: %w", op.Field, err)
		return err
	}
	switch op.Verb {
	case RelationVerbReplace:
	case RelationVerbAdd, RelationVerbRemove:
		if len(op.Values) == 0 {
			err = fmt.Errorf("patch: relation %s: %s needs at least one value", op.Field, op.Verb)
			return err
		}
	default:
		err = fmt.Errorf("patch: relation %s: unknown relation verb %q", op.Field, op.Verb)
		return err
	}
	return nil
}

// targetKeys are op's values as keys of its relation's target columns, each
// normalized to its column's type (core.NormalizeKey): the targets a
// replace or an add pairs, and a remove unpairs. tenant completes the keys
// that name a row within it (core.RelationSchema.TargetKeyTenant).
func (op RelationPatchOp) targetKeys(tenant any) ([]core.Key, error) {
	if op.Schema == nil {
		err := errors.New("patch: relation patch op has nil schema")
		return nil, err
	}
	columns, types := namedColumns(op.Schema)
	keys, err := relationValueKeys(op.Values, columns, types)
	if err != nil {
		err = fmt.Errorf("patch: relation %s: values: %w", op.Field, err)
		return nil, err
	}
	if op.Schema.TargetKeyTenant == "" {
		return keys, nil
	}
	at := slices.Index(op.Schema.TargetColumns, op.Schema.TargetKeyTenant)
	held, err := core.NormalizeKey(op.Schema.TargetTypes[at:at+1], core.Key{tenant})
	if err != nil {
		err = fmt.Errorf("patch: relation %s: tenant: %w", op.Field, err)
		return nil, err
	}
	for i, key := range keys {
		keys[i] = slices.Insert(slices.Clone(key), at, held[0])
	}
	return keys, nil
}

// namedColumns are the target columns a membership's values name a row of
// rel by (core.RelationSchema.NamedKey), with their types.
func namedColumns(rel *core.RelationSchema) ([]string, []core.TypeInfo) {
	named := rel.NamedKey()
	columns := make([]string, len(named))
	types := make([]core.TypeInfo, len(named))
	for i, at := range named {
		columns[i], types[i] = rel.TargetColumns[at], rel.TargetTypes[at]
	}
	return columns, types
}

// relationValueKeys are a membership op's values as target keys of the
// columns (valueKeys), each in its columns' canonical form (relationKeys).
func relationValueKeys(values []any, columns []string, types []core.TypeInfo) ([]core.Key, error) {
	keys, err := valueKeys(values, columns)
	if err != nil {
		return nil, err
	}
	normalized, err := relationKeys(keys, columns, types)
	return normalized, err
}

// valueKeys are a membership op's values as keys of the columns, as given:
// a one-column key's value is the scalar itself, a longer key's a core.Key
// (or []any) of a value per column.
func valueKeys(values []any, columns []string) ([]core.Key, error) {
	keys := make([]core.Key, len(values))
	for i, v := range values {
		switch k := v.(type) {
		case core.Key:
			keys[i] = k
		case []any:
			keys[i] = k
		default:
			if len(columns) != 1 {
				err := fmt.Errorf("value %d is %s; a target key of %d columns is a core.Key", i, gowalker.TypeText(reflect.TypeOf(v)), len(columns))
				return nil, err
			}
			keys[i] = core.Key{v}
		}
	}
	return keys, nil
}

// relationKeys are keys as one parameter binds them: each in its columns'
// canonical form by the one key rule (core.NormalizeKey), which the root
// package's targets and owners are normalized by too, so a key binds alike
// as a target and as a relation's member, and within what every store
// holds (storedKeys).
func relationKeys(keys []core.Key, columns []string, types []core.TypeInfo) ([]core.Key, error) {
	out := make([]core.Key, len(keys))
	for i, k := range keys {
		normalized, err := core.NormalizeKey(types, k)
		if err != nil {
			valueErr, ok := errors.AsType[*core.KeyValueError](err)
			switch {
			case !ok:
				err = fmt.Errorf("key %d: %w", i, err)
				return nil, err
			case len(columns) == 1:
				err = fmt.Errorf("key %d: %w", i, valueErr.Err)
				return nil, err
			}
			err = fmt.Errorf("key %d: column %s: %w", i, columns[valueErr.Index], valueErr.Err)
			return nil, err
		}
		out[i] = normalized
	}
	err := storedKeys(out, columns, types)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// storedKeys refuses a key of keys holding, in a column of an integer
// type, an integer beyond the 64-bit signed range every store holds
// (core.ErrIntegerBeyondStorage): no row has that key, and a store that
// looked it up would find none and change the pairs as if it named no
// row. The error names the key and, of several, its column.
func storedKeys(keys []core.Key, columns []string, types []core.TypeInfo) error {
	for i, k := range keys {
		for c, t := range types {
			if t.Type != core.FieldTypeInt || c >= len(k) {
				continue
			}
			err := core.StoredInteger(k[c])
			if err == nil {
				continue
			}
			if len(columns) == 1 {
				err = fmt.Errorf("key %d: %w", i, err)
				return err
			}
			err = fmt.Errorf("key %d: column %s: %w", i, columns[c], err)
			return err
		}
	}
	return nil
}

// checkStored refuses op's values naming a target by an integer no store
// holds (storedKeys), as the values are given, before any store reads
// them.
func (op RelationPatchOp) checkStored() error {
	columns, types := namedColumns(op.Schema)
	keys, err := valueKeys(op.Values, columns)
	if err != nil {
		err = fmt.Errorf("relation %s: values: %w", op.Field, err)
		return err
	}
	err = storedKeys(keys, columns, types)
	return err
}

// relationRenderer renders one membership change's statements.
type relationRenderer struct {
	rel            *core.RelationSchema
	d              sqlwrite.Dialect
	opts           RenderRelationOpOptions
	owners, values []core.Key
	hasTenant      bool
}

// RelationPairs are the pairs a create writes of one relation: each owner,
// a created row's key as its table holds it, with its own targets, values
// as RelationPatchOp.Values holds them.
type RelationPairs struct {
	Field  string
	Schema *core.RelationSchema
	// Owners are the owners' keys and Targets each owner's targets, by
	// position: Targets[i] are Owners[i]'s.
	Owners  []core.Key
	Targets [][]any
}

// RenderRelationPairs renders the one statement that writes pairs, every
// owner with each of its own targets, ON CONFLICT DO NOTHING: an add of
// each owner's values, for owners that do not share them. The pairs bind
// as one set, so the statement's
// parameters do not grow with the pairs. Through a target table
// (RelationSchema.TargetTable) a pair is written only for a visible target
// row, with the owner row's and the target row's keys as they hold them,
// each equated with the pair's as a statement equating them compares
// them:
//
//	INSERT INTO j (source, target [, tenant])
//	SELECT owner__.key, target__.key [, owner__.tenant | target__.tenant]
//	FROM <pairs> , owners owner__, targets target__
//	WHERE <owner__.key = pair source> [AND owner__.tenant = t] AND <target__.key = pair target> <visible>
//
// No pair needs no statement, and the rendered statement is empty. It
// refuses what RenderRelationOp refuses of an add.
func RenderRelationPairs(p RelationPairs, dialect filter.Dialect, opts RenderRelationOpOptions) (RenderedRelationStatement, error) {
	rel := p.Schema
	if rel == nil {
		err := errors.New("patch: relation pairs have nil schema")
		return RenderedRelationStatement{}, err
	}
	err := rel.Check()
	if err != nil {
		err = fmt.Errorf("patch: relation %s: %w", p.Field, err)
		return RenderedRelationStatement{}, err
	}
	err = opts.check(p.Field, rel)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	if len(p.Owners) != len(p.Targets) {
		err = fmt.Errorf("patch: relation %s: %d owners for %d target sets", p.Field, len(p.Owners), len(p.Targets))
		return RenderedRelationStatement{}, err
	}
	var pairs []core.Key
	for i, owner := range p.Owners {
		if len(p.Targets[i]) == 0 {
			continue
		}
		op := RelationPatchOp{Field: p.Field, Schema: rel, Verb: RelationVerbAdd, Values: p.Targets[i]}
		var targets []core.Key
		targets, err = op.targetKeys(opts.TenantValue)
		if err != nil {
			return RenderedRelationStatement{}, err
		}
		for _, target := range targets {
			pairs = append(pairs, slices.Concat(owner, target))
		}
	}
	if len(pairs) == 0 {
		return RenderedRelationStatement{}, nil
	}
	columns := slices.Concat(rel.SourceColumns, rel.TargetColumns)
	types := slices.Concat(rel.SourceTypes, rel.TargetTypes)
	pairs, err = relationKeys(pairs, columns, types)
	if err != nil {
		err = fmt.Errorf("patch: relation %s: pairs: %w", p.Field, err)
		return RenderedRelationStatement{}, err
	}
	d, err := sqlwrite.Of(dialect)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	r := relationRenderer{rel: rel, d: d, opts: opts, hasTenant: rel.TenantColumn != "" && !opts.Unscoped}
	st, err := r.insertPairs(pairs)
	if err != nil {
		err = fmt.Errorf("relation %s: %w", p.Field, err)
		return RenderedRelationStatement{}, err
	}
	return st, nil
}

// statement accumulates one statement's arguments, numbering placeholders
// as they are bound.
type statement struct {
	d    sqlwrite.Dialect
	args []any
}

func (s *statement) bind(v any) string {
	s.args = append(s.args, v)
	bind := s.d.Placeholder(len(s.args))
	return bind
}

// tenant binds tenant, the value every pair's tenant column holds, as the
// dialect binds a column value of its Go type (filter.Dialect.MarshalValue):
// on PostgreSQL its text, which the column's type reads.
func (s *statement) tenant(tenant any) (string, error) {
	if tenant == nil {
		bind := s.bind(nil)
		return bind, nil
	}
	value, err := s.d.MarshalValue(tenant, core.TypeOf(reflect.TypeOf(tenant)))
	if err != nil {
		err = fmt.Errorf("relation tenant: %w", err)
		return "", err
	}
	bind := s.bind(value)
	return bind, nil
}

// in is the membership of columns of table, each qualified by alias and
// typed by types, in keys, bound as one parameter (filter.Dialect.KeyIn).
func (s *statement) in(table, alias string, columns []string, types []core.TypeInfo, keys []core.Key, member bool) (string, error) {
	keyIn, err := s.d.KeyIn(table, alias, columns, types, keys, member, s.bind)
	return keyIn, err
}

// equatedOperand is what key column c, typed t, compares by where a
// statement equates it with other: c read as the dialect reads it against
// other (filter.Dialect.EquatedKey), compared as its type compares
// (filter.Dialect.KeyOperand).
func equatedOperand(d sqlwrite.Dialect, c, other core.KeyColumn, t core.TypeInfo) (string, error) {
	read, err := d.EquatedKey(c, other, t)
	if err != nil {
		return "", err
	}
	operand := d.KeyOperand(read, t)
	return operand, nil
}

// keyColumns are columns of table, each read as column renders it.
func keyColumns(table string, column func(string) string, columns []string) []core.KeyColumn {
	keys := make([]core.KeyColumn, len(columns))
	for i, c := range columns {
		keys[i] = core.KeyColumn{Table: table, Column: c, Expr: column(c)}
	}
	return keys
}

// equatedRows are the operands of key columns left and right, typed by
// types, position by position, as a statement equating the two compares
// them (equatedOperand).
func equatedRows(d sqlwrite.Dialect, left, right []core.KeyColumn, types []core.TypeInfo) ([]string, []string, error) {
	lo, ro := make([]string, len(left)), make([]string, len(right))
	for i := range left {
		l, err := equatedOperand(d, left[i], right[i], types[i])
		if err != nil {
			return nil, nil, err
		}
		r, err := equatedOperand(d, right[i], left[i], types[i])
		if err != nil {
			return nil, nil, err
		}
		lo[i], ro[i] = l, r
	}
	return lo, ro, nil
}

// columnList is the columns, each qualified by column, comma-separated.
func columnList(column func(string) string, columns []string) string {
	out := make([]string, len(columns))
	for i, c := range columns {
		out[i] = column(c)
	}
	joined := strings.Join(out, ", ")
	return joined
}

// relationPairs is the alias a delete reads the pair table's rows by. Every
// table a relation's statement reads is a FROM item under an alias of its
// own, so no table's name, which may be any of these aliases, is a name
// the statement refers to.
const relationPairs = "pairs__"

// delete removes the owners' pairs, the tenant's when the pair table holds
// one: those whose target is among the values (keep false, a remove), or
// those whose target is not (keep true, a replace; with no values, every
// pair). Through a target table the values name target rows, which the
// pairs are held to (joinedTargets). Each column is qualified by the pair
// table's alias: SQLite reads an unqualified quoted name that matches no
// column as a string, which would turn a misspelt target column's NOT IN
// into every pair.
//
//	DELETE FROM j AS pairs__ WHERE <pairs__.source in owners> [AND pairs__.tenant = t] AND <pairs__.target [not] in values>
func (r relationRenderer) delete(keep bool) (RenderedRelationStatement, error) {
	rel := r.rel
	s := &statement{d: r.d}
	pairs := r.d.QuoteIdent(relationPairs)
	column := func(name string) string {
		column := pairs + "." + r.d.QuoteIdent(name)
		return column
	}
	var sb strings.Builder
	owners, err := s.in(rel.JoinTable, relationPairs, rel.SourceColumns, rel.SourceTypes, r.owners, true)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	sb.WriteString("DELETE FROM " + r.d.QuoteIdent(rel.JoinTable) + " AS " + pairs + " WHERE " + owners)
	if r.hasTenant {
		tenant, err := s.tenant(r.opts.TenantValue)
		if err != nil {
			return RenderedRelationStatement{}, err
		}
		sb.WriteString(" AND " + column(rel.TenantColumn) + " = " + tenant)
	}
	if rel.TargetTable != "" {
		joined, err := r.joinedTargets(s, column, keep)
		if err != nil {
			return RenderedRelationStatement{}, err
		}
		sb.WriteString(" AND " + joined)
	} else if !keep || len(r.values) > 0 {
		targets, err := s.in(rel.JoinTable, relationPairs, rel.TargetColumns, rel.TargetTypes, r.values, !keep)
		if err != nil {
			return RenderedRelationStatement{}, err
		}
		sb.WriteString(" AND " + targets)
	}
	renderedRelationStatement := RenderedRelationStatement{SQL: sb.String(), Args: s.args}
	return renderedRelationStatement, nil
}

// joinedTargets holds a pair, its columns read by column, to a visible
// target row it joins, as a read joins them (the target's key equal to the
// pair's, compared as the target's key column compares them, the two read
// as a statement equating them reads them, equatedRows): a row whose
// key is among the values for a remove (keep false), one whose key is not
// for a replace (keep true), any row for a replace of no values. The values
// compare with the target's key, as the insert's do, so a remove or a
// replace reaches the pairs an add of the same values writes, and every
// pair a read reads as that row, whatever the pair table's own column
// compares: "ABC" removes the pair of the row "abc" under a case-insensitive
// key, which the pair table's text column holds as "abc". A pair whose
// target row is missing or hidden stays.
//
//	EXISTS (SELECT 1 FROM target target__ WHERE <target__.key = pair> <visible> [AND <target__.key [NOT] IN values>])
func (r relationRenderer) joinedTargets(s *statement, column func(string) string, keep bool) (string, error) {
	rel := r.rel
	target := func(name string) string {
		target := r.qualified(relationTarget, name)
		return target
	}
	targetKeys := keyColumns(rel.TargetTable, target, rel.TargetKeys)
	paired := keyColumns(rel.JoinTable, column, rel.TargetColumns)
	keys, pair, err := equatedRows(r.d, targetKeys, paired, rel.TargetTypes)
	if err != nil {
		return "", err
	}
	joins := make([]string, len(keys))
	for i := range keys {
		joins[i] = keys[i] + " = " + pair[i]
	}
	visible, err := r.opts.TargetVisible(relationTarget, s.bind)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	sb.WriteString("EXISTS (SELECT 1 FROM " + r.d.QuoteIdent(rel.TargetTable) + " " + relationTarget + " WHERE " + strings.Join(joins, " AND ") + visible)
	if !keep || len(r.values) > 0 {
		named, err := s.in(rel.TargetTable, relationTarget, rel.TargetKeys, rel.TargetTypes, r.values, !keep)
		if err != nil {
			return "", err
		}
		sb.WriteString(" AND " + named)
	}
	sb.WriteByte(')')
	joinedTargets := sb.String()
	return joinedTargets, nil
}

// relationOwner is the alias the guarded insert reads owner rows by.
const relationOwner = "owner__"

// insert pairs every owner with every value, ON CONFLICT DO NOTHING (each
// pair needs a unique key). Through a target table the pairs are selected
// from the owner rows and the visible target rows:
//
//	INSERT INTO j (source, target [, tenant])
//	SELECT owner__.key, target__.key [, owner__.tenant | target__.tenant]
//	FROM owners owner__, targets target__
//	WHERE <owner__.key in owners> [AND owner__.tenant = t] AND <target__.key in values> <visible>
//
// so every key is compared with a column and binds as its type. Without one,
// the owners and values are rows of their own (sqlwrite.Dialect.RelationRows).
func (r relationRenderer) insert() (RenderedRelationStatement, error) {
	rel := r.rel
	s := &statement{d: r.d}
	q := r.d.QuoteIdent
	if rel.TargetTable == "" {
		rows, err := r.d.RelationRows(rel, r.owners, r.values, r.pairTenant(), s.bind)
		if err != nil {
			return RenderedRelationStatement{}, err
		}
		st, err := r.insertRows(s, rows)
		return st, err
	}

	owner := func(name string) string {
		owner := r.qualified(relationOwner, name)
		return owner
	}
	target := func(name string) string {
		target := r.qualified(relationTarget, name)
		return target
	}
	pair := newPair{sources: keyColumns(r.opts.Owner.Table, owner, r.opts.Owner.Key), targets: keyColumns(rel.TargetTable, target, rel.TargetKeys)}
	if r.hasTenant {
		tenant, err := r.joinedTenant(owner, target)
		if err != nil {
			return RenderedRelationStatement{}, err
		}
		pair.tenant = tenant
	}
	var sb strings.Builder
	sb.WriteString(r.insertHead(pair))
	sb.WriteString(" FROM " + q(r.opts.Owner.Table) + " " + relationOwner + ", " + q(rel.TargetTable) + " " + relationTarget)
	owners, err := s.in(r.opts.Owner.Table, relationOwner, r.opts.Owner.Key, rel.SourceTypes, r.owners, true)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	sb.WriteString(" WHERE " + owners)
	if r.hasTenant && r.opts.Owner.Tenant != "" {
		tenant, err := s.tenant(r.opts.TenantValue)
		if err != nil {
			return RenderedRelationStatement{}, err
		}
		sb.WriteString(" AND " + owner(r.opts.Owner.Tenant) + " = " + tenant)
	}
	targets, err := s.in(rel.TargetTable, relationTarget, rel.TargetKeys, rel.TargetTypes, r.values, true)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	sb.WriteString(" AND " + targets)
	visible, err := r.opts.TargetVisible(relationTarget, s.bind)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	sb.WriteString(visible)
	held, err := r.held(pair)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	if held != "" {
		sb.WriteString(" AND NOT " + held)
	}
	sb.WriteString(" ON CONFLICT DO NOTHING")
	renderedRelationStatement := RenderedRelationStatement{SQL: sb.String(), Args: s.args}
	return renderedRelationStatement, nil
}

// pairTenant is the tenant an insert without a target table writes every
// pair for, nil when the pair table holds none.
func (r relationRenderer) pairTenant() *core.PairTenant {
	if !r.hasTenant {
		return nil
	}
	tenant := &core.PairTenant{Value: r.opts.TenantValue}
	return tenant
}

// insertRows is the insert of the pairs rows renders, which no table
// holds: the pairs the pair table holds under another spelling left out
// (held), and, where the pair table holds the tenant in the owner's key,
// those of an owner of another tenant, ON CONFLICT DO NOTHING.
func (r relationRenderer) insertRows(s *statement, rows core.PairRows) (RenderedRelationStatement, error) {
	pair := newPair{sources: unheldKeys(rows.Sources), targets: unheldKeys(rows.Targets), tenant: rows.Tenant}
	var sb strings.Builder
	sb.WriteString(r.insertHead(pair) + rows.From)
	where := slices.Clip(rows.Where)
	shared := slices.Index(r.rel.SourceColumns, r.rel.TenantColumn)
	if r.hasTenant && shared >= 0 {
		where = append(where, rows.Sources[shared]+" = "+rows.Tenant)
	}
	held, err := r.held(pair)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	if held != "" {
		where = append(where, "NOT "+held)
	}
	if len(where) > 0 {
		sb.WriteString(" WHERE " + strings.Join(where, " AND "))
	}
	sb.WriteString(" ON CONFLICT DO NOTHING")
	renderedRelationStatement := RenderedRelationStatement{SQL: sb.String(), Args: s.args}
	return renderedRelationStatement, nil
}

// insertPairs is insert for pairs, each an owner's key followed by one of
// its targets' (RenderRelationPairs). Without a target table the pairs are
// the rows the dialect renders for them (sqlwrite.Dialect.RelationPairRows);
// through one they are joined with the owner rows and the visible target
// rows, whose keys the pairs are written with.
func (r relationRenderer) insertPairs(pairs []core.Key) (RenderedRelationStatement, error) {
	rel := r.rel
	s := &statement{d: r.d}
	q := r.d.QuoteIdent
	if rel.TargetTable == "" {
		rows, err := r.d.RelationPairRows(rel, pairs, r.pairTenant(), s.bind)
		if err != nil {
			return RenderedRelationStatement{}, err
		}
		st, err := r.insertRows(s, rows)
		return st, err
	}
	rows, err := r.d.RelationPairRows(rel, pairs, nil, s.bind)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	owner := func(name string) string {
		owner := r.qualified(relationOwner, name)
		return owner
	}
	target := func(name string) string {
		target := r.qualified(relationTarget, name)
		return target
	}
	ownerKeys := keyColumns(r.opts.Owner.Table, owner, r.opts.Owner.Key)
	targetKeys := keyColumns(rel.TargetTable, target, rel.TargetKeys)
	pair := newPair{sources: ownerKeys, targets: targetKeys}
	if r.hasTenant {
		pair.tenant, err = r.joinedTenant(owner, target)
		if err != nil {
			return RenderedRelationStatement{}, err
		}
	}
	var sb strings.Builder
	sb.WriteString(r.insertHead(pair))
	sb.WriteString(rows.From + ", " + q(r.opts.Owner.Table) + " " + relationOwner + ", " + q(rel.TargetTable) + " " + relationTarget)
	conds := slices.Clip(rows.Where)
	pairSources := pairedColumns(rel.JoinTable, rel.SourceColumns, rows.Sources)
	ownerJoin, err := equalities(r.d, ownerKeys, pairSources, rel.SourceTypes)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	conds = append(conds, ownerJoin...)
	if r.hasTenant && r.opts.Owner.Tenant != "" {
		var tenant string
		tenant, err = s.tenant(r.opts.TenantValue)
		if err != nil {
			return RenderedRelationStatement{}, err
		}
		conds = append(conds, owner(r.opts.Owner.Tenant)+" = "+tenant)
	}
	pairTargets := pairedColumns(rel.JoinTable, rel.TargetColumns, rows.Targets)
	targetJoin, err := equalities(r.d, targetKeys, pairTargets, rel.TargetTypes)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	conds = append(conds, targetJoin...)
	sb.WriteString(" WHERE " + strings.Join(conds, " AND "))
	visible, err := r.opts.TargetVisible(relationTarget, s.bind)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	sb.WriteString(visible)
	held, err := r.held(pair)
	if err != nil {
		return RenderedRelationStatement{}, err
	}
	if held != "" {
		sb.WriteString(" AND NOT " + held)
	}
	sb.WriteString(" ON CONFLICT DO NOTHING")
	renderedRelationStatement := RenderedRelationStatement{SQL: sb.String(), Args: s.args}
	return renderedRelationStatement, nil
}

// joinedTenant is what an insert through a target table writes a pair's
// tenant column from: the owner row's tenant, or the target row's when
// the owners hold none.
func (r relationRenderer) joinedTenant(owner, target func(string) string) (string, error) {
	rel := r.rel
	switch {
	case r.opts.Owner.Tenant != "":
		tenant := owner(r.opts.Owner.Tenant)
		return tenant, nil
	case rel.TargetTenant != "":
		tenant := target(rel.TargetTenant)
		return tenant, nil
	}
	err := fmt.Errorf("relation junction %s is tenant-scoped, but neither its owners nor its targets hold a tenant", rel.JoinTable)
	return "", err
}

// pairedColumns are exprs, the expressions a pair's rows read columns of
// table by, as key columns of table.
func pairedColumns(table string, columns, exprs []string) []core.KeyColumn {
	keys := make([]core.KeyColumn, len(columns))
	for i, c := range columns {
		keys[i] = core.KeyColumn{Table: table, Column: c, Expr: exprs[i]}
	}
	return keys
}

// equalities equate key columns left and right, typed by types, position
// by position, as a statement equating them compares them (equatedRows).
func equalities(d sqlwrite.Dialect, left, right []core.KeyColumn, types []core.TypeInfo) ([]string, error) {
	l, rr, err := equatedRows(d, left, right, types)
	if err != nil {
		return nil, err
	}
	conds := make([]string, len(l))
	for i := range l {
		conds[i] = l[i] + " = " + rr[i]
	}
	return conds, nil
}

// newPair is what an insert's select list writes a pair's columns from:
// the owner's and target's key columns, or the values RelationRows reads
// back, which no column holds.
type newPair struct {
	sources, targets []core.KeyColumn
	tenant           string
}

// unheldKeys are exprs as key columns no table holds.
func unheldKeys(exprs []string) []core.KeyColumn {
	keys := make([]core.KeyColumn, len(exprs))
	for i, e := range exprs {
		keys[i] = core.KeyColumn{Expr: e}
	}
	return keys
}

// insertHead is an insert of pair up to its select list: the pair table's
// source and target columns, then its tenant column when the pair has one,
// each written from pair's and once: a column that holds two parts of a
// pair holds the tenant in both (core.RelationSchema.CheckPairs).
//
//	INSERT INTO j (source, target [, tenant]) SELECT …
func (r relationRenderer) insertHead(pair newPair) string {
	var columns, values []string
	write := func(column, value string) {
		if slices.Contains(columns, column) {
			return
		}
		columns = append(columns, column)
		values = append(values, value)
	}
	for i, k := range pair.sources {
		write(r.rel.SourceColumns[i], k.Expr)
	}
	for i, k := range pair.targets {
		write(r.rel.TargetColumns[i], k.Expr)
	}
	if r.hasTenant {
		write(r.rel.TenantColumn, pair.tenant)
	}
	head := "INSERT INTO " + r.d.QuoteIdent(r.rel.JoinTable) + " (" + columnList(r.d.QuoteIdent, columns) + ") SELECT " + strings.Join(values, ", ")
	return head
}

// held is the condition that the pair table holds pair's keys under
// another spelling, its columns compared with the pair's as a statement
// equating them compares them (equatedOperand): a decimal stored as "1.50"
// in a text column is the key 1.5, which the table's unique key, comparing
// what is stored, would take as a second pair. Empty when every column
// compares as it is stored (filter.Dialect.KeyOperand), where ON CONFLICT
// alone keeps a pair once.
func (r relationRenderer) held(pair newPair) (string, error) {
	rel := r.rel
	const alias = "held__"
	column := func(name string) string {
		column := r.qualified(alias, name)
		return column
	}
	var conds []string
	spelled := false
	compare := func(columns []string, keys []core.KeyColumn, types []core.TypeInfo) error {
		for i, stored := range keyColumns(rel.JoinTable, column, columns) {
			operand := r.d.KeyOperand(stored.Expr, types[i])
			if operand != stored.Expr {
				spelled = true
			}
			l, err := equatedOperand(r.d, stored, keys[i], types[i])
			if err != nil {
				return err
			}
			k, err := equatedOperand(r.d, keys[i], stored, types[i])
			if err != nil {
				return err
			}
			conds = append(conds, l+" = "+k)
		}
		return nil
	}
	err := compare(rel.SourceColumns, pair.sources, rel.SourceTypes)
	if err != nil {
		return "", err
	}
	err = compare(rel.TargetColumns, pair.targets, rel.TargetTypes)
	if err != nil {
		return "", err
	}
	if !spelled {
		return "", nil
	}
	if r.hasTenant {
		conds = append(conds, column(rel.TenantColumn)+" = "+pair.tenant)
	}
	held := "EXISTS (SELECT 1 FROM " + r.d.QuoteIdent(rel.JoinTable) + " " + r.d.QuoteIdent(alias) + " WHERE " + strings.Join(conds, " AND ") + ")"
	return held, nil
}

// qualified is column of alias, a FROM item of the statement, both quoted.
func (r relationRenderer) qualified(alias, column string) string {
	qualified := r.d.QuoteIdent(alias) + "." + r.d.QuoteIdent(column)
	return qualified
}
