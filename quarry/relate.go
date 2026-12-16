package quarry

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/patch"
)

func (r *declaration) columnType(name string) (reflect.Type, bool) {
	t, ok := r.tableColumns[name]
	return t, ok
}

// columnWire is the wire form of the field holding column (core.Field.Wire).
func (r *declaration) columnWire(name string) core.Wire {
	f, ok := r.columnFields[name]
	if ok {
		columnWire := f.Wire()
		return columnWire
	}
	return ""
}

// Relation is a relation to declare: HasMany, BelongsTo or ManyToMany,
// named on its owner in a Model (Related).
type Relation struct {
	singleValues

	kind       core.RelationKind
	target     AnyDefinition
	foreignKey []string
	references []string
	through    Junction
	policy     bool
	indexed    bool
	includable bool
	facetable  bool
	writable   bool
	expandable bool
	// onDelete is the declared OnDelete, zero for none.
	onDelete core.DeleteRule
	// unenforced is Unenforced's.
	unenforced bool
	// expandLimit is the most related rows an expansion carries per owner
	// (ExpandLimit); nil is DefaultExpandLimit.
	expandLimit *int
	// label and description are the relation field's discovery metadata,
	// as the label and description tags are a column's.
	label, description string
}

// RelationOption configures a Relation. Each is given once: NewModel
// refuses a second, as Define refuses a ResourceOption that sets one value
// twice.
type RelationOption func(*Relation)

// KeyColumns names the columns a relation correlates a key on: one
// column's name, or a key of several columns' names in key order.
type KeyColumns interface{ ~string | ~[]string }

// columnNames is columns as a list of names.
func columnNames[K KeyColumns](columns K) []string {
	v := reflect.ValueOf(columns)
	kind := v.Kind()
	if kind == reflect.String {
		names := []string{v.String()}
		return names
	}
	out := make([]string, v.Len())
	for i := range out {
		out[i] = v.Index(i).String()
	}
	return out
}

// Junction is a many-to-many's pair table: Source holds the owner's key,
// Target the target's, each a column per key column in key order, and
// Tenant (optional) the tenant of each pair. Either list may leave out the
// column that pairs with its key's tenant column: Tenant holds it.
type Junction struct {
	Table          string
	Source, Target []string
	Tenant         string
}

// Through names a many-to-many's pair table and its owner and target key
// columns: a column each for one-column keys, a list in key order for a
// key of several.
func Through[S, T KeyColumns](table string, source S, target T) Junction {
	junction := Junction{Table: table, Source: columnNames(source), Target: columnNames(target)}
	return junction
}

// HasMany relates each owner to the target rows whose foreignKey holds the
// owner's key (devices have commands: commands.device_id); a key of
// several columns takes a foreign key of as many, paired in key order,
// which may leave out the one that pairs the two tables' tenant columns.
func HasMany[K KeyColumns](target AnyDefinition, foreignKey K, opts ...RelationOption) Relation {
	hasMany := newRelation(core.HasMany, target, columnNames(foreignKey), opts)
	return hasMany
}

// BelongsTo relates each owner to the target row its foreignKey columns
// name (a command belongs to a device: commands.device_id); a target key
// of several columns takes a foreign key of as many, paired in key order,
// which may leave out the one that pairs the two tables' tenant columns.
func BelongsTo[K KeyColumns](target AnyDefinition, foreignKey K, opts ...RelationOption) Relation {
	belongsTo := newRelation(core.BelongsTo, target, columnNames(foreignKey), opts)
	return belongsTo
}

// ManyToMany relates owners and targets through a pair table.
func ManyToMany(target AnyDefinition, through Junction, opts ...RelationOption) Relation {
	r := newRelation(core.ManyToMany, target, nil, opts)
	r.through = through
	return r
}

func newRelation(kind core.RelationKind, target AnyDefinition, fk []string, opts []RelationOption) Relation {
	r := Relation{kind: kind, target: target, foreignKey: fk}
	for _, opt := range opts {
		opt(&r)
	}
	return r
}

// References names the columns a foreign key holds when they are not the
// referenced resource's key: the owner's for a has-many, the target's for a
// belongs-to, paired with the foreign key's columns in order.
func References(columns ...string) RelationOption {
	references := func(r *Relation) {
		r.set("the referenced columns", "References("+quotedList(columns)+")")
		r.references = slices.Clone(columns)
	}
	return references
}

// PolicyScoped holds the related rows to the server's policy for the target
// table (Scope.Related) instead of the request's tenant: a relation to rows
// another tenant shares, such as platform-wide device types.
func PolicyScoped() RelationOption {
	policyScoped := func(r *Relation) {
		r.set("whose scope holds the related rows", "PolicyScoped()")
		r.policy = true
	}
	return policyScoped
}

// Indexed declares that an index leads with the correlation columns — the
// has-many's foreign key, or the pair table's owner columns — so the
// relation costs as an indexed field. A belongs-to correlates on the
// target's key and is always indexed.
func Indexed() RelationOption {
	indexed := func(r *Relation) {
		r.set("whether an index serves the relation", "Indexed()")
		r.indexed = true
	}
	return indexed
}

// Includable lets a list include the related rows' keys (`include=name`):
// a has-many's children, a many-to-many's targets, as visible to the
// request. A belongs-to's key is the owner's own foreign-key column.
func Includable() RelationOption {
	includable := func(r *Relation) {
		r.set("whether a list includes the relation", "Includable()")
		r.includable = true
	}
	return includable
}

// Facetable lets a list count its rows per related key (`facets=name`):
// distinct owners per visible child or target. A belongs-to facets through
// its foreign-key column.
func Facetable() RelationOption {
	facetable := func(r *Relation) {
		r.set("whether a list facets the relation", "Facetable()")
		r.facetable = true
	}
	return facetable
}

// DefaultExpandLimit is the most related rows an expansion of a relation
// carries per owner (ExpandLimit overrides it): fewer than an include's
// DefaultMaxIncludePerRelation keys, as a row weighs more than its key.
const DefaultExpandLimit = 20

// Expandable lets a list carry the related rows beside their keys
// (`expand=name`, ListRequest.Expand): a has-many's children, a
// many-to-many's targets or a belongs-to's target, as visible to the
// request, each the target resource's row under the relation's own field
// mask (`fields[name]=…`). The page's _relations name each owner's related
// keys, a belongs-to's included, capped at ExpandLimit an owner and at the
// owner's share of the rows a page expands (MaxExpandRows), and _expanded
// holds the rows they name, once each. An expansion is one hop: the rows
// carry no includes or expansions of their own. A belongs-to expands
// through its target's key, which its foreign key must reference.
func Expandable() RelationOption {
	expandable := func(r *Relation) {
		r.set("whether a list expands the relation", "Expandable()")
		r.expandable = true
	}
	return expandable
}

// ExpandLimit caps the related rows an Expandable relation's expansion
// carries per owner at n, which is positive; the default is
// DefaultExpandLimit.
func ExpandLimit(n int) RelationOption {
	expandLimit := func(r *Relation) {
		r.set("the expansion's limit", fmt.Sprintf("ExpandLimit(%d)", n))
		r.expandLimit = &n
	}
	return expandLimit
}

// Writable lets a patch change a many-to-many's membership (replace, add,
// remove of target keys): pairs are made only with targets the request may
// relate, and removed only from them. A pair is written as its key columns
// and tenant alone: any other column of the pair table takes its default.
func Writable() RelationOption {
	writable := func(r *Relation) {
		r.set("whether a patch writes the memberships", "Writable()")
		r.writable = true
	}
	return writable
}

// DeleteRule is what deleting an owner does to the rows of its has-many
// relation (OnDelete).
type DeleteRule = core.DeleteRule

// The rules OnDelete declares.
const (
	// Restrict refuses to delete an owner while a row of the relation holds
	// its key: the default, as a foreign key's NO ACTION is.
	Restrict = core.DeleteRestrict
	// Cascade deletes the rows that hold a deleted owner's key, and does
	// to their own relations' rows what deleting them does.
	Cascade = core.DeleteCascade
	// SetNull sets the foreign key of the rows that hold a deleted owner's
	// key to NULL, but their tenant column, which they keep; a column
	// beside it must hold NULL.
	SetNull = core.DeleteSetNull
	// Orphan leaves the rows that hold a deleted owner's key as they are:
	// a relation the schema enforces no foreign key of.
	Orphan = core.DeleteOrphan
)

// OnDelete declares what a hard delete of an owner does to the rows of
// its has-many relation: Restrict (the default), Cascade, SetNull or
// Orphan. A soft delete changes no related row, as an update does not.
// The schema carries the rule out, and the catalog check holds it to the
// rule, the default included: Restrict, Cascade and SetNull need an
// enforced foreign key from the relation's columns to the owner's whose ON
// DELETE carries it out, and Orphan none. A foreign key that restricts the delete fails it
// with a *ConstraintError of kind ConstraintReference.
func OnDelete(rule DeleteRule) RelationOption {
	onDelete := func(r *Relation) {
		r.set("what a delete of the owner does", "OnDelete("+deleteRuleName(rule)+")")
		r.onDelete = rule
	}
	return onDelete
}

// Unenforced declares a belongs-to whose schema holds no foreign key of
// it, as OnDelete(Orphan) declares a has-many's: a row may name a target
// row that does not exist, or one of another tenant, on every provider.
// A belongs-to without it is enforced: the catalog check requires its
// foreign key, which refuses a write whose row names no target row, or,
// when both tables are tenant-scoped, a row of another tenant (a
// *ConstraintError of kind ConstraintReference, E2099), and restricts a
// delete of a target row others name. NewModel
// refuses it on a has-many or a many-to-many, and a has-many over the
// same columns whose OnDelete disagrees: Orphan with an enforced
// belongs-to, or another rule with an Unenforced one.
func Unenforced() RelationOption {
	unenforced := func(r *Relation) {
		r.set("whether the schema enforces the relation", "Unenforced()")
		r.unenforced = true
	}
	return unenforced
}

// Describe gives the relation field the label and description schema
// discovery serves for it, as the `label` and `description` tags do for a
// column's field.
func Describe(label, description string) RelationOption {
	describe := func(r *Relation) {
		r.set("the label and description", fmt.Sprintf("Describe(%q, %q)", label, description))
		r.label, r.description = label, description
	}
	return describe
}

// relatedField is a relation a model declares on an owner, checked: its
// filter field, its membership path when Writable, and what adds its edge
// to the tenant graph.
type relatedField struct {
	field      *filter.FieldSchema
	membership *patch.PathSchema
	addEdge    func()
}

// relation checks rel, named name, as a relation of r to target (both a
// model's declarations, Related) and returns what declares it; nothing
// changes until the model adds it. Requests filter by it with the
// target's own filter (`$some`, `$none`, `$is`, `$is_not`) or by the
// target's key; the target's computed columns (ReadExpr) compile there as
// the target's expressions. Columns are checked against both
// declarations' types, and the tenant columns r and every resource
// relating to it then reach, at any depth, against each other (owner and
// to are their tenant nodes): one request binds one tenant to all of them.
func (r *declaration) relation(name string, rel Relation, target *declaration, owner, to *tenantNode) (*relatedField, error) {
	if !core.IsIdentifier(name) {
		err := fmt.Errorf("quarry: %s: relation name %q is not an identifier", r.table, name)
		return nil, err
	}
	if rel.repeated != nil {
		err := fmt.Errorf("quarry: %s: relation %q: %w", r.table, name, rel.repeated)
		return nil, err
	}
	fs := r.filterSchema
	_, ok := fs.Fields[name]
	if ok {
		err := fmt.Errorf("quarry: %s: relation %q names an existing field", r.table, name)
		return nil, err
	}
	_, ok = fs.SystemFields[name]
	if ok {
		err := fmt.Errorf("quarry: %s: relation %q names a system field", r.table, name)
		return nil, err
	}
	// Refused here rather than as ambiguous later: a relation under a name
	// policies already resolve would change what those policies constrain.
	_, ok, _ = fs.PolicyField(name)
	if ok {
		err := fmt.Errorf("quarry: %s: relation %q is a name server policies resolve (filter.ResourceSchema.PolicyField)", r.table, name)
		return nil, err
	}
	rs, err := r.relationSchema(name, rel, target)
	if err != nil {
		return nil, err
	}
	err = r.checkRelationKeys(name, rs, target)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", r.table, err)
		return nil, err
	}
	// The source columns hold the owner's columns, the target columns the
	// target's key, each in its column's type.
	rs.SourceTypes = make([]core.TypeInfo, len(rs.SourceColumns))
	for i, c := range rs.OwnerColumns() {
		rs.SourceTypes[i] = r.columnTypeInfo(c)
	}
	rs.TargetTypes = make([]core.TypeInfo, len(rs.TargetColumns))
	for i, c := range target.pk {
		rs.TargetTypes[i] = target.columnTypeInfo(c)
	}
	err = rs.Check()
	if err != nil {
		err = fmt.Errorf("quarry: %s: relation %q: %w", r.table, name, err)
		return nil, err
	}
	for _, c := range rs.OwnerColumns() {
		if r.computed(c) {
			err = computedCorrelation(name, c)
			err = fmt.Errorf("quarry: %s: %w", r.table, err)
			return nil, err
		}
	}
	if rel.kind != core.ManyToMany {
		for _, c := range rs.SourceColumns {
			if target.computed(c) {
				err = fmt.Errorf("quarry: %s: relation %q correlates on %s's computed column %q", r.table, name, target.table, c)
				return nil, err
			}
		}
	}
	if rel.includable && rel.kind == core.BelongsTo {
		err = fmt.Errorf("quarry: %s: relation %q: a belongs-to's key is the owner's foreign key; it is not included", r.table, name)
		return nil, err
	}
	matched := rel.includable && !slices.Equal(rs.OwnerColumns(), r.pk)
	if matched {
		err = fmt.Errorf("quarry: %s: relation %q: an include groups related keys by the owner's key (%s), and the relation correlates on %s",
			r.table, name, strings.Join(r.pk, ", "), strings.Join(rs.OwnerColumns(), ", "))
		return nil, err
	}
	matched = rel.facetable && (rel.kind == core.BelongsTo || !slices.Equal(rs.OwnerColumns(), r.pk))
	if matched {
		err = fmt.Errorf("quarry: %s: relation %q: a facet counts owners per key of a relation on the owner's key; facet a belongs-to by its foreign-key column", r.table, name)
		return nil, err
	}
	err = r.checkExpandable(name, rel, rs, target)
	if err != nil {
		return nil, err
	}
	enforced := rel.kind == core.BelongsTo && !rel.unenforced
	// A reference within one tenant pairs the tenant columns too
	// (backend.Reference.Tenant), so the key its foreign key references
	// may hold the target's tenant column.
	referencedTenant := ""
	if r.tenant != "" {
		referencedTenant = rs.TenantColumn
	}
	if enforced && !target.holdsUnique(rs.SourceColumns, referencedTenant) {
		err = fmt.Errorf("quarry: %s: relation %q references %s (%s), which is neither its key nor a unique constraint it declares (Unique)%s; a foreign key references a unique key: declare it, or declare the relation Unenforced",
			r.table, name, target.table, strings.Join(rs.SourceColumns, ", "), withTenantText(referencedTenant))
		return nil, err
	}
	if rel.writable {
		if rel.kind != core.ManyToMany {
			err = fmt.Errorf("quarry: %s: relation %q: only a many-to-many's membership is written through its owner; a belongs-to writes its foreign-key column", r.table, name)
			return nil, err
		}
		if rs.TenantColumn != "" && r.tenant == "" && rs.TargetTenant == "" {
			err = fmt.Errorf("quarry: %s: relation %q: the pair table's tenant cannot be taken from the owner or the target", r.table, name)
			return nil, err
		}
		err = rs.CheckPairs(r.tenant)
		if err != nil {
			err = fmt.Errorf("quarry: %s: relation %q: %w", r.table, name, err)
			return nil, err
		}
		for _, schema := range []*patch.PatchSchema{r.patchSchema, r.serverPatchSchema, r.createSchema} {
			_, taken := schema.Path(core.FormatPointer(name))
			if taken {
				err = fmt.Errorf("quarry: %s: relation %q names an existing patch path", r.table, name)
				return nil, err
			}
		}
	}
	// The relation's keys are the target's key, without the tenant column
	// the request's tenant fills (core.RelationSchema.NamedKey), in its
	// columns' types and wire forms: the filter shorthands and the
	// membership patch both take them so.
	named := rs.NamedKey()
	keys := make([]patch.RelationKey, len(named))
	for i, at := range named {
		c := target.pk[at]
		typ, _ := target.columnType(c)
		keys[i] = patch.RelationKey{Type: typ, Wire: target.columnWire(c)}
	}
	declared := &relatedField{}
	if rel.writable {
		declared.membership, err = patch.RelationPath(rs, keys...)
		if err != nil {
			err = fmt.Errorf("quarry: %s: relation %q: %w", r.table, name, err)
			return nil, err
		}
	}
	err = r.checkRelation(name, rs, target, rel.includable || rel.facetable || rel.expandable)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", r.table, err)
		return nil, err
	}
	field := &filter.FieldSchema{
		ExternalName:     name,
		AllowedOperators: relationOperators(rel.kind, len(keys)),
		Indexed:          rel.indexed || rel.kind == core.BelongsTo,
		Includable:       rel.includable,
		Facetable:        rel.facetable,
		Expandable:       rel.expandable,
		ExpandLimit:      rel.limitOfExpansion(),
		Label:            rel.label,
		Description:      rel.description,
		Relation:         rs,
		// The target's own filter schema, not a copy: a relation filters
		// its target with the schema the target parses with, the
		// relations the model declares on it included.
		Related:   target.filterSchema,
		RelatedBy: r.correlationFields(rs.OwnerColumns()),
	}
	if len(keys) == 1 {
		key := core.TypeOf(keys[0].Type)
		field.DataType, field.NumberKind, field.Wire = key.Type, key.NumberKind, keys[0].Wire
		// A database enum's target keys are its labels, ordered by
		// position, and a filter names no other.
		field.Enum = rs.TargetTypes[named[0]].Enum
		if field.Enum != nil {
			field.EnumValues = field.Enum.Labels()
		}
	} else {
		// A key of several columns is no one value: the field compares
		// none, and includes and facets name each key by its text.
		field.DataType = core.FieldTypeArray
	}
	// The schema with the relation, as WithPaths checks the fields it adds:
	// a parameter the endpoint reads itself may not be a flat filter on it.
	related := *fs
	related.Fields = maps.Clone(fs.Fields)
	related.Fields[name] = field
	err = r.checkQueryParams(&related)
	if err != nil {
		err = fmt.Errorf("quarry: %s: relation %q: %w", r.table, name, err)
		return nil, err
	}
	declared.addEdge, err = owner.relate(to, rel.policy)
	if err != nil {
		err = fmt.Errorf("quarry: %s: relation %q: %w", r.table, name, err)
		return nil, err
	}
	declared.field = field
	return declared, nil
}

// addRelation declares d, a relation checked by relation, named name on r:
// its membership paths, its field and its tenant edge, each added only
// once the paths are.
func (r *declaration) addRelation(name string, d *relatedField) error {
	if d.membership != nil {
		for _, schema := range []*patch.PatchSchema{r.patchSchema, r.serverPatchSchema, r.createSchema} {
			err := schema.AddPath(core.FormatPointer(name), d.membership)
			if err != nil {
				err = fmt.Errorf("quarry: %s: relation %q: %w", r.table, name, err)
				return err
			}
		}
	}
	r.filterSchema.Fields[name] = d.field
	d.addEdge()
	return nil
}

// relationOperators are the operators of a relation field of kind whose
// keys have width columns: the key comparisons, which a key of several
// columns has none of, the NULL tests, and the relation predicates.
func relationOperators(kind core.RelationKind, width int) []filter.FilterOperator {
	var ops []filter.FilterOperator
	if width == 1 {
		ops = append(ops, filter.OpEq, filter.OpNe, filter.OpIn, filter.OpNin)
	}
	ops = append(ops, filter.OpNull, filter.OpNotNull)
	if kind == core.BelongsTo {
		ops = append(ops, filter.OpIs, filter.OpIsNot)
		return ops
	}
	ops = append(ops, filter.OpSome, filter.OpNone, filter.OpEvery)
	return ops
}

// correlationFields are the owner's fields for columns, in order
// (correlationField).
func (r *declaration) correlationFields(columns []string) []*filter.FieldSchema {
	out := make([]*filter.FieldSchema, len(columns))
	for i, c := range columns {
		out[i] = r.correlationField(c)
	}
	return out
}

// correlationField is the owner's field for column: its system field, a
// filter field over the column, or one typed from T.
func (r *declaration) correlationField(column string) *filter.FieldSchema {
	fs := r.filterSchema
	systemField, ok := fs.SystemFields[column]
	if ok {
		return systemField
	}
	for _, f := range fs.Fields {
		matched := f.Relation == nil && f.Path == nil && f.RowColumn() == column
		if matched {
			return f
		}
	}
	info := r.columnTypeInfo(column)
	correlationField := &filter.FieldSchema{ExternalName: column, Table: r.table, Column: column, DataType: info.Type, NumberKind: info.NumberKind, Enum: info.Enum}
	return correlationField
}

// checkRelationKeys refuses a relation whose rows correlate on a column
// of no scalar type (core.IsKeyType), which has no equality to join by:
// each owner correlation column, each target key column and, for a
// has-many or belongs-to, each target correlation column. A has-many's or
// belongs-to's paired columns must also be of one type, a string and a
// UUID, which a string may hold, alike, or SQL could not compare them as
// the type compares. target is nil for a pair table declared by tag, whose
// target keys the field's element type declares (filter.GenerateSchema
// refuses one that is no scalar).
func (r *declaration) checkRelationKeys(name string, rs *core.RelationSchema, target *declaration) error {
	type column struct {
		table, name string
		typ         reflect.Type
		ok          bool
	}
	var columns []column
	for _, c := range rs.OwnerColumns() {
		typ, ok := r.tableColumns[c]
		columns = append(columns, column{r.table, c, typ, ok})
	}
	if target != nil {
		targetColumns := slices.Clone(target.pk)
		if rs.Kind != core.ManyToMany {
			targetColumns = append(targetColumns, rs.SourceColumns...)
		}
		for _, c := range targetColumns {
			typ, ok := target.columnType(c)
			columns = append(columns, column{target.table, c, typ, ok})
		}
	}
	for _, c := range columns {
		if !c.ok {
			err := fmt.Errorf("relation %q: %q is not a column of %s", name, c.name, c.table)
			return err
		}
		info := core.TypeOf(c.typ)
		if !core.IsKeyType(info.Type) {
			err := fmt.Errorf("relation %q: %s.%s is %s; a relation correlates on scalar keys", name, c.table, c.name, info.Type)
			return err
		}
	}
	if target == nil || rs.Kind == core.ManyToMany {
		return nil
	}
	for i, owner := range rs.OwnerColumns() {
		source := rs.SourceColumns[i]
		ownerType, _ := r.tableColumns[owner]
		sourceType, _ := target.columnType(source)
		o, s := core.TypeOf(ownerType).Type, core.TypeOf(sourceType).Type
		kind := keyKind(o)
		fieldType := keyKind(s)
		if kind != fieldType {
			err := fmt.Errorf("relation %q: %s.%s is %s and %s.%s, its pair, is %s; paired columns hold one kind of key",
				name, r.table, owner, o, target.table, source, s)
			return err
		}
	}
	return nil
}

// keyKind is the type a paired key column of type t compares as: a UUID as
// the text a string key may hold, any other type as itself.
func keyKind(t core.FieldType) core.FieldType {
	if t == core.FieldTypeUUID {
		return core.FieldTypeString
	}
	return t
}

// relationSchema checks rel's columns against r and its target t and
// describes the correlation.
func (r *declaration) relationSchema(name string, rel Relation, t *declaration) (*core.RelationSchema, error) {
	fail := func(format string, args ...any) error {
		err := fmt.Errorf("quarry: %s: relation %q: %s", r.table, name, fmt.Sprintf(format, args...))
		return err
	}
	ownerHas := func(col string) bool {
		_, ok := r.tableColumns[col]
		ownerHas := ok && core.IsIdentifier(col)
		return ownerHas
	}
	targetHas := func(col string) bool {
		_, ok := t.columnType(col)
		targetHas := ok && core.IsIdentifier(col)
		return targetHas
	}
	targetKey := slices.Clone(t.pk)
	targetTenant := t.tenant
	if rel.policy {
		targetTenant = "" // the target's policy decides its rows
	}
	// The scope's tenant names the target's, so a key leaves it out; a key
	// that is the tenant column alone has nothing else to name a row by.
	keyTenant := ""
	if targetTenant != "" && len(t.pk) > 1 && slices.Contains(t.pk, targetTenant) {
		keyTenant = targetTenant
	}

	switch rel.kind {
	case core.HasMany:
		if rel.unenforced {
			err := fail("Unenforced declares a belongs-to the schema holds no foreign key of; a has-many declares OnDelete(Orphan)")
			return nil, err
		}
		local, held := rel.references, "references"
		if len(local) == 0 {
			local, held = slices.Clone(r.pk), r.table+"'s key"
		}
		foreignKey := withKeyTenant(rel.foreignKey, targetTenant, local, r.tenant)
		err := pairColumns("foreign key", foreignKey, held, local)
		if err != nil {
			err = fail("%v", err)
			return nil, err
		}
		for _, c := range local {
			if !ownerHas(c) {
				err = fail("references %q, which is not a column of %s", c, r.table)
				return nil, err
			}
		}
		for _, c := range foreignKey {
			if !targetHas(c) {
				err = fail("foreign key %q is not a column of %s", c, t.table)
				return nil, err
			}
		}
		onDelete, declared := rel.onDelete, rel.onDelete != 0
		if !declared {
			onDelete = core.DeleteRestrict
		}
		var setNull []string
		switch onDelete {
		case core.DeleteRestrict, core.DeleteCascade, core.DeleteOrphan:
		case core.DeleteSetNull:
			setNull, err = t.setNullColumns(foreignKey)
			if err != nil {
				err = fail("OnDelete(SetNull) %v", err)
				return nil, err
			}
		default:
			err = fail("OnDelete(%s) is no rule: Restrict, Cascade, SetNull or Orphan", onDelete)
			return nil, err
		}
		relationSchema := &core.RelationSchema{
			Kind: core.HasMany, JoinTable: t.table, SourceColumns: slices.Clone(foreignKey), TargetColumns: targetKey, TargetKeyTenant: keyTenant,
			OwnerKey: local, TenantColumn: targetTenant, DeletedColumn: t.deleted, Policy: rel.policy,
			OnDelete: onDelete, OnDeleteDeclared: declared, SetNull: setNull,
		}
		return relationSchema, nil
	case core.BelongsTo:
		if rel.onDelete != 0 {
			err := fail("OnDelete declares what deleting an owner does to a has-many's rows; a belongs-to's owner is the row holding the foreign key")
			return nil, err
		}
		remote, held := rel.references, "references"
		if len(remote) == 0 {
			remote, held = slices.Clone(targetKey), t.table+"'s key"
		}
		foreignKey := withKeyTenant(rel.foreignKey, r.tenant, remote, targetTenant)
		err := pairColumns("foreign key", foreignKey, held, remote)
		if err != nil {
			err = fail("%v", err)
			return nil, err
		}
		for _, c := range foreignKey {
			if !ownerHas(c) {
				err = fail("foreign key %q is not a column of %s", c, r.table)
				return nil, err
			}
		}
		for _, c := range remote {
			if !targetHas(c) {
				err = fail("references %q, which is not a column of %s", c, t.table)
				return nil, err
			}
		}
		relationSchema := &core.RelationSchema{
			Kind: core.BelongsTo, JoinTable: t.table, SourceColumns: remote, TargetColumns: targetKey, TargetKeyTenant: keyTenant,
			OwnerKey: slices.Clone(foreignKey), TenantColumn: targetTenant, DeletedColumn: t.deleted, Policy: rel.policy,
			Unenforced: rel.unenforced,
		}
		return relationSchema, nil
	default:
		j := rel.through
		if rel.onDelete != 0 {
			err := fail("OnDelete declares what deleting an owner does to a has-many's rows; a hard delete removes a Writable many-to-many's pairs")
			return nil, err
		}
		if rel.unenforced {
			err := fail("Unenforced declares a belongs-to the schema holds no foreign key of; quarry writes a many-to-many's pairs")
			return nil, err
		}
		if len(rel.references) > 0 {
			err := fail("a many-to-many references both keys; References does not apply")
			return nil, err
		}
		for _, c := range slices.Concat([]string{j.Table}, j.Source, j.Target) {
			if !core.IsIdentifier(c) {
				err := fail("pair table %q, (%s), (%s) must be identifiers", j.Table, strings.Join(j.Source, ", "), strings.Join(j.Target, ", "))
				return nil, err
			}
		}
		if j.Tenant != "" && !core.IsIdentifier(j.Tenant) {
			err := fail("pair tenant column %q is not an identifier", j.Tenant)
			return nil, err
		}
		source := withKeyTenant(j.Source, j.Tenant, r.pk, r.tenant)
		err := pairColumns("pair table "+j.Table+"'s source", source, r.table+"'s key", r.pk)
		if err != nil {
			err = fail("%v", err)
			return nil, err
		}
		// The pair's tenant is the scope's, in its own column or the
		// owner's key's, and so is the target's.
		pairTenant := j.Tenant
		ownerTenant := slices.Index(r.pk, r.tenant)
		if pairTenant == "" && r.tenant != "" && ownerTenant >= 0 {
			pairTenant = source[ownerTenant]
		}
		pairTargets := withKeyTenant(j.Target, pairTenant, targetKey, targetTenant)
		err = pairColumns("pair table "+j.Table+"'s target", pairTargets, t.table+"'s key", targetKey)
		if err != nil && pairTenant == "" && keyTenant != "" && len(pairTargets) == len(targetKey)-1 {
			err = fmt.Errorf("%w; only a pair table that names its tenant column (Junction.Tenant) leaves %s out", err, keyTenant)
		}
		if err != nil {
			err = fail("%v", err)
			return nil, err
		}
		if keyTenant != "" {
			keyTenant = pairTargets[slices.Index(targetKey, keyTenant)]
		}
		relationSchema := &core.RelationSchema{
			Kind: core.ManyToMany, JoinTable: j.Table, SourceColumns: slices.Clone(source), TargetColumns: slices.Clone(pairTargets), TargetKeyTenant: keyTenant,
			OwnerKey: slices.Clone(r.pk), TenantColumn: j.Tenant,
			TargetTable: t.table, TargetKeys: targetKey, TargetTenant: targetTenant, TargetDeleted: t.deleted,
			Policy: rel.policy,
		}
		return relationSchema, nil
	}
}

// holdsUnique reports whether columns, in any order, are r's key or a
// unique constraint r declares over every row (Unique), alone or, when a
// reference pairs r's tenant column tenant too, with it: a key a foreign
// key can reference. A constraint among the live rows alone (LiveUnique) is
// a partial index, which no foreign key can reference.
func (r *declaration) holdsUnique(columns []string, tenant string) bool {
	withTenant := append(slices.Clone(columns), tenant)
	holds := func(unique []string) bool {
		held := backend.SameColumns(columns, unique) || (tenant != "" && backend.SameColumns(withTenant, unique))
		return held
	}
	if holds(r.pk) {
		return true
	}
	for _, u := range r.writes.uniques {
		if !u.live && holds(u.columns) {
			return true
		}
	}
	return false
}

// setNullColumns are the columns of foreignKey, r's, a SetNull rule sets to
// NULL: those whose fields can hold it, but r's tenant column, since the
// row stays its tenant's. It refuses a key that has none.
func (r *declaration) setNullColumns(foreignKey []string) ([]string, error) {
	var setNull []string
	notNull := ""
	for _, c := range foreignKey {
		typ, _ := r.columnType(c)
		switch {
		case c == r.tenant:
		case core.IsNullableType(typ):
			setNull = append(setNull, c)
		case notNull == "":
			notNull = fmt.Sprintf("sets foreign key %q of %s to NULL, which %s cannot hold", c, r.table, gowalker.TypeText(typ))
		}
	}
	switch {
	case len(setNull) > 0:
		return setNull, nil
	case notNull != "":
		err := errors.New(notNull)
		return nil, err
	}
	err := fmt.Errorf("keeps %s, %s's tenant column, and its foreign key (%s) has no other column to set to NULL", r.tenant, r.table, strings.Join(foreignKey, ", "))
	return nil, err
}

// withTenantText is how a refusal of a reference within one tenant names
// the tenant column its key may hold: empty when it holds none.
func withTenantText(tenant string) string {
	if tenant == "" {
		return ""
	}
	text := " alone or with " + tenant
	return text
}

// withKeyTenant are columns, a list that pairs by position with key, with
// the pair of key's tenant column, keyTenant, where the list leaves it out:
// tenant, the column of the list's own table that holds the tenant. Either
// is empty where the two tables' tenants need not be one.
func withKeyTenant(columns []string, tenant string, key []string, keyTenant string) []string {
	at := slices.Index(key, keyTenant)
	leftOut := tenant != "" && keyTenant != "" && at >= 0 && len(columns) > 0 && len(columns) == len(key)-1 && !slices.Contains(columns, tenant)
	if !leftOut {
		return columns
	}
	paired := slices.Insert(slices.Clone(columns), at, tenant)
	return paired
}

// pairColumns refuses columns that cannot pair by position with the key
// columns they hold: none, a name given twice, or another count.
func pairColumns(what string, columns []string, key string, keyColumns []string) error {
	if len(columns) == 0 {
		err := fmt.Errorf("%s names no column", what)
		return err
	}
	for i, c := range columns {
		if slices.Contains(columns[:i], c) {
			err := fmt.Errorf("%s names %q twice", what, c)
			return err
		}
	}
	if len(columns) != len(keyColumns) {
		err := fmt.Errorf("%s (%s) pairs by position with %s (%s), so it names as many columns",
			what, strings.Join(columns, ", "), key, strings.Join(keyColumns, ", "))
		return err
	}
	return nil
}
