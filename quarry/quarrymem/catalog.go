package quarrymem

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// ErrTableMismatch is a resource whose table disagrees with what another
// resource on the same table declared: its key, the type of a column both
// declare, or the columns of a unique constraint both name. The resource
// is refused and declares nothing.
var ErrTableMismatch = errors.New("quarrymem: resources disagree on a table")

// column is one column of a table and the type its values hold.
type column struct {
	name string
	typ  core.TypeInfo
}

// tableDef is a table's shape: its columns, the key among them, its
// unique constraints, and whether it is a relation's pair table. A
// published definition never changes; a declaration that adds a column or
// a constraint publishes a new one, and a row written before it holds the
// column as NULL. The key is fixed by the first declaration, so a table's
// rows keep their order.
type tableDef struct {
	name    string
	columns []column
	index   map[string]int
	// key are the key columns' positions in columns, in key order.
	key []int
	// uniques are the unique constraints the table's resources declare,
	// in the order they were first declared (quarry.Unique): the table
	// holds each, as a database holds the migrations' constraints, so a
	// later declaration adds to them and removes none.
	uniques []indexDef
	// foreignKeys are the indexes of the foreign keys other tables' rows
	// are found by, each set of columns once: a has-many's into the table,
	// whose OnDelete a delete of its owner carries out, and an enforced
	// belongs-to's of the table's own rows, which a delete of the row they
	// name restricts (catalogState.foreignKeys). A delete finds the rows
	// that name the rows it removes through them, in O(log n) a row,
	// rather than by a scan of the table.
	foreignKeys []indexDef
	// pair reports a pair table no resource declares, whose key is every
	// column its relations declare.
	pair bool
	// filterAt is position and typeOf columnType, bound once for every
	// filter and lookup compiled for the table's rows.
	filterAt filter.ColumnPositions
	typeOf   filter.ColumnTypes
}

func newTableDef(name string, columns []column, key []string, pair bool) (*tableDef, error) {
	def := &tableDef{name: name, index: make(map[string]int, len(columns)), pair: pair}
	def.filterAt, def.typeOf = def.position, def.columnType
	for _, c := range columns {
		at, ok := def.index[c.name]
		if ok {
			if !typesAgree(def.columns[at].typ, c.typ) {
				err := fmt.Errorf("%w: table %q: column %q is declared as %s and as %s", ErrTableMismatch, name, c.name, typeText(def.columns[at].typ), typeText(c.typ))
				return nil, err
			}
			continue
		}
		def.index[c.name] = len(def.columns)
		def.columns = append(def.columns, c)
	}
	if len(key) == 0 {
		err := fmt.Errorf("quarrymem: table %q: no key column", name)
		return nil, err
	}
	for _, k := range key {
		at, ok := def.index[k]
		if !ok {
			err := fmt.Errorf("quarrymem: table %q: key column %q is no column of the table", name, k)
			return nil, err
		}
		def.key = append(def.key, at)
	}
	return def, nil
}

// position is where a row of the table holds column c, bare or qualified
// by the table's name, as a filter reads it (record.read). A row holds no
// other table's column, and no computed one, which the provider refuses
// before anything runs.
func (d *tableDef) position(c filter.ColumnRef) (int, bool) {
	if c.Expr != "" || c.Table != "" && c.Table != d.name {
		return 0, false
	}
	at, ok := d.index[c.Column]
	return at, ok
}

// columnType is the type the table declares column c as, where position
// finds it: the type a lookup's condition compares it as, unless the
// condition types it (filter.CompileLookup).
func (d *tableDef) columnType(c filter.ColumnRef) (core.TypeInfo, bool) {
	at, ok := d.position(c)
	if !ok {
		return core.TypeInfo{}, false
	}
	typ := d.columns[at].typ
	return typ, true
}

// keyNames are the key columns, in key order.
func (d *tableDef) keyNames() []string {
	names := make([]string, len(d.key))
	for i, at := range d.key {
		names[i] = d.columns[at].name
	}
	return names
}

// keyTypes are the key columns' types, in key order.
func (d *tableDef) keyTypes() []core.TypeInfo {
	types := make([]core.TypeInfo, len(d.key))
	for i, at := range d.key {
		types[i] = d.columns[at].typ
	}
	return types
}

// typesAgree reports whether two declarations of one column store its
// values alike: the same type and element type, both or neither declared
// JSON (a Valuer's column stores its value unless it is), and a float's
// width, which the values it holds round to; or one leaves the column
// untyped (a pair table's tenant column whose owner and target hold no
// tenant). An integer's Go kind does not change what is stored, nor does a
// storage declaration the type already implies (core.SQLDate on a date).
// A database enum's labels, which order its values, agree too: both list
// them alike, or neither declares one.
func typesAgree(a, b core.TypeInfo) bool {
	if a == (core.TypeInfo{}) || b == (core.TypeInfo{}) {
		return true
	}
	ok := a.Type == b.Type && a.Elem == b.Elem && a.SQLType.IsJSON() == b.SQLType.IsJSON() && float32Column(a) == float32Column(b) &&
		a.Enum.Equal(b.Enum)
	return ok
}

// float32Column reports a column, or an array's elements, of float32
// values.
func float32Column(t core.TypeInfo) bool {
	ok := t.NumberKind == reflect.Float32
	return ok
}

func typeText(t core.TypeInfo) string {
	if t == (core.TypeInfo{}) {
		return "untyped"
	}
	text := string(t.Type)
	if t.Elem != "" {
		text += " of " + string(t.Elem)
	}
	if t.SQLType != "" {
		text += " (" + string(t.SQLType) + ")"
	}
	if t.Enum != nil {
		text += " of " + t.Enum.String()
	}
	if t.NumberKind != 0 && t.Type != core.FieldTypeArray {
		text += " (" + t.NumberKind.String() + ")"
	}
	return text
}

// catalog holds every table's definition. Declarations are serialized and
// publish a new set; reads load the published set without a lock. It is
// apart from the rows (store), so a declaration never waits for a writer.
type catalog struct {
	mu    sync.Mutex
	state atomic.Pointer[catalogState]
}

// catalogState is one published set of declarations: every table's
// definition, and the enforced references that name each table's rows.
type catalogState struct {
	tables map[string]*tableDef
	// referencedBy are, by the table whose rows they name, the enforced
	// belongs-to references the declared resources hold
	// (backend.Reference.Enforced), each foreign key once, in the order
	// first declared: as a database holds the migrations' foreign keys, a
	// later declaration adds to them and removes none.
	referencedBy map[string][]incomingReference
	// foreignKeys are, by table, the columns of each foreign key the
	// declared relations find its rows by (tableDef.foreignKeys), each set
	// of columns once, in the order first declared, whether or not the
	// table is declared yet: a table declared later indexes them, and a
	// table that lacks one's columns indexes it once a declaration adds
	// them.
	foreignKeys map[string][][]string
}

func newCatalog() *catalog {
	c := &catalog{}
	empty := &catalogState{tables: map[string]*tableDef{}, referencedBy: map[string][]incomingReference{}, foreignKeys: map[string][][]string{}}
	c.state.Store(empty)
	return c
}

// table is the named table's definition.
func (c *catalog) table(name string) (*tableDef, bool) {
	def, ok := c.state.Load().tables[name]
	return def, ok
}

// referencedBy are the enforced references to the named table's rows
// (catalogState.referencedBy).
func (c *catalog) referencedBy(table string) []incomingReference {
	incoming := c.state.Load().referencedBy[table]
	return incoming
}

// declare declares res's table and the pair tables of its many-to-many
// relations, those its filters read and those only its patches write
// (backend.Declarer), the enforced references its rows hold, and the
// foreign keys its relations find rows by, all or none of them.
func (c *catalog) declare(res *backend.Resource) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	published := c.state.Load()
	next := maps.Clone(published.tables)
	decl, err := resourceTable(res)
	if err != nil {
		return err
	}
	merged, err := mergeTable(next[res.Table], decl)
	if err != nil {
		return err
	}
	next[res.Table] = merged
	for _, relations := range []map[string]*core.RelationSchema{filterRelations(res.Schema), res.PatchRelations} {
		for _, name := range slices.Sorted(maps.Keys(relations)) {
			rel := relations[name]
			if rel.Kind != core.ManyToMany {
				continue
			}
			decl, err := pairTable(rel, res, next)
			if err != nil {
				err = fmt.Errorf("quarrymem: relation %q: %w", name, err)
				return err
			}
			merged, err := mergeTable(next[rel.JoinTable], decl)
			if err != nil {
				err = fmt.Errorf("quarrymem: relation %q: %w", name, err)
				return err
			}
			next[rel.JoinTable] = merged
		}
	}
	// Clip keeps an append from writing into the published set's arrays.
	referencedBy := maps.Clone(published.referencedBy)
	for _, ref := range res.References {
		if !ref.Enforced {
			continue
		}
		in := incomingReference{owner: res.Table, tenant: res.Tenant, ref: ref}
		held := slices.ContainsFunc(referencedBy[ref.Table], in.same)
		if held {
			continue
		}
		referencedBy[ref.Table] = append(slices.Clip(referencedBy[ref.Table]), in)
	}
	foreignKeys := maps.Clone(published.foreignKeys)
	for _, fk := range declaredForeignKeys(res) {
		held := slices.ContainsFunc(foreignKeys[fk.table], func(columns []string) bool {
			same := backend.SameColumns(columns, fk.columns)
			return same
		})
		if held {
			continue
		}
		foreignKeys[fk.table] = append(slices.Clip(foreignKeys[fk.table]), fk.columns)
	}
	for _, table := range slices.Sorted(maps.Keys(foreignKeys)) {
		def, declared := next[table]
		if declared {
			next[table] = def.withForeignKeys(foreignKeys[table])
		}
	}
	c.state.Store(&catalogState{tables: next, referencedBy: referencedBy, foreignKeys: foreignKeys})
	return nil
}

// foreignKeyColumns are the columns of table a foreign key holds.
type foreignKeyColumns struct {
	table   string
	columns []string
}

// declaredForeignKeys are the foreign keys res's relations find rows by:
// each enforced belongs-to's, of res's own rows, whose delete of the row
// it names restricts, and each has-many's whose OnDelete acts on its
// related rows (every one but an Orphan, as backend.TableDelete.Children
// holds them), of the related table's.
func declaredForeignKeys(res *backend.Resource) []foreignKeyColumns {
	var fks []foreignKeyColumns
	for _, ref := range res.References {
		if ref.Enforced {
			fks = append(fks, foreignKeyColumns{table: res.Table, columns: ref.Columns})
		}
	}
	relations := filterRelations(res.Schema)
	for _, name := range slices.Sorted(maps.Keys(relations)) {
		rel := relations[name]
		if rel.Kind == core.HasMany && rel.OnDelete != core.DeleteOrphan {
			fks = append(fks, foreignKeyColumns{table: rel.JoinTable, columns: rel.SourceColumns})
		}
	}
	return fks
}

// withForeignKeys is d indexing each of fks, a table's foreign keys' columns
// (catalogState.foreignKeys), whose columns it holds; d itself when it
// indexes every one of those already, since a published definition never
// changes.
func (d *tableDef) withForeignKeys(fks [][]string) *tableDef {
	var added []indexDef
	for _, columns := range fks {
		_, indexed := d.foreignKey(columns)
		if indexed {
			continue
		}
		ix, held := d.foreignKeyOf(columns)
		if held {
			added = append(added, ix)
		}
	}
	if len(added) == 0 {
		return d
	}
	with := *d
	with.foreignKeys = append(slices.Clip(d.foreignKeys), added...)
	indexed := &with
	indexed.filterAt, indexed.typeOf = indexed.position, indexed.columnType
	return indexed
}

// filterRelations are the relations of schema's fields, by field name.
func filterRelations(schema *filter.ResourceSchema) map[string]*core.RelationSchema {
	relations := map[string]*core.RelationSchema{}
	if schema == nil {
		return relations
	}
	for name, f := range schema.Fields {
		if f.Relation != nil {
			relations[name] = f.Relation
		}
	}
	return relations
}

// resourceTable is the table res reads: every column of its type, keyed by
// its key, holding the unique constraints it declares.
func resourceTable(res *backend.Resource) (*tableDef, error) {
	columns := make([]column, len(res.TableColumns))
	for i, c := range res.TableColumns {
		columns[i] = column{name: c.Name, typ: c.Type}
	}
	table, err := newTableDef(res.Table, columns, res.Key, false)
	if err != nil {
		return nil, err
	}
	for _, u := range res.Unique {
		var def indexDef
		def, err = table.uniqueOf(u)
		if err != nil {
			return nil, err
		}
		table.uniques = append(table.uniques, def)
	}
	return table, nil
}

// pairTable is the pair table of rel, a many-to-many of res: its source,
// target and tenant columns, keyed by all of them. The tenant column holds
// the owner's tenant, or else the target's, and is typed as that column;
// untyped when neither holds one.
func pairTable(rel *core.RelationSchema, res *backend.Resource, tables map[string]*tableDef) (*tableDef, error) {
	err := rel.Check()
	if err != nil {
		return nil, err
	}
	var columns []column
	for i, c := range rel.SourceColumns {
		columns = append(columns, column{name: c, typ: rel.SourceTypes[i]})
	}
	for i, c := range rel.TargetColumns {
		columns = append(columns, column{name: c, typ: rel.TargetTypes[i]})
	}
	if rel.TenantColumn != "" {
		columns = append(columns, column{name: rel.TenantColumn, typ: pairTenantType(rel, res, tables)})
	}
	key := make([]string, len(columns))
	for i, c := range columns {
		key[i] = c.name
	}
	table, err := newTableDef(rel.JoinTable, columns, slices.Compact(key), true)
	return table, err
}

// pairTenantType is the type of rel's pair tenant column: the owner's
// tenant column's, else the target's, else untyped.
func pairTenantType(rel *core.RelationSchema, res *backend.Resource, tables map[string]*tableDef) core.TypeInfo {
	if res.Tenant != "" {
		for _, c := range res.TableColumns {
			if c.Name == res.Tenant {
				return c.Type
			}
		}
	}
	if rel.TargetTable != "" && rel.TargetTenant != "" {
		target, ok := tables[rel.TargetTable]
		if ok {
			at, ok := target.index[rel.TargetTenant]
			if ok {
				tenantType := target.columns[at].typ
				return tenantType
			}
		}
	}
	return core.TypeInfo{}
}

// mergeTable is decl declared over existing, the table as declared before
// (nil for none). Resources on one table agree on its key; a pair table's
// relations agree on its columns; a resource on a pair table keys it by
// the pair's columns, and a relation through a resource's table finds its
// columns there. Every column both declare agrees on its type.
func mergeTable(existing, decl *tableDef) (*tableDef, error) {
	if existing == nil {
		return decl, nil
	}
	mismatch := func(format string, args ...any) error {
		err := fmt.Errorf("%w: table %q: %s", ErrTableMismatch, decl.name, fmt.Sprintf(format, args...))
		return err
	}
	for _, c := range decl.columns {
		at, ok := existing.index[c.name]
		if ok && !typesAgree(existing.columns[at].typ, c.typ) {
			err := mismatch("column %q is %s, declared before as %s", c.name, typeText(c.typ), typeText(existing.columns[at].typ))
			return nil, err
		}
	}
	switch {
	case existing.pair && decl.pair:
		if !sameColumns(existing, decl) {
			err := mismatch("its relations pair (%s) and (%s); a pair table's rows are keyed by every column, so its relations declare the same", columnList(existing), columnList(decl))
			return nil, err
		}
		return existing, nil
	case !existing.pair && decl.pair:
		table := withColumns(existing, decl, existing.key, false)
		return table, nil
	case existing.pair:
		keyNames := existing.keyNames()
		names := decl.keyNames()
		if !slices.Equal(keyNames, names) {
			err := mismatch("a pair table keyed by (%s) is declared with the key (%s)", strings.Join(existing.keyNames(), ", "), strings.Join(decl.keyNames(), ", "))
			return nil, err
		}
		table := withColumns(existing, decl, existing.key, false)
		err := table.addUniques(decl, mismatch)
		if err != nil {
			return nil, err
		}
		return table, nil
	}
	keyNames := existing.keyNames()
	names := decl.keyNames()
	if !slices.Equal(keyNames, names) {
		err := mismatch("its key is (%s), declared before as (%s)", strings.Join(decl.keyNames(), ", "), strings.Join(existing.keyNames(), ", "))
		return nil, err
	}
	table := withColumns(existing, decl, existing.key, false)
	err := table.addUniques(decl, mismatch)
	if err != nil {
		return nil, err
	}
	return table, nil
}

// addUniques adds decl's unique constraints d lacks to d, a table being
// merged; a constraint both name must be over the same columns, and the
// same rows (indexDef.liveOn), or it is mismatch's error.
func (d *tableDef) addUniques(decl *tableDef, mismatch func(format string, args ...any) error) error {
	for _, u := range decl.uniques {
		held, declared := d.unique(u.name)
		if declared {
			if !slices.Equal(held.names, u.names) {
				err := mismatch("its unique constraint %q is over (%s), declared before over (%s)", u.name, strings.Join(u.names, ", "), strings.Join(held.names, ", "))
				return err
			}
			if held.liveOn != u.liveOn {
				err := mismatch("its unique constraint %q holds %s, declared before to hold %s", u.name, u.rows(), held.rows())
				return err
			}
			continue
		}
		// decl's positions are its own; d's may differ.
		merged, err := d.uniqueOf(backend.Unique{Name: u.name, Columns: u.names, LiveOn: u.liveOn})
		if err != nil {
			return err
		}
		d.uniques = append(d.uniques, merged)
	}
	return nil
}

// withColumns is existing with decl's columns it lacks appended, after its
// own, so every row written before keeps its columns' positions.
func withColumns(existing, decl *tableDef, key []int, pair bool) *tableDef {
	merged := &tableDef{
		name: existing.name, columns: slices.Clone(existing.columns), index: maps.Clone(existing.index), key: slices.Clone(key),
		uniques: slices.Clone(existing.uniques), foreignKeys: slices.Clone(existing.foreignKeys), pair: pair,
	}
	merged.filterAt, merged.typeOf = merged.position, merged.columnType
	for _, c := range decl.columns {
		_, ok := merged.index[c.name]
		if ok {
			continue
		}
		merged.index[c.name] = len(merged.columns)
		merged.columns = append(merged.columns, c)
	}
	return merged
}

// sameColumns reports whether two definitions name the same columns.
func sameColumns(a, b *tableDef) bool {
	if len(a.columns) != len(b.columns) {
		return false
	}
	for _, c := range a.columns {
		_, ok := b.index[c.name]
		if !ok {
			return false
		}
	}
	return true
}

func columnList(d *tableDef) string {
	names := make([]string, len(d.columns))
	for i, c := range d.columns {
		names[i] = c.name
	}
	joined := strings.Join(names, ", ")
	return joined
}
