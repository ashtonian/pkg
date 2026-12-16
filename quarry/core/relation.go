package core

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

// RelationKind is a relation's cardinality.
type RelationKind string

const (
	// ManyToMany relates rows through a pair table; the zero kind.
	ManyToMany RelationKind = ""
	// HasMany relates an owner to the target rows whose foreign key holds
	// the owner's key.
	HasMany RelationKind = "has_many"
	// BelongsTo relates an owner to the one target row its foreign key
	// names.
	BelongsTo RelationKind = "belongs_to"
)

// DeleteRule is what deleting an owner does to the rows of its has-many
// relation: what a foreign key's ON DELETE says of the rows referencing a
// deleted one.
type DeleteRule uint8

const (
	// DeleteRestrict refuses to delete an owner while a row of the relation
	// holds its key, as a foreign key's NO ACTION or RESTRICT does: the
	// default.
	DeleteRestrict DeleteRule = iota + 1
	// DeleteCascade deletes the rows that hold a deleted owner's key, and
	// what deleting each of them does in turn.
	DeleteCascade
	// DeleteSetNull sets the foreign key of the rows that hold a deleted
	// owner's key to NULL.
	DeleteSetNull
	// DeleteOrphan leaves the rows that hold a deleted owner's key as they
	// are, as a schema with no enforced foreign key of them does.
	DeleteOrphan
)

func (r DeleteRule) String() string {
	switch r {
	case DeleteRestrict:
		return "restrict"
	case DeleteCascade:
		return "cascade"
	case DeleteSetNull:
		return "set null"
	case DeleteOrphan:
		return "orphan"
	}
	unknown := "delete rule " + strconv.Itoa(int(r))
	return unknown
}

// RelationSchema describes how a field's owner rows relate to other rows.
// Every predicate correlates JoinTable's rows to the owner by the AND of
// `JoinTable.SourceColumns[i] = <owner>.OwnerKey[i]` and compiles to an
// EXISTS / NOT EXISTS. For a many-to-many JoinTable is the pair table and
// TargetColumns its target key columns; for a has-many or belongs-to
// JoinTable is the target table itself: a has-many correlates the target's
// foreign key to the owner's key, a belongs-to the target's key to the
// owner's foreign key (OwnerKey). Column lists pair by position, so a key
// of several columns correlates as the AND of its columns' equalities.
//
// The struct lives in quarry/core (rather than quarry/filter) because both
// quarry/filter and quarry/patch need to consult the same descriptor when
// emitting SQL.
type RelationSchema struct {
	// Kind is the relation's cardinality.
	Kind RelationKind

	// JoinTable is the name of the junction table (e.g. "widget_tags").
	JoinTable string

	// SourceColumns are the columns on JoinTable that hold the owner's
	// key (e.g. "widget_id"), paired with OwnerKey.
	SourceColumns []string

	// TargetColumns are the columns on JoinTable that hold the related
	// row's key (e.g. "tag_id"), paired with TargetKeys through a target
	// table.
	TargetColumns []string

	// OwnerKey are the owner's columns SourceColumns hold; empty is
	// DefaultPrimaryKey alone (OwnerColumns).
	OwnerKey []string

	// SourceTypes and TargetTypes are the types of the keys SourceColumns
	// and TargetColumns hold, paired with them: each a scalar (IsKeyType).
	// Every statement compares and binds a key column as its type does, so
	// a decimal stored as "1.50" correlates with 1.5.
	SourceTypes []TypeInfo
	TargetTypes []TypeInfo

	// TargetKeyTenant is the one of TargetColumns that holds the related
	// row's tenant where the relation reads the scope's tenant alone, which
	// then names it: requests and responses name a related row by the other
	// columns (NamedKey). Every statement still correlates, groups and
	// orders by the whole key, so rows of two tenants that share the named
	// part stay apart. Empty where the whole key names a row.
	TargetKeyTenant string

	// TenantColumn names a tenant-scope column on the junction (typically
	// "tenant_id"). When non-empty, every junction statement quarry emits —
	// filter, facet, include and relation patch — binds it to the caller's
	// tenant, and a builder without a bound tenant fails closed unless the
	// caller opts into unscoped relations explicitly. Empty
	// means the junction is not tenant-scoped (a globally shared table).
	TenantColumn string

	// DeletedColumn is JoinTable's soft-delete column: a row with it set
	// is not related.
	DeletedColumn string

	// TargetTable, when set, is the target table a many-to-many joins
	// through its pair table (on the AND of TargetTable.TargetKeys[i] =
	// JoinTable.TargetColumns[i]) so predicates reach the target's columns;
	// TargetTenant and TargetDeleted scope its rows as TenantColumn and
	// DeletedColumn scope JoinTable's. Empty for a pair table compared by
	// key alone.
	TargetTable   string
	TargetKeys    []string
	TargetTenant  string
	TargetDeleted string

	// Policy scopes the related target rows by the server's policy for the
	// target table instead of the tenant column.
	Policy bool

	// OnDelete is what deleting an owner does to a has-many's rows:
	// DeleteRestrict unless the relation declares another; zero for any
	// other kind. The schema must carry it out, the default as a declared
	// rule; OnDeleteDeclared reports one the relation declares.
	OnDelete         DeleteRule
	OnDeleteDeclared bool

	// SetNull are the ones of SourceColumns a DeleteSetNull rule may set to
	// NULL: those that can hold it, but the related row's tenant column. A
	// foreign key that clears another does not carry the rule out. Empty for
	// any other rule.
	SetNull []string

	// Unenforced reports a belongs-to whose schema holds no foreign key of
	// it (quarry.Unenforced), so a row may name no target row. Inverse
	// reports a belongs-to whose model declares the has-many over the same
	// columns, whose OnDelete decides what deleting a target row does to
	// the rows naming it. Both are false for any other kind.
	Unenforced bool
	Inverse    bool
}

// DefaultPrimaryKey is the key column of a resource, or a relation's owner,
// that declares none.
const DefaultPrimaryKey = "id"

// OwnerColumns are OwnerKey, or DefaultPrimaryKey alone when it is empty.
func (r *RelationSchema) OwnerColumns() []string {
	if len(r.OwnerKey) == 0 {
		defaultKey := []string{DefaultPrimaryKey}
		return defaultKey
	}
	return r.OwnerKey
}

// Clone is a copy of r sharing none of its column lists; nil for nil.
func (r *RelationSchema) Clone() *RelationSchema {
	if r == nil {
		return nil
	}
	out := *r
	out.SourceColumns = slices.Clone(r.SourceColumns)
	out.TargetColumns = slices.Clone(r.TargetColumns)
	out.OwnerKey = slices.Clone(r.OwnerKey)
	out.TargetKeys = slices.Clone(r.TargetKeys)
	out.SourceTypes = slices.Clone(r.SourceTypes)
	out.TargetTypes = slices.Clone(r.TargetTypes)
	out.SetNull = slices.Clone(r.SetNull)
	relationSchema := &out
	return relationSchema
}

// NamedKey are the positions in TargetColumns of the columns requests and
// responses name a related row by: all of them but TargetKeyTenant's.
func (r *RelationSchema) NamedKey() []int {
	named := make([]int, 0, len(r.TargetColumns))
	for i, c := range r.TargetColumns {
		if r.TargetKeyTenant != "" && c == r.TargetKeyTenant {
			continue
		}
		named = append(named, i)
	}
	return named
}

// RelatedTable is the table whose rows a relation's nested predicates test:
// TargetTable through a pair table, else JoinTable itself.
func (r *RelationSchema) RelatedTable() string {
	if r.TargetTable != "" {
		return r.TargetTable
	}
	return r.JoinTable
}

// Check refuses a relation whose column lists cannot pair: no source or
// target column, a source list of another length than the owner key, a
// target key of another length than the target columns, a list naming a
// column twice, a name that is no SQL identifier, or a TargetKeyTenant that
// is no tenant column of the key or leaves nothing to name a row by; and
// one whose key columns are not each typed by a scalar (SourceTypes,
// TargetTypes). Every statement builder checks a relation before writing
// it, since the names reach SQL verbatim and the types decide how it
// compares the columns.
func (r *RelationSchema) Check() error {
	err := r.checkColumns()
	if err != nil {
		return err
	}
	types := []struct {
		name    string
		columns []string
		types   []TypeInfo
	}{{"source", r.SourceColumns, r.SourceTypes}, {"target", r.TargetColumns, r.TargetTypes}}
	for _, l := range types {
		if len(l.types) != len(l.columns) {
			err = fmt.Errorf("relation %s types %d of its %d %s columns (%s)", r.JoinTable, len(l.types), len(l.columns), l.name, strings.Join(l.columns, ", "))
			return err
		}
		for i, t := range l.types {
			if !IsKeyType(t.Type) {
				err = fmt.Errorf("relation %s: %s column %s is %s; a relation correlates on scalar keys", r.JoinTable, l.name, l.columns[i], t.Type)
				return err
			}
		}
	}
	return nil
}

// checkColumns is Check of the column lists alone.
func (r *RelationSchema) checkColumns() error {
	if !IsIdentifier(r.JoinTable) {
		err := fmt.Errorf("relation table %q is not a SQL identifier", r.JoinTable)
		return err
	}
	lists := []struct {
		name    string
		columns []string
	}{{"source", r.SourceColumns}, {"target", r.TargetColumns}, {"owner key", r.OwnerColumns()}, {"target key", r.TargetKeys}}
	for _, l := range lists {
		for i, c := range l.columns {
			if !IsIdentifier(c) {
				err := fmt.Errorf("relation %s: %s column %q is not a SQL identifier", r.JoinTable, l.name, c)
				return err
			}
			if slices.Contains(l.columns[:i], c) {
				err := fmt.Errorf("relation %s: %s columns name %q twice", r.JoinTable, l.name, c)
				return err
			}
		}
	}
	switch {
	case len(r.SourceColumns) == 0 || len(r.TargetColumns) == 0:
		err := fmt.Errorf("relation %s names no source or no target column", r.JoinTable)
		return err
	case len(r.SourceColumns) != len(r.OwnerColumns()):
		err := fmt.Errorf("relation %s: source columns (%s) do not pair with the owner key (%s)",
			r.JoinTable, strings.Join(r.SourceColumns, ", "), strings.Join(r.OwnerColumns(), ", "))
		return err
	case r.TargetTable != "" && len(r.TargetKeys) != len(r.TargetColumns):
		err := fmt.Errorf("relation %s: target columns (%s) do not pair with %s's key (%s)",
			r.JoinTable, strings.Join(r.TargetColumns, ", "), r.TargetTable, strings.Join(r.TargetKeys, ", "))
		return err
	}
	err := r.checkTargetKeyTenant()
	return err
}

// checkTargetKeyTenant refuses a TargetKeyTenant that does not hold the
// tenant a statement holds the related rows to, so no key is named without
// a column the scope leaves open, and one that is the whole key.
func (r *RelationSchema) checkTargetKeyTenant() error {
	if r.TargetKeyTenant == "" {
		return nil
	}
	i := slices.Index(r.TargetColumns, r.TargetKeyTenant)
	tenant := i >= 0 && r.TargetKeyTenant == r.TenantColumn
	if r.TargetTable != "" {
		tenant = i >= 0 && r.TargetTenant != "" && r.TargetKeys[i] == r.TargetTenant
	}
	if !tenant {
		err := fmt.Errorf("relation %s: target key tenant %q is not the tenant column of the target key (%s)", r.JoinTable, r.TargetKeyTenant, strings.Join(r.TargetColumns, ", "))
		return err
	}
	if len(r.TargetColumns) == 1 {
		err := fmt.Errorf("relation %s: target key tenant %q is the whole target key", r.JoinTable, r.TargetKeyTenant)
		return err
	}
	return nil
}

// CheckPairs refuses a pair table whose pairs no insert can write: one that
// names a column for two of a pair's parts, the owner's key, the related
// row's key and the tenant, which then may hold two values. The tenant
// alone may share its column with a key, and both keys theirs: with the
// owner's where that is the owner's tenant column, ownerTenant, and with
// the target's where that is TargetTenant, each the tenant the pair is
// written for.
func (r *RelationSchema) CheckPairs(ownerTenant string) error {
	owner := r.OwnerColumns()
	targetsTenant := func(i int) bool {
		tenant := r.TargetTable != "" && r.TargetTenant != "" && r.TargetKeys[i] == r.TargetTenant
		return tenant
	}
	for i, c := range r.SourceColumns {
		ownersTenant := ownerTenant != "" && owner[i] == ownerTenant
		if c == r.TenantColumn && !ownersTenant {
			err := fmt.Errorf("pair table %s holds both its tenant and the owner's %s in %s, which may differ: give each a column", r.JoinTable, owner[i], c)
			return err
		}
		target := slices.Index(r.TargetColumns, c)
		if target >= 0 && (!ownersTenant || !targetsTenant(target)) {
			err := fmt.Errorf("pair table %s holds both the owner's %s and a key of the related row in %s, which may differ: give each a column", r.JoinTable, owner[i], c)
			return err
		}
	}
	for i, c := range r.TargetColumns {
		if c == r.TenantColumn && !targetsTenant(i) {
			err := fmt.Errorf("pair table %s holds both its tenant and a key of the related row in %s, which may differ: give each a column", r.JoinTable, c)
			return err
		}
	}
	return nil
}

// KeyColumn is one side of an equality of key columns a statement renders,
// such as a junction's column and its target's key: the column as the
// database's catalog declares it, Column of Table, and Expr, the SQL that
// reads it there, through an alias or a subquery's projection of it. A
// side no column holds, a bound value's, names no Table.
type KeyColumn struct {
	Table, Column string
	Expr          string
}

// PairRows is what a relation insert without a target table selects its
// pairs from: every owner key crossed with every value key, each set bound
// as one parameter and read back as rows (a dialect's RelationRows).
type PairRows struct {
	// Sources and Targets are the expressions the select list writes the
	// pair table's source and target columns from, in column order, and
	// Tenant its tenant column's: empty when the pairs carry no tenant.
	// The insert repeats each in a subquery correlated with From, which
	// skips a pair the table holds under another spelling of its keys, so
	// each must read the same there: columns of From's items, or
	// expressions over them whose placeholders are numbered ones, which a
	// repetition binds once.
	Sources, Targets []string
	Tenant           string
	// From is the FROM clause, its leading space included.
	From string
	// Where are the conditions the select needs whatever the statement
	// adds, ANDed before its own: SQLite's true, which parts an upsert's ON
	// CONFLICT from a join's ON.
	Where []string
}

// PairTenant is the tenant a relation insert writes its pairs for: Value,
// as a statement binds a parameter.
type PairTenant struct {
	Value any
}

// ParseRelationTag parses a `relation:"…"` struct-tag value into a
// RelationSchema. The tag format is positional with optional trailing
// fields:
//
//	relation:"<junction>,<src>,<tgt>[,<pk>[,<tenant_col>]]"
//
// A key of several columns joins them with `+` within its part, in key
// order: <src> and <pk> pair by position, and <tgt> names each column of
// the target key.
//
// Examples:
//
//	relation:"widget_tags,widget_id,tag_id"                     // 3-arg
//	relation:"widget_tags,widget_id,tag_id,id"                  // 4-arg, explicit pk
//	relation:"widget_tags,widget_id,tag_id,id,tenant_id"        // 5-arg, tenant-scoped
//	relation:"system_tags,id,tag_id,id,-"                       // 5-arg, explicit no-tenant
//	relation:"stock_tags,warehouse_id+sku,tag_id,warehouse_id+sku" // composite owner key
//	relation:"stock_tags,tag_id,warehouse_id+sku"               // composite target key
//
// Every part must be a plain SQL identifier, or identifiers joined by `+`:
// the values are emitted into SQL verbatim, so a malformed tag fails at
// schema generation, not in a query.
func ParseRelationTag(tag string) (*RelationSchema, error) {
	parts := strings.Split(tag, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	if len(parts) < 3 {
		err := fmt.Errorf("relation tag requires at least 3 parts: join_table,source_column,target_column")
		return nil, err
	}
	if len(parts) > 5 {
		err := fmt.Errorf("relation tag has %d parts; expected at most 5 (<junction>,<src>,<tgt>[,<pk>[,<tenant_col>]])", len(parts))
		return nil, err
	}
	columns := func(part string) []string {
		names := strings.Split(part, "+")
		for i := range names {
			names[i] = strings.TrimSpace(names[i])
		}
		return names
	}
	rel := &RelationSchema{
		JoinTable:     parts[0],
		SourceColumns: columns(parts[1]),
		TargetColumns: columns(parts[2]),
		OwnerKey:      []string{DefaultPrimaryKey},
	}
	if len(parts) > 3 && parts[3] != "" {
		rel.OwnerKey = columns(parts[3])
	}
	if len(parts) > 4 && parts[4] != "-" {
		rel.TenantColumn = parts[4]
	}
	// In the tag's own order, so a tag with several bad parts always reports
	// the first.
	if !IsIdentifier(rel.JoinTable) {
		err := fmt.Errorf("relation tag junction %q is not a SQL identifier", rel.JoinTable)
		return nil, err
	}
	for _, part := range []struct {
		name    string
		columns []string
	}{{"source column", rel.SourceColumns}, {"target column", rel.TargetColumns}, {"primary key", rel.OwnerKey}} {
		for _, c := range part.columns {
			if !IsIdentifier(c) {
				err := fmt.Errorf("relation tag %s %q is not a SQL identifier", part.name, c)
				return nil, err
			}
		}
	}
	if rel.TenantColumn != "" && !IsIdentifier(rel.TenantColumn) {
		err := fmt.Errorf("relation tag tenant column %q is not a SQL identifier", rel.TenantColumn)
		return nil, err
	}
	if len(rel.SourceColumns) != len(rel.OwnerKey) {
		err := fmt.Errorf("relation tag source columns %s do not pair with primary key %s: %d and %d columns",
			parts[1], strings.Join(rel.OwnerKey, "+"), len(rel.SourceColumns), len(rel.OwnerKey))
		return nil, err
	}
	// The struct the tag is on types the columns (SchemaGenerator.RelationTag).
	err := rel.checkColumns()
	if err != nil {
		err = fmt.Errorf("relation tag: %w", err)
		return nil, err
	}
	return rel, nil
}

// RelationTag reads field's `relation:"…"` tag (ParseRelationTag) and types
// its columns from fields, the struct field is on: each source column as
// the field holding the owner key column it pairs with (FieldType), and the
// target key from field, a slice of target keys: one column as the slice's
// element, a database enum's when field declares one (StorageEnum),
// several each as the field of the element struct holding it
// (RelationTargetFields). A column typed by no scalar (IsKeyType) is
// refused, naming it.
func (g *SchemaGenerator) RelationTag(fields *StructFields, field *Field) (*RelationSchema, error) {
	rel, err := ParseRelationTag(field.tags.Relation)
	if err != nil {
		return nil, err
	}
	rel.SourceTypes = make([]TypeInfo, len(rel.SourceColumns))
	for i, column := range rel.OwnerColumns() {
		owner, ok, err := g.columnField(fields, column)
		if err != nil {
			err = fmt.Errorf("relation tag primary key %s: %w", column, err)
			return nil, err
		}
		if !ok {
			err = fmt.Errorf("relation tag primary key %s is no column of %s; the field holding it types the key", column, gowalker.TypeText(fields.typ))
			return nil, err
		}
		rel.SourceTypes[i], err = g.FieldType(owner)
		if err != nil {
			err = fmt.Errorf("relation tag primary key %s: %w", column, err)
			return nil, err
		}
	}
	elem, err := relationElem(field)
	if err != nil {
		return nil, err
	}
	if len(rel.TargetColumns) == 1 {
		target := TypeOf(elem)
		if field.dbEnum != nil {
			target.SQLType, target.Enum = SQLEnum, field.dbEnum
		}
		rel.TargetTypes = []TypeInfo{target}
	} else {
		if field.dbEnum != nil {
			err := fmt.Errorf("relation tag: storage:%q declares one target column a database enum; a key of several columns declares each column's on the field holding it", StorageEnum)
			return nil, err
		}
		targets, err := g.RelationTargetFields(field, rel)
		if err != nil {
			return nil, err
		}
		rel.TargetTypes = make([]TypeInfo, len(targets))
		for i, target := range targets {
			rel.TargetTypes[i], err = g.FieldType(target)
			if err != nil {
				err = fmt.Errorf("relation tag target column %s: %w", rel.TargetColumns[i], err)
				return nil, err
			}
		}
	}
	err = rel.Check()
	if err != nil {
		err = fmt.Errorf("relation tag: %w", err)
		return nil, err
	}
	return rel, nil
}

// RelationTargetFields are the fields holding the columns of rel's target
// key, of several columns, in key order: the fields of the struct field's
// slice holds, each found by its column (FieldColumn), as the owner's
// struct holds the owner key. A key of one column is the slice's element
// itself and has none. A target column no field holds is refused, naming
// it.
func (g *SchemaGenerator) RelationTargetFields(field *Field, rel *RelationSchema) ([]*Field, error) {
	if len(rel.TargetColumns) == 1 {
		return nil, nil
	}
	elem, err := relationElem(field)
	if err != nil {
		return nil, err
	}
	key := strings.Join(rel.TargetColumns, "+")
	matched := elem.Kind() != reflect.Struct || IsKeyType(TypeOf(elem).Type)
	if matched {
		err = fmt.Errorf("relation tag target key %s has %d columns; the field holds %s, not a struct holding a field per column", key, len(rel.TargetColumns), gowalker.TypeText(elem))
		return nil, err
	}
	walk, err := g.StructFields(elem)
	if err != nil {
		err = fmt.Errorf("relation tag target key %s: %w", key, err)
		return nil, err
	}
	out := make([]*Field, len(rel.TargetColumns))
	for i, column := range rel.TargetColumns {
		target, ok, err := g.columnField(walk, column)
		if err != nil {
			err = fmt.Errorf("relation tag target column %s: %w", column, err)
			return nil, err
		}
		if !ok {
			err = fmt.Errorf("relation tag target column %s is no column of %s; the field holding it types the column", column, gowalker.TypeText(elem))
			return nil, err
		}
		out[i] = target
	}
	return out, nil
}

// relationElem is the element type of a relation field, a slice of target
// keys.
func relationElem(field *Field) (reflect.Type, error) {
	keys := field.typ
	for keys.Kind() == reflect.Pointer {
		keys = keys.Elem()
	}
	matched := keys.Kind() != reflect.Slice || keys.Elem().Kind() == reflect.Uint8
	if matched {
		err := fmt.Errorf("relation tag: the field is %s; a relation's field is a slice of target keys", gowalker.TypeText(field.typ))
		return nil, err
	}
	elem := keys.Elem()
	return elem, nil
}

// columnField is the field of fields holding column, a relation's field
// aside.
func (g *SchemaGenerator) columnField(fields *StructFields, column string) (*Field, bool, error) {
	for _, f := range fields.fields {
		if f.tags.Relation != "" {
			continue
		}
		c, ok, err := g.FieldColumn(f)
		if err != nil {
			return nil, false, err
		}
		if ok && c == column {
			return f, true, nil
		}
	}
	return nil, false, nil
}

// IsIdentifier reports whether s is a plain SQL identifier
// ([A-Za-z_][A-Za-z0-9_]*): the names quarry accepts for tables and columns.
// It does not say a name is no reserved word; every statement quotes the
// names it writes (Dialect.QuoteIdent), so a reserved or mixed-case name
// reads the column spelt exactly so.
func IsIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '_', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}
