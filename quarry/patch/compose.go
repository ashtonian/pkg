package patch

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// ComposedPatch is a parsed patch composed into the update it makes of a
// row, decided once for every store that applies it: the columns it
// assigns and what each becomes, the server's stamps and counters, the RFC
// 6902 preconditions the stored row decides, and the relation operations.
// BuildPatchSQL renders one for a SQL dialect (SQL), and a store that holds
// rows itself applies one to a row's stored values (Apply), so both make
// the same decisions and refuse the same patches. It is immutable and safe
// for concurrent use.
type ComposedPatch struct {
	// columns are the patch's columns, in first-touched order.
	columns []*columnChange
	// sets are the columns the update writes as its own change, in the
	// order they were named (WithSetTimestamp, WithSetNull).
	sets []setOption
	// stamps are the stamped columns, in the order they were named.
	stamps []stampedColumn
	// increments are the counted columns, in the order they were named.
	increments    []string
	preconditions []Precondition
	relations     []RelationPatchOp
	// touch marks the update of a row whose memberships moved (Touch): it
	// writes the row with nothing of its own to assign.
	touch bool
}

// stampedColumn is a column an update stamps: at, or the later of at and
// the stored stamp plus step when step is positive
// (WithMonotonicTimestamp), or the SQL expression sql when it is set.
type stampedColumn struct {
	column string
	at     time.Time
	step   time.Duration
	sql    string
}

// ComposePatch composes p for any store, with the options that decide what
// the update writes beyond the patch: WithSetTimestamp, WithSetNull,
// WithAutoTimestamp, WithAutoTimestampAt, WithMonotonicTimestamp,
// WithAutoTimestampSQL, WithIncrement and WithTimeFunc, and with
// WithFindingsJudged, which admits a patch with findings. The rendering
// options, WithStartParam, WithTable and WithChangePredicate, are SQL's:
// pass them to ComposedPatch.SQL. It refuses what BuildPatchSQL refuses,
// with the same errors: test (E2068), move and copy, an array element
// other than an add at a native array's end, a member whose name reads as
// an array index where the document's type does not make its parent an
// object, array_append below a field or on a document (E2070), a member
// operation the patch's own operations make fail (E2077), a relation verb
// a relation does not take, a patch no parser produced (ErrUnparsed), and
// one with findings nothing judged (ErrUnjudged).
func ComposePatch(p *ParsedPatch, opts ...PatchSQLOption) (*ComposedPatch, error) {
	cfg := newPatchSQLConfig(opts)
	if cfg.startParam != 0 || cfg.table != "" || cfg.changePredicate {
		err := errors.New("patch: ComposePatch takes no rendering option; pass WithStartParam, WithTable and WithChangePredicate to ComposedPatch.SQL")
		return nil, err
	}
	composePatch, err := compose(p, cfg)
	return composePatch, err
}

// Columns are the columns the update assigns, in the order BuildPatchSQL's
// SET clause assigns them: the patch's, first-touched, then the sets, the
// stamps and the increments. None when the update does not write the row:
// an empty patch, or one of relation operations or stamped and counted
// columns alone, without a set, which stamps and counts nothing either. A
// Touch's are its stamps and increments.
func (c *ComposedPatch) Columns() []string {
	if !c.writes() {
		return nil
	}
	out := make([]string, 0, len(c.columns)+len(c.sets)+len(c.stamps)+len(c.increments))
	for _, ch := range c.columns {
		out = append(out, ch.column)
	}
	for _, set := range c.sets {
		out = append(out, set.column)
	}
	for _, stamp := range c.stamps {
		out = append(out, stamp.column)
	}
	out = append(out, c.increments...)
	return out
}

// Assigns reports whether the update assigns a column (Columns): one the
// patch writes or a set, beside the stamps and counters, or a Touch's
// stamps and counters.
func (c *ComposedPatch) Assigns() bool {
	if !c.writes() {
		return false
	}
	assigns := len(c.columns)+len(c.sets)+len(c.stamps)+len(c.increments) > 0
	return assigns
}

// writes reports whether the update writes the row, so that its stamps and
// counters apply: it assigns a column of its own, one the patch writes or
// a set, or it is a Touch.
func (c *ComposedPatch) writes() bool {
	writes := len(c.columns) > 0 || len(c.sets) > 0 || c.touch
	return writes
}

// written are the stamps and the counters the update writes: none unless
// it writes the row (writes).
func (c *ComposedPatch) written() ([]stampedColumn, []string) {
	if !c.writes() {
		return nil, nil
	}
	return c.stamps, c.increments
}

// Touch is the update of a row whose relation memberships the patch moves
// and whose columns it does not write: a membership is part of the row a
// read answers, so its change is a write of the row. It assigns the
// stamps and the counters alone, the stamps at the instant the patch's
// are, so the row is stamped and counted as a write of its columns would
// stamp and count it. A patch composed without stamps or counters has a
// Touch that assigns nothing (Assigns): the row is written, and nothing
// of it changes. Its preconditions, relation operations and change
// predicate are none.
func (c *ComposedPatch) Touch() *ComposedPatch {
	touch := &ComposedPatch{stamps: c.stamps, increments: c.increments, touch: true}
	return touch
}

// Preconditions are what the stored row must hold for the patch's member
// operations to apply, in patch order: a row that fails one is one the
// patch does not apply to, and the first it fails names the operation
// (Precondition.Err).
func (c *ComposedPatch) Preconditions() []Precondition {
	preconditions := slices.Clone(c.preconditions)
	return preconditions
}

// RelationOps are the patch's relation membership changes, in patch order.
func (c *ComposedPatch) RelationOps() []RelationPatchOp {
	relationOps := slices.Clone(c.relations)
	return relationOps
}

// empty reports an update that writes nothing: it assigns no column and
// changes no relation.
func (c *ComposedPatch) empty() bool {
	empty := !c.Assigns() && len(c.relations) == 0
	return empty
}

// changeKind is how a column's operations fold.
type changeKind uint8

const (
	// changeSet writes the column whole: a value, or NULL.
	changeSet changeKind = iota
	// changeMerge merges an RFC 7396 object into the stored document.
	changeMerge
	// changeAppend appends elements to the stored array.
	changeAppend
	// changeMembers adds, replaces and removes members of the stored
	// document.
	changeMembers
)

// columnChange is what one column's operations fold to.
type columnChange struct {
	column string
	kind   changeKind
	// ops are the column's operations in patch order; the first names the
	// field a failure to render reports (fieldPath).
	ops []*PatchOperation
	// t is the column's type, as its path and the catalog declare it
	// (folder.columnType): a column written whole is bound and compared as
	// it (sqlwrite.Dialect.ChangedCondition), and members are compared as a
	// document.
	t core.TypeInfo
	// value is what changeSet writes, nil for NULL, and base the operation
	// that wrote it; stored is its storage form, computed once.
	value  any
	base   *PatchOperation
	stored func() (any, error)
	// merge is changeMerge's object, and mergeDocument its decoded JSON
	// document, computed once. whole is, for a merge into a typed document,
	// the changeSet of the merged object written whole, which the merge
	// writes where the column holds no object to merge into
	// (PatchOperation.mergedWhole).
	merge         map[string]any
	mergeDocument func() (any, error)
	whole         *columnChange
	// appends are changeAppend's operations, each appending its element
	// (PatchOperation.appended).
	appends []*PatchOperation
	// edits are changeMembers' member writes, in patch order.
	edits []memberEdit
	// drops are the maps and lists, each by its members' names below the
	// field, that a merge or the member writes may leave empty and the
	// document's type leaves out when they are empty
	// (PatchOperation.emptiable): the update drops each one it leaves empty,
	// after the merge or the last member write.
	drops [][]string
}

// memberEdit is one add, replace or remove of a member of a stored
// document: value is the JSON text an add or a replace sets it to, and
// need the precondition the operation has of the document it applies to.
type memberEdit struct {
	op     *PatchOperation
	member []string
	value  json.RawMessage
	need   Precondition
}

// compose is ComposePatch under cfg.
func compose(p *ParsedPatch, cfg *patchSQLConfig) (*ComposedPatch, error) {
	server, err := serverColumns(cfg)
	if err != nil {
		return nil, err
	}
	err = checkParsed(p)
	if err != nil {
		return nil, err
	}
	if !cfg.findingsJudged {
		err = checkJudged(p)
		if err != nil {
			return nil, err
		}
	}
	c := &ComposedPatch{sets: slices.Clone(cfg.sets)}
	var (
		columns   []string // first-touched order
		columnOps = map[string][]*PatchOperation{}
		index     = make(map[*PatchOperation]int, len(p.Operations))
	)
	for i, op := range p.Operations {
		index[op] = i
		if op.Schema != nil && op.Schema.Relation != nil {
			rop, err := buildRelationPatchOp(op)
			if err != nil {
				return nil, err
			}
			c.relations = append(c.relations, rop)
			continue
		}
		err := checkSQLCompilable(op)
		if err != nil {
			return nil, err
		}
		tokens := memberTokens(op)
		if len(tokens) > 0 {
			err := checkMemberPath(p.schema, op)
			if err != nil {
				return nil, err
			}
		}
		col, err := columnName(op)
		if err != nil {
			return nil, err
		}
		if server[col] {
			// The server owns its stamped and counted columns; its value wins.
			continue
		}
		_, seen := columnOps[col]
		if !seen {
			columns = append(columns, col)
		}
		columnOps[col] = append(columnOps[col], op)
	}
	f := &folder{index: index, catalog: cfg.catalog}
	for _, col := range columns {
		ch, err := f.column(col, columnOps[col])
		if err != nil {
			return nil, err
		}
		c.columns = append(c.columns, ch)
	}
	// Columns fold one after another, so the preconditions are put back in
	// patch order: the first one a row fails is the operation that fails.
	slices.SortFunc(f.preconditions, func(x, y Precondition) int {
		compare := cmp.Compare(x.Op, y.Op)
		return compare
	})
	c.preconditions = f.preconditions
	// A patch that writes no column keeps its stamps and counters too: they
	// are its Touch's, which writes a row whose memberships it moves.
	c.stamps = composeStamps(cfg)
	c.increments = slices.Clone(cfg.increments)
	return c, nil
}

// composeStamps are cfg's stamps as an update writes them: a fixed one at
// its time, and every clocked one at one instant, the clock read once.
func composeStamps(cfg *patchSQLConfig) []stampedColumn {
	if len(cfg.stamps) == 0 {
		return nil
	}
	clocked := slices.ContainsFunc(cfg.stamps, func(s stampOption) bool {
		ok := s.sql == "" && !s.fixed
		return ok
	})
	var now time.Time
	if clocked {
		now = cfg.now()
	}
	stamps := make([]stampedColumn, len(cfg.stamps))
	for i, s := range cfg.stamps {
		stamped := stampedColumn{column: s.column, sql: s.sql, step: s.step}
		switch {
		case s.fixed:
			stamped.at = s.at
		case s.sql == "":
			stamped.at = now
		}
		stamps[i] = stamped
	}
	return stamps
}

// folder folds each column's operations: index is each operation's index
// in the patch, and preconditions are the member operations' the stored
// rows decide.
type folder struct {
	index         map[*PatchOperation]int
	preconditions []Precondition
	// catalog is what the database's catalog declares of the columns, by
	// name (WithCatalogColumns).
	catalog map[string]core.CatalogColumn
}

// columnType is the type of the column col whose field schema declares, as
// the column stores it (core.TypeInfo.StoredIn).
func (f *folder) columnType(col string, schema *PathSchema) core.TypeInfo {
	declared := pathType(schema)
	stored := declared.StoredIn(f.catalog[col])
	return stored
}

// column folds one column's ordered operations into one change. A merge
// patch writes a column with one operation, the only kind that merges, so a
// merge applies to the stored column. Operations on members of a document
// fold in document. Other JSON Patch operations fold: the last whole-value
// operation (replace/add/remove) sets the base and earlier ones are
// overwritten, and appends after it (array_append, or an add at a native
// array's end) fold onto its value, so one value is written; appends with
// no base apply to the stored column.
func (f *folder) column(col string, ops []*PatchOperation) (*columnChange, error) {
	t := f.columnType(col, ops[len(ops)-1].columnSchema())
	if slices.ContainsFunc(ops, func(op *PatchOperation) bool { return op.Merge }) {
		if len(ops) != 1 {
			err := fmt.Errorf("patch: column %s: a merge shares its column with another operation, which no parser produces", col)
			return nil, err
		}
		obj, ok := ops[0].Value.(map[string]any)
		if !ok {
			err := fmt.Errorf("merge value is %s, not an object", gowalker.TypeText(reflect.TypeOf(ops[0].Value)))
			err = dialectError(string(ops[0].Op), ops[0].Path, err)
			return nil, err
		}
		merged := &columnChange{column: col, kind: changeMerge, ops: ops, t: t, merge: obj, drops: ops[0].emptiable}
		merged.mergeDocument = sync.OnceValues(func() (any, error) {
			v, err := documentOf(obj)
			return v, err
		})
		if ops[0].mergedWhole != nil {
			whole, err := f.setChange(col, ops, ops[0], ops[0].mergedWhole)
			if err != nil {
				return nil, err
			}
			merged.whole = whole
		}
		if ops[0].wholeRefusal != nil {
			// Where the column holds no document the merge would write its
			// object whole, which is refused: the row must hold one.
			need := Precondition{Op: f.index[ops[0]], Path: ops[0].Path, Column: col, refusal: ops[0].wholeRefusal}
			f.preconditions = append(f.preconditions, need)
		}
		return merged, nil
	}
	if slices.ContainsFunc(ops, func(op *PatchOperation) bool {
		ok := len(memberTokens(op)) > 0
		return ok
	}) {
		column, err := f.document(col, ops)
		return column, err
	}
	start := -1
	for i, op := range slices.Backward(ops) {
		if !op.appends() {
			start = i
			break
		}
	}
	later := ops[start+1:]
	for _, op := range later {
		if op.Op == PatchOpArrayAppend && op.Schema.DataType != "" && op.Schema.DataType != core.FieldTypeArray {
			// A JSON-document array (jsonb on PostgreSQL) has no native
			// array_append; the document path applies it.
			notNative := core.NewError(ECodeOpNotSQLCompilable, fmt.Sprintf("array_append on %s (a %s field) compiles to SQL only for native array columns — apply via ApplyValidatedPatch", op.Path, op.Schema.DataType),
				core.WithPath(op.Path))
			return nil, notNative
		}
	}
	if start < 0 {
		err := appendToWrittenText(t, later[0])
		if err != nil {
			return nil, err
		}
		appended := &columnChange{column: col, kind: changeAppend, ops: ops, t: t, appends: later}
		return appended, nil
	}
	base := ops[start]
	value, _ := wholeValue(base)
	for _, op := range later {
		var elems []any
		if value != nil {
			arr, ok := core.AnySlice(value)
			if !ok {
				err := fmt.Errorf("array append for %s: base value is %s, not an array", base.Path, gowalker.TypeText(reflect.TypeOf(value)))
				return nil, err
			}
			elems = slices.Clone(arr)
		}
		// An element no store holds names the operation appending it.
		err := core.StoredInteger(op.appended())
		if err != nil {
			err = storageError(op.Path, err)
			return nil, err
		}
		elems = append(elems, op.appended())
		value = elems
	}
	column, err := f.setChange(col, ops, base, value)
	return column, err
}

// appendToWrittenText refuses op, the first append to a list the column
// stores (changeAppend), where the column, of type t as the catalog has it,
// holds the text the list's type writes (core.TypeInfo.WritesItself): the
// database cannot append to that text. A native array holds the list's
// elements, and a list the patch writes whole first is appended to here,
// before it is written. Declaring the column JSON would make the list a
// document, whose elements no update reaches either, so the refusal names
// a native array.
func appendToWrittenText(t core.TypeInfo, op *PatchOperation) error {
	if !t.WritesItself() {
		return nil
	}
	list := op.columnSchema()
	message := fmt.Sprintf("%s of '%s': column %q holds whatever text %s's Value method writes, which need not be an array, so the database cannot append to it; "+
		"write the list whole, or keep it in a native array of its elements, as the column's type in the database or quarry.ColumnType(%q, core.SQLTextArray) for text declares it",
		op.Op, op.Path, list.SQLColumn, gowalker.TypeText(columnType(list.GoType)), list.SQLColumn)
	err := core.NewError(ECodePatchValueInvalid, message, core.WithPath(op.Path))
	return err
}

// setChange is the change writing col whole as value, nil for NULL, bound
// and compared as base's path declares it. Operations fold over a document's
// and a list's elements, so a column whose type writes itself takes the
// value as that type here, once it is whole.
func (f *folder) setChange(col string, ops []*PatchOperation, base *PatchOperation, value any) (*columnChange, error) {
	ch := &columnChange{column: col, kind: changeSet, ops: ops, t: f.columnType(col, base.Schema)}
	if value == nil {
		return ch, nil
	}
	if ch.t.WritesItself() {
		var err error
		value, err = writingItself(columnType(base.Schema.GoType), value)
		if err != nil {
			refused := core.NewError(ECodePatchValueInvalid, fmt.Sprintf("invalid value for path '%s': %v", base.Path, err),
				core.WithPath(base.Path), core.WithCause(err))
			return nil, refused
		}
	}
	ch.value, ch.base = value, base
	ch.stored = sync.OnceValues(func() (any, error) {
		storageValue, err := core.StorageValue(ch.t, value)
		return storageValue, err
	})
	return ch, nil
}

// pathType is the column type a path schema declares: its field type and
// storage, and a typed array's element and a number's Go kind.
func pathType(schema *PathSchema) core.TypeInfo {
	t := core.TypeInfo{Type: schema.DataType, SQLType: schema.SQLType}
	if schema.GoType == nil {
		return t
	}
	declared := core.TypeOf(schema.GoType)
	if schema.DataType == core.FieldTypeArray {
		t.Elem = declared.Elem
	}
	t.NumberKind = declared.NumberKind
	t.Valuer = declared.Valuer
	return t
}

// documentFold folds the operations of one JSON document column when some
// of them write a member. Until an operation writes the whole field, the
// document is the stored one: edits are applied to it, and facts hold what
// the earlier member operations settled, so an operation's precondition is
// decided from them or left to the stored row. Once one writes the whole
// field, the document is known: the rest apply to it here, and a
// precondition they fail fails the patch for every row.
type documentFold struct {
	f   *folder
	col string

	known bool
	// doc is the known document as encoding/json decodes it, nil for a
	// removed field; base is the operation that wrote the field whole.
	doc  any
	base *PatchOperation
	// folded marks member operations applied to doc, which is then written
	// in place of base's value.
	folded bool

	edits []memberEdit
	facts map[string]memberFact
	// overwritten marks an operation a later whole-field write replaces:
	// RFC 6902 still requires its precondition, but it writes nothing.
	overwritten bool
	// drops are what the member operations since the last whole-field write
	// may leave empty (columnChange.drops), each once, and dropping holds
	// each one's pointer.
	drops    [][]string
	dropping map[string]bool
}

// A memberFact is what earlier operations made of one member of the stored
// document: absent, or a value.
type memberFact struct {
	absent bool
	value  any
}

// document folds the operations of the document column col, some of which
// write a member. When an operation writes the document whole and the
// members fold onto its value, the column is written whole, as that
// operation's path declares it; otherwise its members are written over the
// stored document.
func (f *folder) document(col string, ops []*PatchOperation) (*columnChange, error) {
	d := &documentFold{f: f, col: col, facts: map[string]memberFact{}, dropping: map[string]bool{}}
	whole := -1
	for i, op := range ops {
		tokens := memberTokens(op)
		if len(tokens) == 0 {
			whole = i
		}
	}
	for i, op := range ops {
		d.overwritten = i < whole
		err := d.apply(op)
		if err != nil {
			return nil, err
		}
	}
	if !d.known {
		members := &columnChange{column: col, kind: changeMembers, ops: ops, edits: d.edits, drops: d.drops}
		return members, nil
	}
	if d.folded {
		dropEmptied(d.doc, d.drops)
	}
	value := d.doc
	if !d.folded {
		value, _ = wholeValue(d.base)
	}
	document, err := f.setChange(col, ops, d.base, value)
	return document, err
}

func (d *documentFold) apply(op *PatchOperation) error {
	member := memberTokens(op)
	if len(member) == 0 {
		if op.Op != PatchOpReplace && op.Op != PatchOpAdd && op.Op != PatchOpRemove {
			err := notCompilable(op, fmt.Sprintf("%s on %s compiles to SQL only for a native array column", op.Op, op.Path))
			return err
		}
		// Members written next start from what the write leaves: a
		// cleared map is an empty object they are added to.
		value, _ := wholeValue(op)
		doc, err := documentOf(value)
		if err != nil {
			err = fmt.Errorf("%s for %s: %w", op.Op, op.Path, err)
			return err
		}
		d.known, d.doc, d.base, d.folded = true, doc, op, false
		clear(d.facts)
		d.drops = nil
		clear(d.dropping)
		return nil
	}
	if op.Op != PatchOpAdd && op.Op != PatchOpReplace && op.Op != PatchOpRemove {
		err := notCompilable(op, fmt.Sprintf("%s on member %s does not compile to SQL", op.Op, op.Path))
		return err
	}
	var value any
	if op.Op != PatchOpRemove {
		var err error
		value, err = documentOf(op.Value)
		if err != nil {
			err = fmt.Errorf("%s for %s: %w", op.Op, op.Path, err)
			return err
		}
	}
	d.drop(op)
	if d.known {
		doc, ok := applyMember(d.doc, op.Op, member, value)
		if !ok {
			err := d.need(op, member).Err()
			return err
		}
		d.doc, d.folded = doc, true
		return nil
	}
	err := d.require(op, member)
	if err != nil {
		return err
	}
	if !d.overwritten {
		err := d.edit(op, member, value)
		if err != nil {
			err = dialectError(string(op.Op), op.Path, err)
			return err
		}
	}
	d.record(op.Op, member, value)
	return nil
}

// drop keeps what op may leave empty (PatchOperation.emptiable) among the
// members the column's update drops once they are empty.
func (d *documentFold) drop(op *PatchOperation) {
	for _, member := range op.emptiable {
		pointer := core.FormatPointer(member...)
		if d.dropping[pointer] {
			continue
		}
		d.dropping[pointer] = true
		d.drops = append(d.drops, member)
	}
}

// need is the precondition op, a member operation, has of the document.
func (d *documentFold) need(op *PatchOperation, member []string) Precondition {
	need := Precondition{Op: d.f.index[op], Path: op.Path, Column: d.col, Member: member, Exists: op.Op != PatchOpAdd}
	return need
}

// require decides op's precondition from the facts, or leaves it to the
// stored row.
func (d *documentFold) require(op *PatchOperation, member []string) error {
	need := d.need(op, member)
	target := member
	if !need.Exists {
		target = member[:len(member)-1]
	}
	if len(target) > 0 {
		state, v := d.lookup(target)
		switch state {
		case memberAbsent:
			err := need.Err()
			return err
		case memberPresent:
			_, object := v.(map[string]any)
			if need.Exists || object {
				return nil
			}
			err := need.Err()
			return err
		}
	}
	d.f.preconditions = append(d.f.preconditions, need)
	return nil
}

type memberState uint8

const (
	memberUnknown memberState = iota
	memberAbsent
	memberPresent
)

// lookup is what the facts settle about member: absent, present with its
// value, or unknown, which only the stored row tells. Earlier operations on
// other members leave it as stored.
func (d *documentFold) lookup(member []string) (memberState, any) {
	for i := len(member); i > 0; i-- {
		fact, ok := d.facts[core.FormatPointer(member[:i]...)]
		if !ok {
			continue
		}
		if fact.absent {
			return memberAbsent, nil
		}
		v, found := documentMember(fact.value, member[i:])
		if found {
			return memberPresent, v
		}
		return memberAbsent, nil
	}
	return memberUnknown, nil
}

// record keeps what op made of member: in the value of the fact on an
// ancestor when there is one, else as the member's own fact, replacing any
// on its descendants.
func (d *documentFold) record(op PatchOp, member []string, value any) {
	for i := len(member) - 1; i > 0; i-- {
		key := core.FormatPointer(member[:i]...)
		fact, ok := d.facts[key]
		if ok {
			fact.value, _ = applyMember(fact.value, op, member[i:], value)
			d.facts[key] = fact
			return
		}
	}
	key := core.FormatPointer(member...)
	for k := range d.facts {
		if strings.HasPrefix(k, key+"/") {
			delete(d.facts, k)
		}
	}
	d.facts[key] = memberFact{absent: op == PatchOpRemove, value: value}
}

// edit writes op over the stored document: a set writes an object's member
// whether or not it exists, which the preconditions make an add's or a
// replace's.
func (d *documentFold) edit(op *PatchOperation, member []string, value any) error {
	e := memberEdit{op: op, member: member, need: d.need(op, member)}
	if op.Op != PatchOpRemove {
		text, err := json.Marshal(value)
		if err != nil {
			return err
		}
		e.value = text
	}
	d.edits = append(d.edits, e)
	return nil
}
