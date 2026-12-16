package filter

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
)

// DefaultMaxIncludePerRelation caps the target rows an include query
// returns per owner, so an entity with thousands of related rows cannot
// turn one page into an unbounded read. [WithMaxIncludePerRelation]
// overrides it per call.
const DefaultMaxIncludePerRelation = 100

// MaxIncludes is how many relations one list may include and expand
// together, a relation both included and expanded counted once.
const MaxIncludes = 3

// ComputedColumnPrefix begins the name of every column an include's or an
// expansion's statement computes beside the rows it reads, and no column
// an expansion reads (ExpandColumn) may begin with it: on PostgreSQL an
// expansion reads its columns in the subquery that computes the pairs',
// where a column of a computed column's name would be two columns of one
// name. BuildExpandQuery refuses such a column, and
// quarry.New a declared column beginning with it, in any case.
const ComputedColumnPrefix = "quarry__"

// IncludeQuery is a single batched read of related IDs: one SQL statement
// that returns (owner, related key) rows for every owner in ownerPKs, at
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

// IncludeQueryOption configures BuildIncludeQuery.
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
func WithIncludeRelationScope(s RelationScope) IncludeQueryOption {
	includeQueryOption := func(c *includeQueryConfig) { c.scope, c.related = s.tenancy(), s.policies() }
	return includeQueryOption
}

// WithIncludeOwner names the owner's schema, whose table a RowTenant reads
// (WithIncludeRelationScope).
func WithIncludeOwner(owner *ResourceSchema) IncludeQueryOption {
	includeQueryOption := func(c *includeQueryConfig) { c.owner = owner }
	return includeQueryOption
}

// WithMaxIncludePerRelation overrides DefaultMaxIncludePerRelation for
// this call; n <= 0 keeps the default. The cap must leave room for one
// extra row that detects truncation.
func WithMaxIncludePerRelation(n int) IncludeQueryOption {
	includeQueryOption := func(c *includeQueryConfig) { c.maxPerOwner = n }
	return includeQueryOption
}

// BuildIncludeQuery emits the batched read of one relation field's related
// IDs across the supplied owner keys: each owner's lowest target IDs, at
// most the per-owner cap plus one (IncludeQuery.Scan cuts and reports it).
// Text keys use code-point order; numeric and UUID keys use native order.
// Both IDs come back as text in the database's canonical spelling, the
// form items carry, whatever the column type and driver (a native UUID
// scanned into any is a byte array). On PostgreSQL:
//
//	SELECT CAST("quarry__owners"."quarry__owner" AS TEXT), CAST(include__.quarry__target AS TEXT)
//	FROM unnest(COALESCE($1, ARRAY[(NULL::<junction>).<source>])) AS "quarry__owners"("quarry__owner")
//	CROSS JOIN LATERAL (
//	  SELECT DISTINCT ON (quarry__target) j.<target> COLLATE pg_c_utf8 AS quarry__target FROM <junction> j
//	  [JOIN <target> target__ ON target__.<key> = j.<target>]
//	  WHERE j.<source> = "quarry__owners"."quarry__owner" [AND <scope>]
//	  ORDER BY quarry__target LIMIT <cap+1>) include__
//	ORDER BY "quarry__owners"."quarry__owner" COLLATE pg_c_utf8, include__.quarry__target
//
// Each owner reads its own pairs, stopping one past the cap, so an owner
// with a million pairs costs what one with the cap does where an index
// on the junction's owner and then related key columns orders them: on
// PostgreSQL a string related key's column in the code-point collation
// (`CREATE INDEX … (<source>, <target> COLLATE pg_c_utf8)`), on SQLite
// BINARY, its default. SQLite, which has no LATERAL, reads each owner's
// first pairs as a correlated list and the junction's rows by them
// (Dialect).
//
// A relation with a target table names each pair by the key of the row it
// joins, which a case-insensitive key lets a pair spell otherwise
// (pairSpelling). On PostgreSQL the owner's pairs are counted and cut in
// the junction's order, as above, and ranked, so the pairs within the cap
// come in their rows' keys' order and the pair past the cap after them:
//
//	SELECT CAST("quarry__owners"."quarry__owner" AS TEXT), CAST(include__.quarry__target AS TEXT)
//	FROM <the owners> CROSS JOIN LATERAL (
//	  SELECT pairs__.*, ROW_NUMBER() OVER (ORDER BY quarry__target_o) AS quarry__rank FROM (
//	    SELECT DISTINCT ON (quarry__target_o) target__.<key> COLLATE pg_c_utf8 AS quarry__target,
//	           j.<target> COLLATE pg_c_utf8 AS quarry__target_o
//	    FROM <junction> j JOIN <target> target__ ON target__.<key> = j.<target>
//	    WHERE j.<source> = "quarry__owners"."quarry__owner" [AND <scope>]
//	    ORDER BY quarry__target_o LIMIT <cap+1>) pairs__) include__
//	ORDER BY "quarry__owners"."quarry__owner" COLLATE pg_c_utf8, include__.quarry__rank > <cap>, include__.quarry__target
//
// SQLite holds each row an owner pairs to one spelling before the cap
// counts it and reads the rows its first pairs name by key, as its
// expansion does, an owner with more ending with a row of no key.
//
// The owner keys bind as one parameter per source column on
// PostgreSQL, each of its column's own type (PostgresDialect.KeyIn), and
// as one JSON parameter on SQLite, so the statement's text does not vary
// with the page; the owners' rows hold their keys alone, and each distinct
// owner is read once and named by its key as bound.
//
// A key of several columns projects a column per key column
// (quarry__target, quarry__target_1, …), orders by all of them and comes
// back as its text (core.KeyText), so Scan reads every include alike. The
// columns the statement computes are named under ComputedColumnPrefix. The
// names it reads its own rows by (j, target__, owner__, include__, …;
// pairAliases) are chosen apart from the relation's tables in any case,
// suffixed where a table takes one (j_1 beside a table named j), so a table
// may take any name; a CTE's begins with ComputedColumnPrefix as well.
//
// Pairs are distinct before they are counted: a junction holding two rows
// for one pair (two typed edges between the same rows) names the target
// once and spends one place of the cap. The cap applies in the database:
// truncating after the scan would still transfer every junction row. A
// declared relation reads only visible related rows: a
// has-many's live children in the tenant, a many-to-many's pairs whose
// target is live and in the tenant — or, for a policy-scoped relation,
// admitted by its target policy (ErrRelatedPolicyRequired without it).
//
// It compiles the read of any relation field: whether a client may name
// the field in its include parameter (Includable) is the request's, which
// ParseIncludeNames holds it to, and a server reads a relation's keys for
// itself whether or not clients may.
func BuildIncludeQuery(field *FieldSchema, dialect Dialect, ownerKeys []core.Key, opts ...IncludeQueryOption) (IncludeQuery, error) {
	cfg, err := includeConfig(field, opts...)
	if err != nil {
		err = fmt.Errorf("BuildIncludeQuery: %w", err)
		return IncludeQuery{}, err
	}
	rel := field.Relation
	if len(ownerKeys) == 0 {
		includeQuery := IncludeQuery{Field: field.ExternalName, Schema: rel, Limit: cfg.maxPerOwner}
		return includeQuery, nil
	}

	s := &buildState{args: make([]any, 0, 2)}
	pairs, err := newOwnerPairs(field, dialect, cfg, s, false)
	if err != nil {
		return IncludeQuery{}, err
	}
	read := &pairRead{pairs: pairs, owners: ownerKeys, limit: cfg.maxPerOwner + 1}
	if rel.TargetTable != "" {
		read.table, read.keys = rel.TargetTable, rel.TargetKeys
	}
	sql, err := dialect.includeSQL(read)
	if err != nil {
		err = fmt.Errorf("BuildIncludeQuery: field %q: %w", field.ExternalName, err)
		return IncludeQuery{}, err
	}
	q := IncludeQuery{
		Field:  field.ExternalName,
		Schema: rel,
		SQL:    sql,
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
	// Table is the related rows' table, which the expansion's columns read
	// them over (ExpandColumn): a has-many's join table, the target table
	// of a relation with one.
	Table string
	// SQL is the parameterized SELECT; empty for no owners, which need none.
	SQL string
	// Args are the bound values: owner keys first, then the scope's.
	Args []any
	// Limit is the per-owner cap: an owner with more related rows gets the
	// first Limit and is reported truncated.
	Limit int
}

// ExpandColumn is a column an expansion reads of each related row: Term
// reads it over the related table under its own name (ExpandQuery.Table),
// as the column itself or as "<expr> AS <Name>", Name being the name it
// reads under. A term may name the table's columns bare, as the target's
// own statements do.
type ExpandColumn struct {
	Name, Term string
}

// Pairs gathers the pairs of q's rows as a scan of its related rows reads
// them (ExpandPairs.Scan).
func (q ExpandQuery) Pairs() *ExpandPairs {
	p := &ExpandPairs{keys: map[string][]string{}, truncated: map[string]bool{}}
	return p
}

// BuildExpandQuery emits the read of field's expansion for ownerKeys, each
// row reading columns of the related row after its pair
// (ExpandPairs.Scan): the pairs an include of field under the same options
// keeps (BuildIncludeQuery), each owner's read as the include reads them,
// with the related rows they name. On PostgreSQL a has-many's pairs are
// rows of the related table itself, which the subquery ranking them reads
// with columns, from the table alone under its own name, so a term's bare
// column names, system columns (xmin) and whole-row reference read the
// table as the target's own statements read it:
//
//	SELECT CAST("quarry__owners"."quarry__owner" AS TEXT), CAST(include__.quarry__target AS TEXT), include__.quarry__more, include__.<name>, …
//	FROM <the include's owners> [JOIN <owner> owner__ ON <the owner's key>] CROSS JOIN LATERAL (
//	  SELECT pairs__.*, ROW_NUMBER() OVER w AS quarry__rank,
//	         (ROW_NUMBER() OVER w = <cap> AND LEAD(1) OVER w IS NOT NULL) AS quarry__more
//	  FROM (SELECT DISTINCT ON (quarry__target_o) <the include's pair columns>, <term>, … FROM <table>
//	        WHERE <the include's correlation and scope> ORDER BY quarry__target_o LIMIT <cap+1>) pairs__
//	  WINDOW w AS (ORDER BY quarry__target_o)) include__
//	WHERE include__.quarry__rank <= <cap>
//	ORDER BY "quarry__owners"."quarry__owner" COLLATE pg_c_utf8, include__.quarry__target_o
//
// A row tenant's owner row (RelationScope.RowTenant) joins the owners there,
// once an owner, outside the subquery reading the terms. A relation with a
// target table — a many-to-many, and a belongs-to, which quarry reads as a
// many-to-many through the owner's own table — reads its columns in that
// subquery too, over the target rows its pairs join to be named and
// scoped, the target under its own name; the junction stands there as a
// subquery passing on its related key columns alone, so a term's bare
// column names the target's. The rows come in their keys' order:
//
//	SELECT … the same, include__.<name>, …
//	FROM <the include's owners> [JOIN <owner> owner__ ON <the owner's key>] CROSS JOIN LATERAL (
//	  SELECT pairs__.*, <the rank and the flag, as above>
//	  FROM (SELECT DISTINCT ON (quarry__target_o) <target>.<key> AS quarry__target,
//	               j.quarry__pair COLLATE pg_c_utf8 AS quarry__target_o, <term>, …
//	        FROM (SELECT j.<pair column> AS quarry__pair FROM <junction> j WHERE <the include's correlation and the junction's scope>) j
//	        JOIN <target> ON <target>.<key> = j.quarry__pair <and the target's scope>
//	        ORDER BY quarry__target_o LIMIT <cap+1>) pairs__
//	  WINDOW w AS (ORDER BY quarry__target_o)) include__
//	WHERE include__.quarry__rank <= <cap>
//	ORDER BY "quarry__owners"."quarry__owner" COLLATE pg_c_utf8, include__.quarry__target COLLATE pg_c_utf8
//
// Two pairs spelling one row's key apart name the row twice, on adjacent
// rows, which ExpandPairs.Scan names once (pairSpelling).
//
// Each related row is read once, with the pair that names it, and the rows
// are at most the owners times the cap: the pair one past the cap only
// flags its owner, its terms computed with it. No column's name may begin
// with ComputedColumnPrefix. SQLite reads each owner's first pairs as a
// correlated list, the related rows by key in it, compared as the
// target's key column compares (its collation), and whether the owner has
// more from the pairs alone (Dialect), and reads columns over the related
// rows beside the owners' computed columns. The rows come in the include's
// order, each owner's together and in key order, each row leading with
// its owner's text, its key's and whether the owner has pairs past the
// cap. A key of several columns joins on each column and comes back as its
// text (core.KeyText). A relation that pairs keys alone, with no target
// table, has no rows to read.
func BuildExpandQuery(field *FieldSchema, dialect Dialect, ownerKeys []core.Key, columns []ExpandColumn, opts ...IncludeQueryOption) (ExpandQuery, error) {
	cfg, err := includeConfig(field, opts...)
	if err != nil {
		err = fmt.Errorf("BuildExpandQuery: %w", err)
		return ExpandQuery{}, err
	}
	rel := field.Relation
	table, keys := rel.JoinTable, rel.TargetColumns
	switch {
	case rel.TargetTable != "":
		table, keys = rel.TargetTable, rel.TargetKeys
	case rel.Kind == core.ManyToMany || rel.Kind == "":
		err = fmt.Errorf("BuildExpandQuery: field %q pairs keys alone, through %s: it names no target table to read rows of", field.ExternalName, rel.JoinTable)
		return ExpandQuery{}, err
	}
	err = checkExpandColumns(columns)
	if err != nil {
		err = fmt.Errorf("BuildExpandQuery: field %q: %w", field.ExternalName, err)
		return ExpandQuery{}, err
	}
	q := ExpandQuery{Field: field.ExternalName, Table: table, Limit: cfg.maxPerOwner}
	if len(ownerKeys) == 0 {
		return q, nil
	}
	s := &buildState{args: make([]any, 0, 3)}
	pairs, err := newOwnerPairs(field, dialect, cfg, s, true)
	if err != nil {
		return ExpandQuery{}, err
	}
	read := &pairRead{pairs: pairs, owners: ownerKeys, limit: cfg.maxPerOwner, table: table, keys: keys, columns: columns}
	q.SQL, err = dialect.expandSQL(read)
	if err != nil {
		err = fmt.Errorf("BuildExpandQuery: field %q: %w", field.ExternalName, err)
		return ExpandQuery{}, err
	}
	q.Args = s.args
	return q, nil
}

// checkExpandColumns refuses no columns, and a column without a name or a
// term or named under ComputedColumnPrefix in any case.
func checkExpandColumns(columns []ExpandColumn) error {
	if len(columns) == 0 {
		err := fmt.Errorf("an expansion reads at least one column of its rows")
		return err
	}
	for _, c := range columns {
		switch {
		case c.Name == "" || c.Term == "":
			err := fmt.Errorf("expansion column %q (term %q) needs a name and a term", c.Name, c.Term)
			return err
		case strings.HasPrefix(strings.ToLower(c.Name), ComputedColumnPrefix):
			err := fmt.Errorf("expansion column %q begins with %s, which names the columns the statement computes", c.Name, ComputedColumnPrefix)
			return err
		}
	}
	return nil
}

// ExpandPairs are the pairs an expansion's rows lead with (ExpandQuery.SQL),
// gathered as a scan of the rows reads them, and the include they name
// (Include).
type ExpandPairs struct {
	// keys are each owner's related keys in the order the rows came, and
	// truncated the owners a row flagged as having more.
	keys      map[string][]string
	truncated map[string]bool
	// owner, target and more are the current row's pair, and dest the
	// destinations of its scan, held across rows.
	owner, target any
	more          bool
	dest          []any
}

// Scan scans the current row of rows, a row of the expansion's statement:
// its pair into p, the related row's columns into dest. A row naming the
// key its owner's previous row named is the same related row, read through
// a second spelling of its key (pairSpelling): its pair is named once, and
// a caller holding the rows by key holds it once.
func (p *ExpandPairs) Scan(rows Rows, dest ...any) error {
	p.dest = append(append(p.dest[:0], &p.owner, &p.target, &p.more), dest...)
	err := rows.Scan(p.dest...)
	if err != nil {
		return err
	}
	owner := core.KeyText(core.Key{p.owner})
	p.keys[owner] = appendNamed(p.keys[owner], core.KeyText(core.Key{p.target}))
	if p.more {
		p.truncated[owner] = true
	}
	return nil
}

// appendNamed appends key to an owner's keys unless it is the last of
// them: a statement's rows of one owner come in key order, so two rows of
// one target row are adjacent.
func appendNamed(keys []string, key string) []string {
	n := len(keys)
	if n > 0 && keys[n-1] == key {
		return keys
	}
	keys = append(keys, key)
	return keys
}

// Include is the include the scanned pairs name, as IncludeQuery.Scan reads
// an include: each owner's related keys in the order the statement gives
// them, which is key order and at most the cap, and the owners with pairs
// past the cap truncated, in key order.
func (p *ExpandPairs) Include() IncludeRows {
	out := IncludeRows{IDs: p.keys}
	for owner := range p.truncated {
		out.Truncated = append(out.Truncated, owner)
	}
	slices.Sort(out.Truncated)
	return out
}

// pairRead is the read of a relation's pairs an include's or an
// expansion's statement makes for a page's owners, which the dialect
// renders (Dialect.includeSQL, Dialect.expandSQL): each owner's first
// limit pairs, and for an expansion the rows of table they name by keys.
type pairRead struct {
	pairs ownerPairs
	// owners are the owner keys, a value per source column each.
	owners []core.Key
	// limit is the pairs read for each owner: one past the cap for an
	// include, which Scan cuts, and the cap for an expansion, which flags
	// an owner with more instead of reading a row for it.
	limit int
	// table and keys are the related rows' table and its key columns,
	// paired with the relation's target columns: an expansion's, and an
	// include's of a relation with a target table, whose rows name its
	// pairs. columns are what an expansion reads of each row.
	table   string
	keys    []string
	columns []ExpandColumn
}

// sources is r's owner keys as a key set on the junction's source columns,
// each value normalized as its column's type, each key once: an owner the
// page names twice would otherwise read, and name, its pairs twice.
func (r *pairRead) sources() (keySetOn, error) {
	rel := r.pairs.field.Relation
	set, err := newKeySet(rel.JoinTable, aliasColumns(r.pairs.dialect, ""), rel.SourceColumns, rel.SourceTypes, r.owners)
	if err != nil {
		err = fmt.Errorf("owner keys: %w", err)
		return keySetOn{}, err
	}
	seen := make(map[string]bool, len(set.keys))
	set.keys = slices.DeleteFunc(set.keys, func(k core.Key) bool {
		text := core.KeyText(k)
		if seen[text] {
			return true
		}
		seen[text] = true
		return false
	})
	return set, nil
}

// tableKeys are an expansion's related key columns of r.table.
func (r *pairRead) tableKeys() []relatedKey {
	d := r.pairs.dialect
	types := r.pairs.field.Relation.TargetTypes
	out := make([]relatedKey, len(r.keys))
	for i, c := range r.keys {
		out[i] = readRelatedKey(d, c, qualified(d, r.table, c), types[i])
	}
	return out
}

// ownerRows are a statement's owners, one row each, as the dialect reads
// them back from the parameters they bind as: the FROM item, each source
// column's value as its column's type holds it and as a join compares it
// (keyOperand), and the columns' fields and types, a declared storage
// (core.TypeInfo.SQLType) included.
type ownerRows struct {
	from             string
	values, operands []string
	fields           []*FieldSchema
	types            []core.TypeInfo
}

// texts are the owners' values as an include names each owner
// (includeKey).
func (o ownerRows) texts(d Dialect) []string {
	out := make([]string, len(o.values))
	for i, v := range o.values {
		out[i] = includeKey(d, v, o.types[i])
	}
	return out
}

// order is what orders the owners' rows apart, exprs being their values
// or texts: each column's, a string's by code point, the cheapest order
// whose ties are one owner. A database enum's label orders as its value
// is, by its position: an enum takes no collation, and equal labels are
// one owner either way. Sorting by owner and key costs less than numbering
// the owners and sorting within each: one sort over the rows beats one per
// owner, measured on PostgreSQL.
func (o ownerRows) order(d Dialect, exprs []string) []string {
	out := make([]string, len(exprs))
	for i, e := range exprs {
		out[i] = e
		text := o.fields[i].DataType == core.FieldTypeString && o.fields[i].Enum == nil
		if text {
			out[i] = d.CodePointOrder(e)
		}
	}
	return out
}

// ownerPairs are a relation's pairs as an include or an expansion reads
// them, one owner at a time: the related key columns of the junction,
// projected under the aliases an outer statement reads, compared and
// ordered as an include compares and orders them, and the body holding
// the junction to one owner's visible pairs.
type ownerPairs struct {
	field   *FieldSchema
	dialect Dialect
	cfg     *includeQueryConfig
	s       *buildState
	// operands projects each related key column as a relation join
	// compares it (an expansion's), not as an include names it.
	operands bool
	// names are the statement's aliases.
	names pairAliases
	// targets are the aliases of the related key's columns, orders those of
	// what orders them and texts those of the text an include names them by,
	// each a target's own alias where that column serves; passed is every
	// alias the pairs project: targets, then each column's others.
	targets, orders, texts, passed []string
}

// newOwnerPairs are field's pairs, binding through s. Each related key
// column is projected as an include names it (includeKey, by code point for
// a string), or, for operands, as a relation join compares it (keyOperand)
// beside, where its text is not the operand's, the text an include names it
// by; either way it orders as an include orders it, by a column of its own
// where its projection does not order as the key does (KeyOrder), so the
// cap keeps the first keys in the include's order.
func newOwnerPairs(field *FieldSchema, dialect Dialect, cfg *includeQueryConfig, s *buildState, operands bool) (ownerPairs, error) {
	targets := includeColumns(targetColumn, len(field.Relation.TargetColumns))
	names := newPairAliases(dialect, field, cfg.owner)
	p := ownerPairs{field: field, dialect: dialect, cfg: cfg, s: s, operands: operands, names: names,
		targets: targets, orders: slices.Clone(targets), texts: slices.Clone(targets), passed: slices.Clone(targets)}
	for i, k := range p.keys(names.junction) {
		order, err := dialect.pairOrder(k.source, k.order, k.t)
		if err != nil {
			return ownerPairs{}, err
		}
		k.order = order
		projected := p.projected(k)
		if k.order != projected {
			p.orders[i] = targets[i] + "_o"
			p.passed = append(p.passed, p.orders[i])
		}
		// A string, UUID or integer operand casts to the text an include
		// names it by; any other type's text is its own expression.
		if operands && !storedCanonical(k.t) && k.value != k.operand {
			p.texts[i] = targets[i] + "_t"
			p.passed = append(p.passed, p.texts[i])
		}
	}
	return p, nil
}

// relatedKey is a related key column as the pairs read it, column typed t:
// value is the column as an include projects it (includeKey, by code point
// for a string); source identifies the junction column whose equality
// pairOrder preserves for DISTINCT, independently of the wire text.
// order what orders it as an include orders it (KeyOrder, value itself
// where value orders so), and operand the column as a relation join
// compares it (keyOperand).
type relatedKey struct {
	source                core.KeyColumn
	name                  string
	t                     core.TypeInfo
	value, order, operand string
}

func readRelatedKey(d Dialect, name, column string, t core.TypeInfo) relatedKey {
	value := includeKey(d, column, t)
	if t.Type == core.FieldTypeString {
		value = d.CodePointOrder(value)
	}
	order := value
	if !storedCanonical(t) {
		order = KeyOrder(d, column, t)
	}
	k := relatedKey{name: name, t: t, value: value, order: order, operand: keyOperand(d, keyField(name, column, t))}
	return k
}

// readPairKey is a related key column of a relation with a target table,
// valued and compared as the target row's key column named reads it and
// ordered as the junction's column ordered reads it: a pair is named by
// the row it joins, and its owner's pairs are read in the order the
// junction's index holds them.
func readPairKey(d Dialect, name, named, ordered string, t core.TypeInfo) relatedKey {
	k := readRelatedKey(d, name, named, t)
	k.order = readRelatedKey(d, name, ordered, t).order
	return k
}

// listed is what a list of an owner's pairs holds the key as, compared with
// the column's operand: a string by code point, so the list's DISTINCT and
// limit count keys as the include does, and any other key as its operand.
func (k relatedKey) listed() string {
	if k.t.Type == core.FieldTypeString {
		return k.value
	}
	return k.operand
}

// keys are the related key columns of the pairs, the junction under alias:
// the junction's own, or, for a relation with a target table read
// spellingsNamed, the key of the target row each pair joins (under
// pairAliases.target, body), ordered by the junction's (readPairKey). A dialect reading
// spellingsFirst keeps the junction's spelling, one per target row, and
// names the rows by their keys as it reads them (sqliteKeyedRows).
func (p ownerPairs) keys(alias string) []relatedKey {
	rel := p.field.Relation
	junction := make([]string, len(rel.TargetColumns))
	for i, c := range rel.TargetColumns {
		junction[i] = qualified(p.dialect, alias, c)
	}
	keys := p.pairKeys(junction, p.names.target)
	return keys
}

// pairKeys are the related key columns of pairs whose junction holds key
// column i as junction[i], as keys reads them, a relation with a target
// table read spellingsNamed naming each pair by the key of its target row
// under target.
func (p ownerPairs) pairKeys(junction []string, target string) []relatedKey {
	rel := p.field.Relation
	named := rel.TargetTable != "" && p.dialect.pairSpelling() == spellingsNamed
	out := make([]relatedKey, len(rel.TargetColumns))
	for i, c := range rel.TargetColumns {
		if named {
			out[i] = readPairKey(p.dialect, c, qualified(p.dialect, target, rel.TargetKeys[i]), junction[i], rel.TargetTypes[i])
		} else {
			out[i] = readRelatedKey(p.dialect, c, junction[i], rel.TargetTypes[i])
		}
		out[i].source = core.KeyColumn{Table: rel.JoinTable, Column: c, Expr: junction[i]}
	}
	return out
}

// keyOrder orders the pairs, read under prefix, by their target rows' keys:
// a text key by its code points, the value an include projects it as and
// the order of the operand an expansion projects (projected), any other,
// a database enum's label among them, by the pairs' order, which orders a
// key equal to its pair's value alike: an enum's by its label's position
// (KeyOrder), which its text does not.
func (p ownerPairs) keyOrder(prefix string) []string {
	types := p.field.Relation.TargetTypes
	out := make([]string, len(p.targets))
	for i, target := range p.targets {
		order := prefix + p.orders[i]
		text := types[i].Type == core.FieldTypeString && types[i].Enum == nil
		if text {
			order = prefix + target
		}
		if text && p.operands {
			order = p.dialect.CodePointOrder(order)
		}
		out[i] = order
	}
	return out
}

// projected is what the pairs project k as under its target alias.
func (p ownerPairs) projected(k relatedKey) string {
	if p.operands {
		return k.operand
	}
	return k.value
}

// columns are the pairs' columns over the junction under alias, each
// "<expr> AS <alias>", in passed's order.
func (p ownerPairs) columns(alias string) ([]string, error) {
	columns, err := p.columnsOf(p.keys(alias))
	return columns, err
}

// columnsOf are the pairs' columns over keys, as columns projects them.
func (p ownerPairs) columnsOf(keys []relatedKey) ([]string, error) {
	out := make([]string, 0, len(p.passed))
	for i, k := range keys {
		out = append(out, p.projected(k)+" AS "+p.targets[i])
	}
	for i, k := range keys {
		if p.orders[i] != p.targets[i] {
			order, err := p.dialect.pairOrder(k.source, k.order, k.t)
			if err != nil {
				return nil, err
			}
			out = append(out, order+" AS "+p.orders[i])
		}
		if p.texts[i] != p.targets[i] {
			out = append(out, k.value+" AS "+p.texts[i])
		}
	}
	return out, nil
}

// firstSpelling holds the pairs under alias, joined to their target rows
// under pairAliases.target, to one spelling of each row an owner pairs, the owner
// being owners and the scope the pairs' (body), for a dialect reading
// spellingsFirst: a junction may spell a text key as the row's key column
// compares it rather than byte for byte (a case-insensitive key's "ABC" for
// the row "abc"), and two spellings of a row would read it twice and spend
// two places of the cap. A pair spelling its row's key byte for byte stands
// for the row; a pair spelling it otherwise stands for it only where the
// owner has no such pair and none spelling the row lower in the pairs'
// order, so the pairs of a row keep one spelling before the cap counts
// them. A pair spelling its row's key byte for byte, which every pair of a
// key compared byte for byte does, takes neither lookup; the first finds
// the byte-for-byte spelling by the junction's index on the owner and the
// key in its order, and the second reads the owner's pairs below the pair,
// so a junction misspelling each of an owner's L pairs costs O(L²). Empty
// for a relation without a target table or a text key column, and for a
// dialect reading spellingsNamed.
func (p ownerPairs) firstSpelling(alias string, owners []string, scope relationScope, bind func(any) string) (string, error) {
	rel, d := p.field.Relation, p.dialect
	spelling := d.pairSpelling()
	if spelling != spellingsFirst || rel.TargetTable == "" {
		return "", nil
	}
	if !slices.ContainsFunc(rel.TargetTypes, func(t core.TypeInfo) bool {
		ok := t.Type == core.FieldTypeString
		return ok
	}) {
		return "", nil
	}
	spellingName, targetName := p.names.spelling, p.names.target
	var verbatim, spelled, others, below []string
	for i, c := range rel.TargetColumns {
		t := rel.TargetTypes[i]
		pair, other, target := qualified(d, alias, c), qualified(d, spellingName, c), qualified(d, targetName, rel.TargetKeys[i])
		otherOrder := readRelatedKey(d, c, other, t).order
		spelled = append(spelled, otherOrder+" = "+readRelatedKey(d, c, target, t).order)
		others, below = append(others, otherOrder), append(below, readRelatedKey(d, c, pair, t).order)
		if t.Type == core.FieldTypeString {
			verbatim = append(verbatim, sameText(d, pair, target))
			spelled = append(spelled, sameText(d, other, target))
		}
	}
	junction, err := p.junctionScope(spellingName, scope, bind)
	if err != nil {
		return "", err
	}
	spelledRow, err := correlation(d, keyColumnsOn{rel.TargetTable, targetName, rel.TargetKeys}, keyColumnsOn{rel.JoinTable, spellingName, rel.TargetColumns}, rel.TargetTypes)
	if err != nil {
		return "", err
	}
	from := " FROM " + d.QuoteIdent(rel.JoinTable) + " " + spellingName + " WHERE " + p.correlate(spellingName, owners) + junction
	verbatimOther := "NOT EXISTS (SELECT 1" + from + " AND " + strings.Join(spelled, " AND ") + ")"
	lowerOther := "NOT EXISTS (SELECT 1" + from + " AND " + rowValue(others) + " < " + rowValue(below) +
		" AND " + spelledRow + ")"
	spelledVerbatim := strings.Join(verbatim, " AND ")
	if len(verbatim) > 1 {
		spelledVerbatim = "(" + spelledVerbatim + ")"
	}
	firstSpelling := " AND (" + spelledVerbatim + " OR (" + verbatimOther + " AND " + lowerOther + "))"
	return firstSpelling, nil
}

// sameText is whether the text columns a and b hold the same bytes, which
// a comparison under their own collation may equate with other bytes.
func sameText(d Dialect, a, b string) string {
	text := d.CodePointOrder(d.textKey(a)) + " = " + d.CodePointOrder(d.textKey(b))
	return text
}

// rowValue is exprs as one operand of a comparison: one expression itself,
// several a row value, which compares column by column.
func rowValue(exprs []string) string {
	if len(exprs) == 1 {
		expr := exprs[0]
		return expr
	}
	s := "(" + strings.Join(exprs, ", ") + ")"
	return s
}

// junctionScope is the predicate holding the junction under alias to the
// pairs scope reads (relationScope.clause) that are live; the target's own
// scope, which a pair of the same target row meets as it does, is not
// repeated.
func (p ownerPairs) junctionScope(alias string, scope relationScope, bind func(any) string) (string, error) {
	rel, d := p.field.Relation, p.dialect
	clause, err := scope.clause(d, rel.JoinTable, rel.TenantColumn, alias, joinTenantType(p.field), bind)
	if err != nil {
		return "", err
	}
	if rel.DeletedColumn != "" {
		clause += " AND " + qualified(d, alias, rel.DeletedColumn) + " IS NULL"
	}
	return clause, nil
}

// correlate holds the junction under alias to one owner: each source
// column's operand equal to the owner's (ownerRows.operands).
func (p ownerPairs) correlate(alias string, owners []string) string {
	sources := p.sources(alias)
	terms := make([]string, len(sources))
	for i, s := range sources {
		terms[i] = s + " = " + owners[i]
	}
	correlate := strings.Join(terms, " AND ")
	return correlate
}

// sources are the junction's source columns under alias as a join
// compares them (keyOperand).
func (p ownerPairs) sources(alias string) []string {
	rel := p.field.Relation
	columns := p.sourceColumns(alias)
	out := make([]string, len(columns))
	for i, c := range columns {
		out[i] = keyOperand(p.dialect, keyField(rel.SourceColumns[i], c, rel.SourceTypes[i]))
	}
	return out
}

// sourceColumns are the junction's source columns under alias.
func (p ownerPairs) sourceColumns(alias string) []string {
	rel := p.field.Relation
	out := make([]string, len(rel.SourceColumns))
	for i, c := range rel.SourceColumns {
		out[i] = qualified(p.dialect, alias, c)
	}
	return out
}

// body is the FROM and WHERE of one owner's pairs: the junction under
// alias, or under its own name where alias is it, held to the owner whose
// operands are owners (correlate), joined to the target where the relation
// has one and, for a row tenant, to the owner's row (ownerRow) unless the
// statement joins it beside its owners (ownerRowJoined), scoped to the
// visible related rows, and held to one spelling of each target row
// (firstSpelling). Each call binds the scope's values anew, so a statement
// reading the pairs twice renders the body twice.
func (p ownerPairs) body(alias string, owners []string, ownerRowJoined bool) (string, error) {
	rel, d := p.field.Relation, p.dialect
	bind := p.s.binder(d)
	var b strings.Builder
	b.WriteString(" FROM " + d.QuoteIdent(rel.JoinTable))
	if alias != rel.JoinTable {
		b.WriteString(" " + alias)
	}
	joined, err := relatedJoin(d, rel, alias, p.names.target)
	if err != nil {
		return "", err
	}
	b.WriteString(joined)
	scope := p.cfg.scope
	if scope.row.column != "" {
		if !ownerRowJoined {
			var ownerRow string
			ownerRow, err = p.ownerRow(p.sourceColumns(alias))
			if err != nil {
				return "", err
			}
			b.WriteString(ownerRow)
		}
		scope = scope.over(d, p.cfg.owner)
		scope.row.expr = qualified(d, p.names.owner, scope.row.column)
	}
	b.WriteString(" WHERE " + p.correlate(alias, owners))
	relScope, err := relatedScope(p.field, d, scope, p.cfg.related, p.s, bind, alias, p.names.target, p.names.visible()...)
	if err != nil {
		return "", err
	}
	b.WriteString(relScope)
	spelling, err := p.firstSpelling(alias, owners, scope, bind)
	if err != nil {
		return "", err
	}
	b.WriteString(spelling)
	body := b.String()
	return body, nil
}

// targetBody is the FROM and WHERE of one owner's pairs through a target
// table, as PostgreSQL's expansion reads them with the columns of the rows
// they name (pgExpand): the junction, held to the owner whose operands are
// owners and to its own scope, in a subquery passing on its related key
// columns alone, under pairColumn's names (includeColumns), so a term's
// bare column can name the target's alone; and the target under its own
// name, table, joined on them and held to its visible rows. keys are the
// pairs' related key columns, each named by the target row's key
// (pairKeys). A row tenant's owner row (ownerRow) joins the owners outside
// it, as for a has-many.
func (p ownerPairs) targetBody(table string, owners []string) (string, []relatedKey, error) {
	rel, d := p.field.Relation, p.dialect
	bind := p.s.binder(d)
	scope := p.cfg.scope
	if scope.row.column != "" {
		scope = scope.over(d, p.cfg.owner)
		scope.row.expr = qualified(d, p.names.owner, scope.row.column)
	}
	junctionName := p.names.junction
	pairs := includeColumns(pairColumn, len(rel.TargetColumns))
	passed := make([]string, len(pairs))
	junction := make([]string, len(pairs))
	for i, c := range rel.TargetColumns {
		passed[i] = qualified(d, junctionName, c) + " AS " + pairs[i]
		junction[i] = qualified(d, junctionName, pairs[i])
	}
	live, err := p.junctionScope(junctionName, scope, bind)
	if err != nil {
		return "", nil, err
	}
	visible, err := targetScope(p.field, d, scope, bind, table)
	if err != nil {
		return "", nil, err
	}
	policy, err := policyScope(p.field, targetExprs(p.field), d, scope, p.cfg.related, p.s, table, p.names.visible()...)
	if err != nil {
		return "", nil, err
	}
	// The pairs' columns are the junction's related key columns, which the
	// target's key is read against.
	on := make([]string, len(pairs))
	for i, key := range rel.TargetKeys {
		row := core.KeyColumn{Table: table, Column: key, Expr: qualified(d, table, key)}
		pair := core.KeyColumn{Table: rel.JoinTable, Column: rel.TargetColumns[i], Expr: junction[i]}
		on[i], err = equated(d, row, pair, rel.TargetTypes[i])
		if err != nil {
			return "", nil, err
		}
	}
	var b strings.Builder
	b.WriteString(" FROM (SELECT " + strings.Join(passed, ", ") + " FROM " + d.QuoteIdent(rel.JoinTable) + " " + junctionName +
		" WHERE " + p.correlate(junctionName, owners) + live + ") " + junctionName)
	b.WriteString(" JOIN " + d.QuoteIdent(table) + " ON " + strings.Join(on, " AND ") + visible + policy)
	bString := b.String()
	pairKeys := p.pairKeys(junction, table)
	return bString, pairKeys, nil
}

// ownerRow is the JOIN of the owner's row a row tenant reads
// (RelationScope.RowTenant), under pairAliases.owner, on its key equal to
// keys, values of the junction's source columns, each key column compared
// with its value as the two are equated (equated); empty without a row
// tenant.
func (p ownerPairs) ownerRow(keys []string) (string, error) {
	if p.cfg.scope.row.column == "" {
		return "", nil
	}
	rel, d := p.field.Relation, p.dialect
	owner := p.cfg.owner.Name
	terms := make([]string, len(keys))
	for i, c := range rel.OwnerColumns() {
		row := core.KeyColumn{Table: owner, Column: c, Expr: qualified(d, p.names.owner, c)}
		source := core.KeyColumn{Table: rel.JoinTable, Column: rel.SourceColumns[i], Expr: keys[i]}
		term, err := equated(d, row, source, rel.SourceTypes[i])
		if err != nil {
			return "", err
		}
		terms[i] = term
	}
	ownerRow := " JOIN " + d.QuoteIdent(owner) + " " + p.names.owner + " ON " + strings.Join(terms, " AND ")
	return ownerRow, nil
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
	key := keyValueText(dialect, column, t)
	return key
}

// text is the text p's statement names a related row by, columns being the
// values of its key's: those of the columns the scope's statements show
// (shownKey).
func (p ownerPairs) text(columns []string) string {
	shown := shownKey(p.field.Relation, p.cfg.scope)
	text := includeText(p.dialect, at(columns, shown))
	return text
}

// includeText is the text an include names a key by, its columns' values
// being exprs: one column's own text, several columns' core.KeyText.
func includeText(dialect Dialect, exprs []string) string {
	if len(exprs) == 1 {
		text := "CAST(" + exprs[0] + " AS TEXT)"
		return text
	}
	text := dialect.keyText(exprs)
	return text
}

// prefixed is each of names qualified by prefix.
func prefixed(prefix string, names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = prefix + n
	}
	return out
}

func includeConfig(field *FieldSchema, opts ...IncludeQueryOption) (*includeQueryConfig, error) {
	if field == nil {
		err := fmt.Errorf("field is required")
		return nil, err
	}
	if field.Relation == nil {
		err := fmt.Errorf("field %q has no relation; only relation fields are includable", field.ExternalName)
		return nil, err
	}
	if field.Relation.Policy && field.Related == nil {
		err := unresolvableRelation(field, "is policy-scoped without a target schema to hold its policy")
		return nil, err
	}
	err := field.Relation.Check()
	if err != nil {
		err = fmt.Errorf("field %q: %w", field.ExternalName, err)
		return nil, err
	}
	if len(field.RelatedBy) != len(field.Relation.SourceColumns) {
		err = fmt.Errorf("field %q has %d owner correlation fields (FieldSchema.RelatedBy) to type the keys of %d columns", field.ExternalName, len(field.RelatedBy), len(field.Relation.SourceColumns))
		return nil, err
	}
	cfg := &includeQueryConfig{}
	for _, opt := range opts {
		opt(cfg)
	}
	cfg.related = cfg.related.at(time.Now().UTC())
	err = cfg.scope.check()
	if err != nil {
		return nil, err
	}
	if cfg.scope.row.column != "" && cfg.owner == nil {
		err = fmt.Errorf("a row tenant needs the owner's schema (WithIncludeOwner)")
		return nil, err
	}
	if cfg.maxPerOwner <= 0 {
		cfg.maxPerOwner = DefaultMaxIncludePerRelation
	}
	if cfg.maxPerOwner == math.MaxInt {
		err = fmt.Errorf("include cap %d leaves no room for the truncation sentinel", cfg.maxPerOwner)
		return nil, err
	}
	return cfg, nil
}

// relatedScope is the predicate holding a relation's rows to the visible
// ones, appended to a WHERE over its join table (alias join) and, for a
// many-to-many with a target, the joined target (alias target): the join
// table's tenant (bindTenant), and for a declared relation its live,
// tenant- or policy-scoped related rows — the join table itself for a
// has-many, the target for a many-to-many. Policy values bind through s;
// a relation the policy reads takes no name of join, target or others,
// the statement's other names in scope.
func relatedScope(field *FieldSchema, dialect Dialect, scope relationScope, related relatedPolicies, s *buildState, bindTenant func(any) string, join, target string, others ...string) (string, error) {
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
	pc, err := policyScope(field, exprs, dialect, scope, related, s, visible, append([]string{join}, others...)...)
	if err != nil {
		return "", err
	}
	b.WriteString(pc)
	bString := b.String()
	return bString, nil
}

// targetExprs are a declared relation's target's computed columns: a
// statement that reads the target compiles its schema.
func targetExprs(field *FieldSchema) columnExprs {
	if field.Related == nil {
		return nil
	}
	exprs := field.Related.ComputedSQL()
	return exprs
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
	bString := b.String()
	return bString, nil
}

// policyScope is a policy-scoped relation's target policy on alias, ""
// for any other relation.
func policyScope(field *FieldSchema, exprs columnExprs, dialect Dialect, scope relationScope, related relatedPolicies, s *buildState, alias string, others ...string) (string, error) {
	rel := field.Relation
	if !rel.Policy {
		return "", nil
	}
	if field.Related == nil {
		err := unresolvableRelation(field, "is policy-scoped without a target schema to hold its policy")
		return "", err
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
	text := " AND " + cond
	return text, nil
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
		err := fmt.Errorf("VisibleRelated: field is not a many-to-many with a target")
		return "", err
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
	visibleRelated := tc + pc
	return visibleRelated, nil
}

// The bases of the names a statement reads a relation's pair table and its
// target rows by (pairAliases, facetNames).
const (
	junctionAlias = "j"
	targetAlias   = "target__"
)

// pairAliases are the names an include's or an expansion's statement reads
// its own rows by, each chosen apart from the relation's tables
// (statementNames), so a table may take any of the bases.
type pairAliases struct {
	// owners are the owner keys' rows: PostgreSQL's and CockroachDB's
	// unnested parameters, SQLite's materialized CTE. keys are the members
	// of SQLite's JSON array of them.
	owners, keys string
	// junction is the pair table, target the target rows it joins, owner a
	// row tenant's owner rows (ownerPairs.ownerRow), and spelling the other
	// pairs of an owner SQLite reads to keep one spelling of each target
	// row (ownerPairs.firstSpelling).
	junction, target, owner, spelling string
	// pair is SQLite's junction rows an include reads by its list of each
	// owner's pairs, listed and each SQLite's rows of each owner's listed
	// pairs and the JSON array members they are read from (sqliteListed).
	pair, listed, each string
	// pairs are PostgreSQL's first pairs of one owner, which an expansion
	// ranks; first and kept CockroachDB's first pairs of one owner and the
	// CTE of the owners' arrays of them (cockroachPairs); include the
	// subquery of each owner's pairs the outer statement reads.
	pairs, first, kept, include string
}

// newPairAliases chooses a statement's aliases apart from field's junction
// and target tables, those a policy on its target may read
// (readableTables) and, for a row tenant, the owner's table.
func newPairAliases(d Dialect, field *FieldSchema, owner *ResourceSchema) pairAliases {
	tables := []string{field.Relation.JoinTable, field.Relation.TargetTable}
	tables = append(tables, readableTables(field.Related)...)
	if owner != nil {
		tables = append(tables, owner.Name)
	}
	n := newStatementNames(d, tables...)
	a := pairAliases{
		owners:   n.name(ComputedColumnPrefix + "owners"),
		keys:     n.name("keys__"),
		junction: n.name(junctionAlias),
		target:   n.name(targetAlias),
		owner:    n.name("owner__"),
		spelling: n.name("spelling__"),
		pair:     n.name("pair__"),
		listed:   n.name("listed__"),
		each:     n.name("each__"),
		pairs:    n.name("pairs__"),
		first:    n.name(ComputedColumnPrefix + "first"),
		kept:     n.name(ComputedColumnPrefix + "kept"),
		include:  n.name("include__"),
	}
	return a
}

// visible are the aliases a relation predicate within the statement may
// refer to, which a table it reads must not take (relationTableAlias).
func (a pairAliases) visible() []string {
	visible := []string{a.owners, a.junction, a.target, a.owner}
	return visible
}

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

// Scan reads the (owner, related key) rows of q, grouped by owner key as
// text: an owner with more than q.Limit rows keeps the keys of the first
// Limit and is listed in Truncated, in key order. A row naming the key
// its owner's previous row named is a second spelling of one target row
// (pairSpelling) and names it once, its place of the cap spent. Caller
// owns the iterator's Close.
func (q IncludeQuery) Scan(rows Rows) (IncludeRows, error) {
	out := IncludeRows{IDs: make(map[string][]string)}
	truncated := make(map[string]bool)
	read := make(map[string]int)
	for rows.Next() {
		var ownerPK, targetID any
		err := rows.Scan(&ownerPK, &targetID)
		if err != nil {
			err = fmt.Errorf("scanning include row: %w", err)
			return IncludeRows{}, err
		}
		owner := core.KeyText(core.Key{ownerPK})
		if q.Limit > 0 && read[owner] == q.Limit {
			truncated[owner] = true
			continue
		}
		read[owner]++
		out.IDs[owner] = appendNamed(out.IDs[owner], core.KeyText(core.Key{targetID}))
	}
	err := rows.Err()
	if err != nil {
		return IncludeRows{}, err
	}
	for owner := range truncated {
		out.Truncated = append(out.Truncated, owner)
	}
	slices.Sort(out.Truncated)
	return out, nil
}

// ParseIncludes validates a list request's `include` parameter
// (ParamInclude): comma-separated relation fields to project as
// `_relations`, at most MaxIncludes. Each must be an includable relation
// field; duplicates collapse and order is kept.
func ParseIncludes(schema *ResourceSchema, param string) ([]string, error) {
	includes, err := ParseIncludeNames(schema, strings.Split(param, ","))
	return includes, err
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
			err := core.NewError(ECodeUnknownField, fmt.Sprintf("include field '%s' does not exist", name), core.WithField(name))
			return nil, err
		}
		if f.Relation == nil || !f.Includable {
			err := core.NewError(ECodeInvalidRelation, fmt.Sprintf("field '%s' is not an includable relation", name),
				core.WithField(name))
			return nil, err
		}
		fields = append(fields, name)
	}
	if len(fields) > MaxIncludes {
		err := core.NewError(ECodeInvalidRelation, fmt.Sprintf("a list includes at most %d relations, got %d", MaxIncludes, len(fields)),
			core.WithParameter(ParamInclude))
		return nil, err
	}
	return fields, nil
}
