package filter

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ashtonian/pkg/parse/core"
)

// DefaultMaxIncludePerRelation caps the target rows an include query
// returns per owner, so an entity with thousands of related rows cannot
// turn one page into an unbounded read. [WithMaxIncludePerRelation]
// overrides it per call.
const DefaultMaxIncludePerRelation = 100

// MaxIncludes is how many relations one list may include and expand
// together, a relation both included and expanded counted once.
const MaxIncludes = 3

// IncludeQuery is a single batched read of related IDs: one SQL statement
// that returns (owner_pk, target_id) rows for every owner in ownerPKs, at
// most Limit+1 per owner so Scan can tell a cut list from a complete one.
type IncludeQuery struct {
	// Field is the include-path name on the wire (e.g. "tags").
	Field string
	// Schema points to the relation descriptor used to render SQL.
	Schema *core.RelationSchema
	// SQL is the parameterized SELECT.
	SQL string
	// Args are the bound values: owner PKs first, then the scope's.
	Args []any
	// Limit is the per-owner cap: an owner with more related rows gets the
	// first Limit and is reported truncated.
	Limit int
}

// IncludeRows is an include's result: the related IDs grouped by owner key,
// and the owners whose IDs were cut at the limit. Every key is its text
// (core.KeyText): a one-column key's value, a longer key the JSON array of
// its values' texts.
type IncludeRows struct {
	IDs       map[string][]string
	Truncated []string
}

// SetInclude replaces a field's related IDs and truncated owners. Empty
// projections are omitted. The page retains the supplied maps and slices.
func (p *Page[T]) SetInclude(field string, rows IncludeRows) {
	if len(rows.IDs) > 0 {
		if p.Relations == nil {
			p.Relations = map[string]map[string][]string{}
		}
		p.Relations[field] = rows.IDs
	} else {
		delete(p.Relations, field)
	}
	if len(rows.Truncated) > 0 {
		if p.Truncated == nil {
			p.Truncated = map[string][]string{}
		}
		p.Truncated[field] = rows.Truncated
	} else {
		delete(p.Truncated, field)
	}
}

// SetExpanded replaces a field's expanded rows, by key text; no rows are
// omitted. The page retains the supplied map.
func (p *Page[T]) SetExpanded(field string, rows map[string]any) {
	if len(rows) == 0 {
		delete(p.Expanded, field)
		return
	}
	if p.Expanded == nil {
		p.Expanded = map[string]map[string]any{}
	}
	p.Expanded[field] = rows
}

// IncludeQueryOption configures BuildIncludeQuery and ResolveInclude.
type IncludeQueryOption func(*includeQueryConfig)

type includeQueryConfig struct {
	scope   relationScope
	related relatedPolicies
	// owner is the owner's schema, whose table the read joins when the
	// relation follows the owner row's tenant (WithIncludeOwner).
	owner       *ResourceSchema
	maxPerOwner int
}

// WithIncludeRelationScope scopes the related rows the include reads
// (RelationScope). A RowTenant is a column of the owner's table, which the
// read joins on the relation's owner key: it needs WithIncludeOwner.
// ResolveInclude refuses a RowTenant: resolve each tenant's owners with
// its Tenant.
func WithIncludeRelationScope(s RelationScope) IncludeQueryOption {
	return func(c *includeQueryConfig) { c.scope, c.related = s.tenancy(), s.policies() }
}

// WithIncludeOwner names the owner's schema, whose table a RowTenant reads
// (WithIncludeRelationScope).
func WithIncludeOwner(owner *ResourceSchema) IncludeQueryOption {
	return func(c *includeQueryConfig) { c.owner = owner }
}

// WithMaxIncludePerRelation overrides DefaultMaxIncludePerRelation for
// this call; n <= 0 keeps the default. The cap must leave room for one
// extra row that detects truncation.
func WithMaxIncludePerRelation(n int) IncludeQueryOption {
	return func(c *includeQueryConfig) { c.maxPerOwner = n }
}

// BuildIncludeQuery emits the batched read of one relation field's related
// IDs across the supplied owner keys, the lowest target IDs first, at
// most the per-owner cap plus one (IncludeQuery.Scan cuts and reports it).
// Text keys use code-point order; numeric and UUID keys use native order.
// Both IDs come back as text in the database's canonical spelling, the
// form items carry, whatever the column type and driver (a native UUID
// scanned into any is a byte array):
//
//	SELECT CAST(owner_pk AS TEXT), CAST(target_id AS TEXT) FROM (
//	  SELECT owner_pk, target_id,
//	         ROW_NUMBER() OVER (PARTITION BY owner_pk ORDER BY target_id) AS include_rank
//	  FROM (SELECT DISTINCT j.<source> AS owner_pk, j.<target> AS target_id FROM <junction> j
//	        [JOIN <target> t ON t.<key> = j.<target>]
//	        WHERE j.<source> IN ($1, $2, ...) [AND <scope>]) pairs__) include__
//	WHERE include_rank <= <cap+1> ORDER BY include__.owner_pk, include__.target_id
//
// A key of several columns projects a column per key column (owner_pk,
// owner_pk_1, …; target_id, target_id_1, …), ranks and orders by all of
// them, binds the owner keys as one row-value set and comes back as its
// text (core.KeyText), so Scan reads every include alike.
//
// Pairs are distinct before they are ranked: a junction holding two rows
// for one pair (two typed edges between the same rows) names the target
// once and spends one place of the cap. The cap applies in the database:
// truncating after the scan would still transfer every junction row. A
// declared relation reads only visible related rows: a
// has-many's live children in the tenant, a many-to-many's pairs whose
// target is live and in the tenant — or, for a policy-scoped relation,
// admitted by its target policy (ErrRelatedPolicyRequired without it).
func BuildIncludeQuery(field *FieldSchema, dialect Dialect, ownerKeys []core.Key, opts ...IncludeQueryOption) (IncludeQuery, error) {
	cfg, err := includeConfig(field, opts...)
	if err != nil {
		return IncludeQuery{}, fmt.Errorf("BuildIncludeQuery: %w", err)
	}
	rel := field.Relation
	if len(ownerKeys) == 0 {
		return IncludeQuery{Field: field.ExternalName, Schema: rel, Limit: cfg.maxPerOwner}, nil
	}

	s := &buildState{args: make([]any, 0, len(ownerKeys)+2)}
	pairs, err := rankPairs(field, dialect, ownerKeys, cfg, s, false)
	if err != nil {
		return IncludeQuery{}, fmt.Errorf("BuildIncludeQuery: field %q: %w", field.ExternalName, err)
	}
	var b strings.Builder
	b.WriteString("SELECT " + includeText(dialect, pairs.owners) + ", " + includeText(dialect, pairs.targets) + " FROM (")
	b.WriteString(pairs.sql)
	b.WriteString(") include__ WHERE include_rank <= ")
	b.WriteString(strconv.Itoa(cfg.maxPerOwner + 1))
	b.WriteString(" ORDER BY include__." + strings.Join(slices.Concat(pairs.owners, pairs.orders), ", include__."))

	q := IncludeQuery{
		Field:  field.ExternalName,
		Schema: rel,
		SQL:    b.String(),
		Args:   s.args,
		Limit:  cfg.maxPerOwner,
	}
	return q, nil
}

// ExpandQuery is the read of an expansion of a relation (BuildExpandQuery):
// one statement whose rows are the related keys an include of the relation
// keeps for the owners, each with the related row it names, read from
// Table.
type ExpandQuery struct {
	// Field is the relation field's name on the wire.
	Field string
	// Table is the related rows' table, which the statement reads
	// unaliased: a has-many's join table, a many-to-many's target table.
	Table string
	// Args are the bound values: owner keys first, then the scope's.
	Args []any
	// Limit is the per-owner cap: an owner with more related rows gets the
	// first Limit and is reported truncated.
	Limit int
	// pairs is the select list of each row's pair, and from the rest of
	// the statement; both empty for no owners.
	pairs, from string
}

// SQL is q's statement reading projection, terms over q.Table, after each
// row's pair (ExpandPairs.Scan); empty for no owners, which need none.
func (q ExpandQuery) SQL(projection string) string {
	if q.from == "" {
		return ""
	}
	return "SELECT " + q.pairs + ", " + projection + q.from
}

// Pairs gathers the pairs of q's rows as a scan of its related rows reads
// them (ExpandPairs.Scan).
func (q ExpandQuery) Pairs() *ExpandPairs {
	p := &ExpandPairs{limit: q.Limit, ranked: map[string][]rankedKey{}}
	return p
}

// BuildExpandQuery emits the read of field's expansion for ownerKeys: the
// pairs an include of field under the same options keeps (BuildIncludeQuery),
// ranked once and joined to the related rows they name by key, compared as
// a relation join compares it, with the one more pair an include reads to
// tell a cut list:
//
//	SELECT CAST(include__.owner_pk AS TEXT), CAST(include__.target_id AS TEXT), include__.include_rank, <projection>
//	FROM (SELECT owner_pk, target_id, ROW_NUMBER() OVER (PARTITION BY owner_pk ORDER BY <key order>) AS include_rank
//	      FROM (<the include's distinct pairs>) pairs__) include__
//	JOIN <target> ON <target>.<key> = include__.target_id
//	WHERE include__.include_rank <= <cap+1>
//
// A key of several columns joins on each column and comes back as its text
// (core.KeyText). The rows come in no order: each carries its pair's rank,
// which ExpandPairs orders by. They are at most the owners times one past
// the cap, each pair joining the one row its key names. A relation that
// pairs keys alone, with no target table, has no rows to read.
func BuildExpandQuery(field *FieldSchema, dialect Dialect, ownerKeys []core.Key, opts ...IncludeQueryOption) (ExpandQuery, error) {
	cfg, err := includeConfig(field, opts...)
	if err != nil {
		return ExpandQuery{}, fmt.Errorf("BuildExpandQuery: %w", err)
	}
	rel := field.Relation
	table, keys := rel.JoinTable, rel.TargetColumns
	switch {
	case rel.TargetTable != "":
		table, keys = rel.TargetTable, rel.TargetKeys
	case rel.Kind == core.ManyToMany || rel.Kind == "":
		return ExpandQuery{}, fmt.Errorf("BuildExpandQuery: field %q pairs keys alone, through %s: it names no target table to read rows of", field.ExternalName, rel.JoinTable)
	}
	q := ExpandQuery{Field: field.ExternalName, Table: table, Limit: cfg.maxPerOwner}
	if len(ownerKeys) == 0 {
		return q, nil
	}
	s := &buildState{args: make([]any, 0, len(ownerKeys)+2)}
	pairs, err := rankPairs(field, dialect, ownerKeys, cfg, s, true)
	if err != nil {
		return ExpandQuery{}, fmt.Errorf("BuildExpandQuery: field %q: %w", field.ExternalName, err)
	}
	on := make([]string, len(keys))
	for i, c := range keys {
		// The pair's projection of the junction's column is its operand
		// already (rankPairs); the row's key column is read against it.
		t := rel.TargetTypes[i]
		row := core.KeyColumn{Table: table, Column: c, Expr: qualified(dialect, table, c)}
		pair := core.KeyColumn{Table: rel.JoinTable, Column: rel.TargetColumns[i], Expr: "include__." + pairs.targets[i]}
		var read, paired string
		read, err = dialect.EquatedKey(row, pair, t)
		if err != nil {
			return ExpandQuery{}, fmt.Errorf("BuildExpandQuery: field %q: %w", field.ExternalName, err)
		}
		paired, err = dialect.EquatedKey(pair, row, t)
		if err != nil {
			return ExpandQuery{}, fmt.Errorf("BuildExpandQuery: field %q: %w", field.ExternalName, err)
		}
		related := keyOperand(dialect, keyField(c, read, t))
		on[i] = related + " = " + paired
	}
	q.Args = s.args
	q.pairs = includeText(dialect, pairs.owners) + ", " + includeText(dialect, pairs.texts) + ", include__.include_rank"
	q.from = " FROM (" + pairs.sql + ") include__ JOIN " + dialect.QuoteIdent(table) + " ON " + strings.Join(on, " AND ") +
		" WHERE include__.include_rank <= " + strconv.Itoa(cfg.maxPerOwner+1)
	return q, nil
}

// ExpandPairs are the pairs an expansion's rows lead with (ExpandQuery.SQL),
// gathered as a scan of the rows reads them, and the include they name
// (Include).
type ExpandPairs struct {
	limit  int
	ranked map[string][]rankedKey
	// owner, target and rank are the current row's pair, and dest the
	// destinations of its scan, held across rows.
	owner, target any
	rank          int64
	dest          []any
}

// rankedKey is a related key of an owner and its rank among the owner's
// keys.
type rankedKey struct {
	rank int64
	key  string
}

// Scan scans the current row of rows, a row of the expansion's statement:
// its pair into p, the related row's columns into dest.
func (p *ExpandPairs) Scan(rows Rows, dest ...any) error {
	p.dest = append(append(p.dest[:0], &p.owner, &p.target, &p.rank), dest...)
	err := rows.Scan(p.dest...)
	if err != nil {
		return err
	}
	owner := core.KeyText(core.Key{p.owner})
	p.ranked[owner] = append(p.ranked[owner], rankedKey{rank: p.rank, key: core.KeyText(core.Key{p.target})})
	return nil
}

// Include is the include the scanned pairs name, as IncludeQuery.Scan reads
// an include: each owner's related keys in rank order, at most the limit,
// the owners with a key ranked past it truncated, in key order. The row
// read for a key past the cap is no owner's unless another owner keeps it.
func (p *ExpandPairs) Include() IncludeRows {
	out := IncludeRows{IDs: make(map[string][]string, len(p.ranked))}
	for owner, keys := range p.ranked {
		slices.SortFunc(keys, func(a, b rankedKey) int { return cmp.Compare(a.rank, b.rank) })
		kept := make([]string, 0, min(len(keys), p.limit))
		for _, k := range keys {
			if k.rank > int64(p.limit) {
				out.Truncated = append(out.Truncated, owner)
				break
			}
			kept = append(kept, k.key)
		}
		out.IDs[owner] = kept
	}
	slices.Sort(out.Truncated)
	return out
}

// rankedPairs is the include__ subquery an include and an expansion read:
// each owner's distinct pairs with the relation's visible related keys,
// ranked per owner in key order as include_rank, under the aliases owners
// and targets, ordered by orders and named, as an include names them, by
// texts.
type rankedPairs struct {
	sql                            string
	owners, targets, orders, texts []string
}

// rankPairs builds the ranked pairs of field for ownerKeys, binding
// through s. Each related key column is projected as an include names it
// (includeKey, by code point for a string), or, for operands, as a
// relation join compares it (keyOperand) beside, where its text is not the
// operand's, the text an include names it by; either way it ranks as an
// include ranks it, by a column of its own where its projection does not
// order as the key does (KeyOrder).
func rankPairs(field *FieldSchema, dialect Dialect, ownerKeys []core.Key, cfg *includeQueryConfig, s *buildState, operands bool) (rankedPairs, error) {
	rel := field.Relation
	bind := s.binder(dialect)
	owners, targets := includeColumns("owner_pk", len(rel.SourceColumns)), includeColumns("target_id", len(rel.TargetColumns))
	selected := make([]string, 0, len(owners)+2*len(targets))
	for i, c := range rel.SourceColumns {
		selected = append(selected, includeKey(dialect, qualified(dialect, junctionAlias, c), rel.SourceTypes[i])+" AS "+owners[i])
	}
	// A target whose text does not order as its value orders by a column
	// of its own (KeyOrder), so the cap keeps the keys ResolveInclude keeps.
	orders := slices.Clone(targets)
	texts := slices.Clone(targets)
	passed := slices.Clone(targets)
	for i, c := range rel.TargetColumns {
		column, t := qualified(dialect, junctionAlias, c), rel.TargetTypes[i]
		value := includeKey(dialect, column, t)
		if t.Type == core.FieldTypeString {
			// The projection's collation governs DISTINCT, ranking and output
			// order, including keys stored under a different column collation.
			value = dialect.CodePointOrder(value)
		}
		order := value
		if !storedCanonical(t) {
			order = KeyOrder(dialect, column, t)
		}
		named := value
		if operands {
			value = keyOperand(dialect, keyField(c, column, t))
		}
		selected = append(selected, value+" AS "+targets[i])
		if order != value {
			orders[i] = targets[i] + "_o"
			passed = append(passed, orders[i])
			selected = append(selected, order+" AS "+orders[i])
		}
		// A string, UUID or integer operand casts to the text an include
		// names it by; any other type's text is its own expression.
		if !storedCanonical(t) && named != value {
			texts[i] = targets[i] + "_t"
			passed = append(passed, texts[i])
			selected = append(selected, named+" AS "+texts[i])
		}
	}
	ownerList := strings.Join(owners, ", ")

	var b strings.Builder
	b.WriteString("SELECT " + ownerList + ", " + strings.Join(passed, ", ") + ", ROW_NUMBER() OVER (PARTITION BY " + ownerList + " ORDER BY " + strings.Join(orders, ", ") + ") AS include_rank FROM (")
	b.WriteString("SELECT DISTINCT " + strings.Join(selected, ", ") + " FROM " + dialect.QuoteIdent(rel.JoinTable) + " " + junctionAlias)
	joined, err := relatedJoin(dialect, rel, junctionAlias, targetAlias)
	if err != nil {
		return rankedPairs{}, err
	}
	b.WriteString(joined)
	scope := cfg.scope
	if scope.row.column != "" {
		owner := keyColumnsOn{cfg.owner.Name, includeOwnerAlias, rel.OwnerColumns()}
		var on string
		on, err = correlation(dialect, owner, keyColumnsOn{rel.JoinTable, junctionAlias, rel.SourceColumns}, rel.SourceTypes)
		if err != nil {
			return rankedPairs{}, err
		}
		b.WriteString(" JOIN " + dialect.QuoteIdent(cfg.owner.Name) + " " + includeOwnerAlias + " ON " + on)
		scope = scope.over(dialect, cfg.owner)
		scope.row.expr = qualified(dialect, includeOwnerAlias, scope.row.column)
	}
	in, err := includeOwners(field, dialect, ownerKeys, bind)
	if err != nil {
		return rankedPairs{}, err
	}
	b.WriteString(" WHERE " + in)
	relScope, err := relatedScope(field, dialect, scope, cfg.related, s, bind, junctionAlias, targetAlias)
	if err != nil {
		return rankedPairs{}, err
	}
	b.WriteString(relScope)
	b.WriteString(") pairs__")
	pairs := rankedPairs{sql: b.String(), owners: owners, targets: targets, orders: orders, texts: texts}
	return pairs, nil
}

// includeColumns are the aliases an include projects a key of n columns
// under: name, then name_1, name_2, ….
func includeColumns(name string, n int) []string {
	out := make([]string, n)
	out[0] = name
	for i := 1; i < n; i++ {
		out[i] = name + "_" + strconv.Itoa(i)
	}
	return out
}

// includeKey is a key column of the junction, read as column and typed t,
// as an include projects it: a string, UUID or integer column itself, any
// other type's, a database enum's label among them, its canonical text
// (keyValueText), equal exactly where the values are, so DISTINCT and the
// per-owner partition take equal values as one.
func includeKey(dialect Dialect, column string, t core.TypeInfo) string {
	if storedCanonical(t) {
		return column
	}
	return keyValueText(dialect, column, t)
}

// includeText is the text an include names a key by, its columns being the
// include__ projection's columns: one column's own text, several columns'
// core.KeyText.
func includeText(dialect Dialect, columns []string) string {
	if len(columns) == 1 {
		return "CAST(include__." + columns[0] + " AS TEXT)"
	}
	exprs := make([]string, len(columns))
	for i, c := range columns {
		exprs[i] = "include__." + c
	}
	return dialect.keyText(exprs)
}

// includeOwners is the predicate holding the junction's rows to the owner
// keys, bound as one set typed as the relation's source columns, so the
// statement's text does not vary with the page: the source column `$in`
// the keys for a one-column key, the row value of the source columns in
// them for a longer one (Dialect.KeyIn).
func includeOwners(field *FieldSchema, dialect Dialect, ownerKeys []core.Key, bind func(any) string) (string, error) {
	rel := field.Relation
	if len(rel.SourceColumns) == 1 {
		values := make([]any, len(ownerKeys))
		for i, k := range ownerKeys {
			n, err := core.NormalizeKey(rel.SourceTypes, k)
			if err != nil {
				return "", fmt.Errorf("owner key %d: %w", i, err)
			}
			values[i] = n[0]
		}
		source := keyField(rel.SourceColumns[0], "", rel.SourceTypes[0])
		source.Table, source.Expr = junctionAlias, ""
		// Read through the junction's alias, typed as the junction's column.
		source.stored = ColumnRef{Table: rel.JoinTable, Column: rel.SourceColumns[0]}
		in, err := dialect.Condition(source, OpIn, values, bind)
		if err != nil {
			return "", fmt.Errorf("owner keys: %w", err)
		}
		return in, nil
	}
	in, err := dialect.KeyIn(rel.JoinTable, junctionAlias, rel.SourceColumns, rel.SourceTypes, ownerKeys, true, bind)
	if err != nil {
		return "", fmt.Errorf("owner keys: %w", err)
	}
	return in, nil
}

func includeConfig(field *FieldSchema, opts ...IncludeQueryOption) (*includeQueryConfig, error) {
	if field == nil {
		return nil, fmt.Errorf("field is required")
	}
	if field.Relation == nil {
		return nil, fmt.Errorf("field %q has no relation; only relation fields are includable", field.ExternalName)
	}
	if !field.Includable {
		return nil, fmt.Errorf("field %q is not opted into include via parse:\"include\"", field.ExternalName)
	}
	if field.Relation.Policy && field.Related == nil {
		return nil, unresolvableRelation(field, "is policy-scoped without a target schema to hold its policy")
	}
	err := field.Relation.Check()
	if err != nil {
		return nil, fmt.Errorf("field %q: %w", field.ExternalName, err)
	}
	if len(field.RelatedBy) != len(field.Relation.SourceColumns) {
		return nil, fmt.Errorf("field %q has %d owner correlation fields (FieldSchema.RelatedBy) to type the keys of %d columns", field.ExternalName, len(field.RelatedBy), len(field.Relation.SourceColumns))
	}
	cfg := &includeQueryConfig{}
	for _, opt := range opts {
		opt(cfg)
	}
	cfg.related = cfg.related.at(time.Now().UTC())
	if err := cfg.scope.check(); err != nil {
		return nil, err
	}
	if cfg.scope.row.column != "" && cfg.owner == nil {
		return nil, fmt.Errorf("a row tenant needs the owner's schema (WithIncludeOwner)")
	}
	if cfg.maxPerOwner <= 0 {
		cfg.maxPerOwner = DefaultMaxIncludePerRelation
	}
	if cfg.maxPerOwner == math.MaxInt {
		return nil, fmt.Errorf("include cap %d leaves no room for the truncation sentinel", cfg.maxPerOwner)
	}
	return cfg, nil
}

// relatedScope is the predicate holding a relation's rows to the visible
// ones, appended to a WHERE over its join table (alias join) and, for a
// many-to-many with a target, the joined target (alias target): the join
// table's tenant (bindTenant), and for a declared relation its live,
// tenant- or policy-scoped related rows — the join table itself for a
// has-many, the target for a many-to-many. Policy values bind through s.
func relatedScope(field *FieldSchema, dialect Dialect, scope relationScope, related relatedPolicies, s *buildState, bindTenant func(any) string, join, target string) (string, error) {
	rel := field.Relation
	exprs := targetExprs(field)
	var b strings.Builder
	clause, err := scope.clause(dialect, rel.JoinTable, rel.TenantColumn, join, joinTenantType(field), bindTenant)
	if err != nil {
		return "", err
	}
	b.WriteString(clause)
	if rel.DeletedColumn != "" {
		b.WriteString(" AND " + qualified(dialect, join, rel.DeletedColumn) + " IS NULL")
	}
	visible := join
	if rel.TargetTable != "" {
		visible = target
		tc, scopeErr := targetScope(field, dialect, scope, bindTenant, target)
		if scopeErr != nil {
			return "", scopeErr
		}
		b.WriteString(tc)
	}
	pc, err := policyScope(field, exprs, dialect, scope, related, s, visible, join)
	if err != nil {
		return "", err
	}
	b.WriteString(pc)
	return b.String(), nil
}

// targetExprs are a declared relation's target's computed columns: a
// statement that reads the target compiles its schema.
func targetExprs(field *FieldSchema) columnExprs {
	if field.Related == nil {
		return nil
	}
	return field.Related.ComputedSQL()
}

// targetScope is a many-to-many target's tenant and live-row predicate on
// alias.
func targetScope(field *FieldSchema, dialect Dialect, scope relationScope, bindTenant func(any) string, alias string) (string, error) {
	rel := field.Relation
	var b strings.Builder
	tc, err := scope.clause(dialect, rel.TargetTable, rel.TargetTenant, alias, tenantColumnType(field.Related, rel.TargetTenant), bindTenant)
	if err != nil {
		return "", err
	}
	b.WriteString(tc)
	if rel.TargetDeleted != "" {
		b.WriteString(" AND " + qualified(dialect, alias, rel.TargetDeleted) + " IS NULL")
	}
	return b.String(), nil
}

// policyScope is a policy-scoped relation's target policy on alias, ""
// for any other relation.
func policyScope(field *FieldSchema, exprs columnExprs, dialect Dialect, scope relationScope, related relatedPolicies, s *buildState, alias string, others ...string) (string, error) {
	rel := field.Relation
	if !rel.Policy {
		return "", nil
	}
	if field.Related == nil {
		return "", unresolvableRelation(field, "is policy-scoped without a target schema to hold its policy")
	}
	root, err := related.on(field, nil)
	if err != nil || root == nil {
		return "", err
	}
	root, err = rebaseNode(root, field.Related.Name, alias, exprs, map[*FieldSchema]*FieldSchema{})
	if err != nil {
		return "", err
	}
	pb := &SQLBuilder{schema: &ResourceSchema{Name: alias}, table: targetTable(rel), dialect: dialect, scope: scope, related: related, depth: 1, visible: append(others, alias), exprs: exprs}
	cond, err := pb.buildNode(s, root)
	if err != nil {
		return "", err
	}
	return " AND " + cond, nil
}

// VisibleRelated is the predicate holding a declared many-to-many's target
// rows, under alias, to those a request may relate: in the tenant (or
// admitted by the target's policy) and live. It begins with " AND ", is ""
// when nothing limits the targets, and binds every value with bind — for a
// statement another package numbers, such as a membership patch's guarded
// insert. scope's Tenant, Related and Now are read: the request's tenant,
// the targets' policies and the instant their relative-time tokens resolve
// against (the wall clock when zero).
func VisibleRelated(field *FieldSchema, dialect Dialect, alias string, scope RelationScope, bind func(any) string) (string, error) {
	if field == nil || field.Relation == nil || field.Relation.TargetTable == "" {
		return "", fmt.Errorf("VisibleRelated: field is not a many-to-many with a target")
	}
	exprs := targetExprs(field)
	tenancy := relationScope{tenant: scope.Tenant}
	tc, err := targetScope(field, dialect, tenancy, bind, alias)
	if err != nil {
		return "", err
	}
	now := scope.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	policies := relatedPolicies{byTable: scope.Related, now: now}
	pc, err := policyScope(field, exprs, dialect, tenancy, policies, &buildState{bind: bind}, alias)
	if err != nil {
		return "", err
	}
	return tc + pc, nil
}

// Aliases the relation statements of includes and relation facets read
// the junction table, the related target rows and, for an include scoped
// to each owner row's tenant, the owner rows by.
const (
	junctionAlias     = "j"
	targetAlias       = "target__"
	includeOwnerAlias = "owner__"
)

// relatedJoin is the JOIN of a many-to-many's target onto its pair table
// (alias join), as target; empty for every other relation.
func relatedJoin(d Dialect, rel *core.RelationSchema, join, target string) (string, error) {
	if rel.TargetTable == "" {
		return "", nil
	}
	on, err := correlation(d, keyColumnsOn{rel.TargetTable, target, rel.TargetKeys}, keyColumnsOn{rel.JoinTable, join, rel.TargetColumns}, rel.TargetTypes)
	if err != nil {
		return "", err
	}
	joined := " JOIN " + d.QuoteIdent(rel.TargetTable) + " " + target + " ON " + on
	return joined, nil
}

// Scan reads the (owner_pk, target_id) rows of q, grouped by owner key as
// text: an owner with more than q.Limit IDs keeps the first Limit and is
// listed in Truncated, in key order. Caller owns the iterator's Close.
func (q IncludeQuery) Scan(rows Rows) (IncludeRows, error) {
	out := IncludeRows{IDs: make(map[string][]string)}
	for rows.Next() {
		var ownerPK, targetID any
		if err := rows.Scan(&ownerPK, &targetID); err != nil {
			return IncludeRows{}, fmt.Errorf("scanning include row: %w", err)
		}
		owner := core.KeyText(core.Key{ownerPK})
		if q.Limit > 0 && len(out.IDs[owner]) == q.Limit {
			if !slices.Contains(out.Truncated, owner) {
				out.Truncated = append(out.Truncated, owner)
			}
			continue
		}
		out.IDs[owner] = append(out.IDs[owner], core.KeyText(core.Key{targetID}))
	}
	if err := rows.Err(); err != nil {
		return IncludeRows{}, err
	}
	slices.Sort(out.Truncated)
	return out, nil
}

// ParseIncludes validates a list request's `include` parameter
// (ParamInclude): comma-separated relation fields to project as
// `_relations`, at most MaxIncludes. Each must be an includable relation
// field; duplicates collapse and order is kept.
func ParseIncludes(schema *ResourceSchema, param string) ([]string, error) {
	return ParseIncludeNames(schema, strings.Split(param, ","))
}

// ParseIncludeNames is ParseIncludes over names already split: each is
// trimmed, empty and repeated names are dropped, and the rest must be
// includable relation fields, at most MaxIncludes of them.
func ParseIncludeNames(schema *ResourceSchema, names []string) ([]string, error) {
	var fields []string
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || slices.Contains(fields, name) {
			continue
		}
		f, ok := schema.RequestField(name)
		if !ok {
			return nil, core.NewError(ECodeUnknownField, fmt.Sprintf("include field '%s' does not exist", name), core.WithField(name))
		}
		if f.Relation == nil || !f.Includable {
			return nil, core.NewError(ECodeInvalidRelation, fmt.Sprintf("field '%s' is not an includable relation", name),
				core.WithField(name))
		}
		fields = append(fields, name)
	}
	if len(fields) > MaxIncludes {
		return nil, core.NewError(ECodeInvalidRelation, fmt.Sprintf("a list includes at most %d relations, got %d", MaxIncludes, len(fields)),
			core.WithParameter(ParamInclude))
	}
	return fields, nil
}
