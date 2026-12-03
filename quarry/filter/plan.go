package filter

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/geo"
)

// A CompiledFilter is a plan: the filter's nodes in pre-order, each holding
// what it reads and what it compares the value with, read once. A
// comparison's operand and a set's members are the core.Scalars the value
// they meet is read as, a column's in its type and a document member's in
// its member type (memberType), so every row is compared without boxing
// its value and without a lookup by name: what the filter's operators and
// operands are, and whether the type takes them, is decided as it is
// compiled, and a row decides only what its own values decide.

// plan is a compiled filter's nodes in pre-order: a node's children follow
// it, each followed by its own subtree, up to its end.
type plan []planNode

// planNode is one node of a plan.
type planNode struct {
	node  *FilterNode
	field *FieldSchema
	// operand is a comparison's operand, a text match's pattern (its Text)
	// or a `$has_key`'s key.
	operand core.Scalar
	// set holds a `$in` / `$nin`'s members other than NULL.
	set   core.ScalarSet
	extra *planExtra
	// end is the index past the node's subtree.
	end int32
	// at is the position of the field's column in a PositionRow.
	at     int32
	kind   planKind
	source source
	shape  shape
	match  match
	// present and absent are the truth of a node its value's presence
	// decides on a row whose value is present and on one where it is NULL
	// or absent; a constant's truth is present.
	present, absent Truth
	// null reports a `$in` / `$nin` member is NULL, which leaves a value no
	// member equals Unknown.
	null bool
	// negate reports `$nin` and `$none`.
	negate bool
	// checked reports a timestamp member, whose instant is checked where it
	// is compared (checkedInstant).
	checked bool
	// binds reports a scalar array's `$some` / `$none` whose elements its
	// element fields read: the outermost, as the SQL builders bind them
	// (bindElement).
	binds bool
}

// planExtra is what a node of a rarer kind holds besides.
type planExtra struct {
	// want are a scalar array's `$contains`'s listed elements, in order, a
	// NULL one the zero Scalar, which no element equals.
	want []core.Scalar
	// member and members are an element field's operand and set read as a
	// document member, for an element a Row holds as a json.Number
	// (sourceRowElement).
	member  core.Scalar
	members core.ScalarSet
	keys    *keySetPlan
	geo     geoPlan
}

type planKind uint8

const (
	planConstant planKind = iota
	planAnd
	planOr
	planNot
	// planIsNotTrue is True where its child is False or Unknown, else
	// False (OpIsNotTrue).
	planIsNotTrue
	// planPresence is a node its value's presence decides: a NULL test, an
	// empty set, a NULL operand, a set of NULLs alone.
	planPresence
	planCompare
	planSet
	// planText is `$contains`, `$like` or `$ilike` on a string.
	planText
	// planDocument is `$eq`, `$ne`, `$contains` or `$has_key` on a document.
	planDocument
	// planContains is `$contains` on a scalar array.
	planContains
	// planElements is `$some` / `$none` on a scalar array.
	planElements
	// planDocElements is `$some` / `$none` on a JSON array document.
	planDocElements
	planKeySet
	planGeo
)

// source is where a node reads its field's value.
type source uint8

const (
	// sourceRow is the row's column, or a path into its document.
	sourceRow source = iota
	// sourceElement is the element of the scalar array whose `$some` /
	// `$none` binds the field.
	sourceElement
	// sourceElementPath is a path into the element of the JSON array
	// document whose `$some` / `$none` encloses the field.
	sourceElementPath
	// sourceRowElement is an element field outside any `$some` / `$none`,
	// read through the Row, as ElementRow holds an element.
	sourceRowElement
)

// shape is what a node's value is read as.
type shape uint8

const (
	shapeScalar shape = iota
	shapeArray
	// shapeDocument is a document's, a geo point's or an any field's value,
	// read as ColumnValue holds it.
	shapeDocument
)

func shapeOf(f *FieldSchema) shape {
	switch {
	case f.DataType == core.FieldTypeArray:
		return shapeArray
	case core.IsKeyType(f.DataType):
		return shapeScalar
	}
	return shapeDocument
}

// match is the comparison or text match a node makes.
type match uint8

const (
	matchEq match = iota
	matchNe
	matchGt
	matchGte
	matchLt
	matchLte
	matchContains
	matchLike
	matchILike
)

func matchOf(op FilterOperator) match {
	switch op {
	case OpNe:
		return matchNe
	case OpGt:
		return matchGt
	case OpGte:
		return matchGte
	case OpLt:
		return matchLt
	case OpLte:
		return matchLte
	case OpContains:
		return matchContains
	case OpLike:
		return matchLike
	case OpILike:
		return matchILike
	}
	return matchEq
}

// ordered applies a comparison to c, the sign of value - operand.
func (m match) ordered(c int) bool {
	switch m {
	case matchEq:
		ordered := c == 0
		return ordered
	case matchNe:
		ordered := c != 0
		return ordered
	case matchGt:
		ordered := c > 0
		return ordered
	case matchGte:
		ordered := c >= 0
		return ordered
	case matchLt:
		ordered := c < 0
		return ordered
	}
	ordered := c <= 0
	return ordered
}

// keySetPlan is a key set's keys, each a Scalar per column, NULL the zero
// Scalar: those without NULL indexed, and all of them in order for a row
// holding NULL, or one whose read fails, which reads them as the set's
// expansion (KeySet.expand) does.
type keySetPlan struct {
	fields []*FieldSchema
	at     []int32
	index  map[keyScalars]struct{}
	keys   []keyScalars
	// nullKeys reports a key holding NULL, which can leave a row no key
	// equals Unknown.
	nullKeys bool
}

type keyScalars [maxKeySetColumns]core.Scalar

// geoPlan is a geo operator's test of a point and the members a JSONB
// point holds its coordinates under (geoKeys).
type geoPlan struct {
	holds    func(geo.Point) bool
	lat, lon string
}

// compiler builds a plan. untyped reports a lookup's plan (CompileLookup),
// which may compare a column its store declares no type for (untypedLeaf).
type compiler struct {
	positions ColumnPositions
	plan      plan
	untyped   bool
}

// scope is where a node stands among `$some` / `$none` nodes: elements is
// the outermost scalar array whose element fields bind to its elements,
// nil outside one; inDoc reports a node within a JSON array document's,
// whose fields each read its element (checkElementPaths).
type scope struct {
	elements *FieldSchema
	inDoc    bool
}

// countNodes is how many nodes root's plan holds, but for a key set's
// expansion.
func countNodes(n *FilterNode) int {
	count := 1
	if n == nil {
		return count
	}
	for _, c := range n.Children {
		count += countNodes(c)
	}
	return count
}

func (c *compiler) compile(n *FilterNode, sc scope) error {
	if n == nil {
		return errNilNode
	}
	if n.Op == OpKeyIn {
		err := checkKeySet(n.Keys)
		if err != nil {
			return err
		}
		if !indexedKeySet(n.Keys) {
			err = c.compile(n.Keys.expand(), sc)
			return err
		}
	}
	i := len(c.plan)
	c.plan = append(c.plan, planNode{node: n})
	var err error
	switch n.Op {
	case OpAnd, OpOr:
		err = c.logical(i, n, sc)
	case OpNot:
		err = checkOneChild(n)
		if err == nil {
			c.plan[i].kind = planNot
			err = c.compile(n.Children[0], sc)
		}
	case OpIsNotTrue:
		err = checkOneChild(n)
		if err == nil {
			c.plan[i].kind = planIsNotTrue
			err = c.compile(n.Children[0], sc)
		}
	case OpUnknown, OpRawSQL, OpMember:
		c.plan[i].kind, c.plan[i].present = planConstant, Unknown
	case OpKeyIn:
		err = c.keySet(i, n)
	default:
		err = c.condition(i, n, sc)
	}
	if err != nil {
		return err
	}
	c.plan[i].end = int32(len(c.plan))
	return nil
}

func (c *compiler) logical(i int, n *FilterNode, sc scope) error {
	if len(n.Children) == 0 {
		err := noChildren(n)
		return err
	}
	c.plan[i].kind = planAnd
	if n.Op == OpOr {
		c.plan[i].kind = planOr
	}
	for _, child := range n.Children {
		err := c.compile(child, sc)
		if err != nil {
			return err
		}
	}
	return nil
}

// condition compiles a condition on a field, refusing it as the SQL
// builders refuse it: a field of no schema, one outside the element it
// should read, an unresolved relation, an operator its type does not
// define and an operand the operator does not take.
func (c *compiler) condition(i int, n *FilterNode, sc scope) error {
	f := n.Field
	if f == nil {
		err := noFieldSchema(n)
		return err
	}
	if sc.inDoc && isElement(f) && sc.elements == nil {
		err := notElementPath(f)
		return err
	}
	if f.Relation != nil {
		err := unresolvableRelation(f, "is evaluated outside SQL only once resolved (ResolveMemberships)")
		return err
	}
	if n.Op == OpSome || n.Op == OpNone {
		err := c.elements(i, n, sc)
		return err
	}
	p := planNode{node: n, field: f, source: sourceOf(f, sc), shape: shapeOf(f)}
	var err error
	switch {
	case isGeoOp(n.Op) && f.DataType == core.FieldTypeGeo:
		err = geoLeaf(&p)
	case n.Op == OpExists || !c.defines(f, n.Op):
		err = unsupportedOperator(f, n.Op)
	case n.Op == OpNull || n.Op == OpNotNull:
		p.presence(truthOf(n.Op == OpNotNull), truthOf(n.Op == OpNull))
	case f.DataType == "":
		err = untypedLeaf(&p)
	case p.shape == shapeDocument:
		err = documentLeaf(&p)
	case p.shape == shapeArray:
		err = containsLeaf(&p)
	default:
		err = scalarLeaf(&p, sc)
	}
	if err != nil {
		return err
	}
	err = c.locate(&p)
	if err != nil {
		return err
	}
	c.plan[i] = p
	return nil
}

// defines reports whether a condition on f takes op: as f's type does
// (typeOperators), or, in a lookup's plan, as a lookup compares a column
// of no declared type (untypedLeaf).
func (c *compiler) defines(f *FieldSchema, op FilterOperator) bool {
	if f.DataType == "" && c.untyped {
		switch op {
		case OpEq, OpNe, OpIn, OpNin, OpNull, OpNotNull:
			return true
		}
		return false
	}
	defines := slices.Contains(typeOperators[f.DataType], op)
	return defines
}

// sourceOf is where a condition on f within sc reads its value. A field
// that is neither an element field nor an element path reads the row, as
// SQL reads a column a condition on elements names.
func sourceOf(f *FieldSchema, sc scope) source {
	switch {
	case isElement(f) && sc.elements != nil:
		return sourceElement
	case isElement(f):
		return sourceRowElement
	case isElementPath(f) && sc.inDoc:
		return sourceElementPath
	}
	return sourceRow
}

// locate finds the position of the column a node reads the row's value
// from, for a plan compiled with positions; a column the row does not
// hold is the error ColumnRow gives.
func (c *compiler) locate(p *planNode) error {
	if c.positions == nil || p.source == sourceElement || p.source == sourceElementPath {
		return nil
	}
	at, err := c.position(p.field)
	p.at = at
	return err
}

func (c *compiler) position(f *FieldSchema) (int32, error) {
	ref := f.ColumnRef()
	at, ok := c.positions(ref)
	if !ok || ref.Column == "" && ref.Expr == "" {
		err := columnError(f, ref)
		return 0, err
	}
	position := int32(at)
	return position, nil
}

// presence makes p a node its value's presence decides.
func (p *planNode) presence(present, absent Truth) {
	p.kind, p.present, p.absent = planPresence, present, absent
}

// operandType is the type p's operands are read in, that of the value it
// meets: a document member's member type, a column's own; member reports
// a member.
func operandType(p *planNode, sc scope) (core.TypeInfo, bool) {
	f := p.field
	member := f.Path != nil
	if p.source == sourceElement {
		member = sc.elements.Path != nil
	}
	if member {
		typeInfo := memberType(f.DataType)
		return typeInfo, true
	}
	info := scalarInfo(f)
	return info, false
}

// operandOf is lit, a filter value compared with a value of field f, read
// in t, and null for SQL NULL: nil, a nil pointer or a NULL Valuer.
func operandOf(f *FieldSchema, t core.TypeInfo, lit any) (s core.Scalar, null bool, err error) {
	stored, null, err := core.StoredValue(lit)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return core.Scalar{}, false, err
	}
	if null {
		return core.Scalar{}, true, nil
	}
	s, err = core.ScalarOf(t, stored)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return core.Scalar{}, false, err
	}
	return s, false, nil
}

// scalarLeaf compiles a comparison, a set or a text match on a scalar.
func scalarLeaf(p *planNode, sc scope) error {
	n, f := p.node, p.field
	t, member := operandType(p, sc)
	p.checked = member && f.DataType == core.FieldTypeTimestamp
	if p.source == sourceRowElement {
		p.extra = &planExtra{}
	}
	switch n.Op {
	case OpEq, OpNe, OpGt, OpGte, OpLt, OpLte:
		operand, null, err := operandOf(f, t, n.Value)
		if err != nil || null {
			p.presence(Unknown, Unknown)
			return err
		}
		p.kind, p.match, p.operand = planCompare, matchOf(n.Op), operand
		if p.extra != nil {
			p.extra.member, _, err = operandOf(f, memberType(f.DataType), n.Value)
		}
		return err
	case OpIn, OpNin:
		err := setLeaf(p, t)
		return err
	}
	pattern, err := textValue(n.Op, n.Value)
	if err != nil {
		return err
	}
	if n.Op != OpContains {
		err = checkLike(pattern)
		if err != nil {
			return err
		}
	}
	p.kind, p.match, p.operand = planText, matchOf(n.Op), core.TextScalar(pattern)
	if p.extra != nil {
		p.extra.member = p.operand
	}
	return nil
}

// setLeaf compiles a `$in` / `$nin` of members read in t: an empty set
// holds no value, and a set of NULLs alone leaves every value Unknown.
func setLeaf(p *planNode, t core.TypeInfo) error {
	n, f := p.node, p.field
	members, err := memberList(n.Op, n.Value)
	if err != nil {
		return err
	}
	p.kind, p.negate = planSet, n.Op == OpNin
	if len(members) == 0 {
		p.presence(truthOf(p.negate), truthOf(p.negate))
		return nil
	}
	held := 0
	for j, m := range members {
		stored, null, err := core.StoredValue(m)
		if err != nil {
			err = fmt.Errorf("$%s member %d: %w", n.Op, j, err)
			return err
		}
		if null {
			p.null = true
			continue
		}
		s, err := core.ScalarOf(t, stored)
		if err != nil {
			err = fmt.Errorf("field %s: %w", f.ExternalName, err)
			return err
		}
		// The members left are at most the set's size: a resolved
		// membership's set may hold thousands.
		p.set.Grow(s, len(members)-j)
		p.set.Add(s)
		held++
		if p.extra != nil {
			m, err := core.ScalarOf(memberType(f.DataType), stored)
			if err != nil {
				err = fmt.Errorf("field %s: %w", f.ExternalName, err)
				return err
			}
			p.extra.members.Grow(m, len(members)-j)
			p.extra.members.Add(m)
		}
	}
	if held == 0 {
		p.presence(Unknown, Unknown)
	}
	return nil
}

// untypedLeaf compiles a comparison on a lookup's column of no declared
// type. The column compares as the scalar its value is, as its store keys
// it (core.CompareCanonical of no type), and a `$eq` or `$ne` as the set of
// its one operand: a text and a number there are unequal, not
// incomparable.
func untypedLeaf(p *planNode) error {
	n := p.node
	if n.Op == OpIn || n.Op == OpNin {
		err := setLeaf(p, core.TypeInfo{})
		return err
	}
	operand, null, err := operandOf(p.field, core.TypeInfo{}, n.Value)
	if err != nil || null {
		p.presence(Unknown, Unknown)
		return err
	}
	p.kind, p.negate = planSet, n.Op == OpNe
	p.set.Add(operand)
	return nil
}

// documentLeaf compiles a comparison of a document: a `$has_key`'s key is
// a string.
func documentLeaf(p *planNode) error {
	n := p.node
	p.kind = planDocument
	if n.Op != OpHasKey {
		return nil
	}
	key, err := textValue(n.Op, n.Value)
	if err != nil {
		return err
	}
	p.operand = core.TextScalar(key)
	return nil
}

// containsLeaf compiles a scalar array's `$contains`, its listed elements
// read as its elements are: a path's in their member type, a column's in
// their own.
func containsLeaf(p *planNode) error {
	n, f := p.node, p.field
	if !core.IsKeyType(f.Elem) {
		err := fmt.Errorf("field %s: type %q has no scalar comparison", f.ExternalName, f.Elem)
		return err
	}
	t := elementInfo(f)
	if f.Path != nil {
		t = memberType(f.Elem)
		p.checked = f.Elem == core.FieldTypeTimestamp
	}
	listed, isList := core.AnySlice(n.Value)
	if !isList {
		listed = []any{n.Value}
	}
	want := make([]core.Scalar, len(listed))
	for j, w := range listed {
		s, _, err := operandOf(f, t, w)
		if err != nil {
			return err
		}
		want[j] = s
	}
	p.kind, p.extra = planContains, &planExtra{want: want}
	return nil
}

// geoLeaf compiles a geo operator on a JSONB point, refusing native
// geometry or geography storage, which only PostGIS evaluates (E2115).
func geoLeaf(p *planNode) error {
	n, f := p.node, p.field
	err := validateGeoValue(f, n.Value)
	if err != nil {
		return err
	}
	cfg := f.GeoConfig
	if cfg != nil && cfg.StorageType != GeoStorageJSONB {
		err = core.NewError(ECodeGeoNotSupported, fmt.Sprintf("geo operator '%s' on native %s storage is not supported by the reference evaluator", n.Op, cfg.StorageType),
			core.WithField(f.ExternalName))
		return err
	}
	holds, err := geoPredicate(n.Op, n.Value)
	if err != nil {
		return err
	}
	lat, lon := geoKeys(f)
	p.kind, p.extra = planGeo, &planExtra{geo: geoPlan{holds: holds, lat: lat, lon: lon}}
	return nil
}

// elements compiles `$some` / `$none`: on a JSON array document, whose
// condition's every field must read its element (checkElementPaths), or on
// a scalar array.
func (c *compiler) elements(i int, n *FilterNode, sc scope) error {
	f := n.Field
	var child *FilterNode
	if len(n.Children) > 0 {
		child = n.Children[0]
	}
	p := planNode{node: n, field: f, source: sourceOf(f, sc), negate: n.Op == OpNone}
	inner := sc
	switch {
	case f.Elements != nil:
		p.kind, p.shape = planDocElements, shapeDocument
		err := checkElementPaths(child)
		if err != nil {
			return err
		}
		inner = scope{inDoc: true}
	case isScalarArray(f):
		p.kind, p.shape = planElements, shapeArray
		p.binds = sc.elements == nil
		if p.binds {
			inner.elements = f
		}
	default:
		err := noElements(n)
		return err
	}
	err := c.locate(&p)
	if err != nil {
		return err
	}
	c.plan[i] = p
	if child == nil {
		return nil
	}
	err = c.compile(child, inner)
	return err
}

// indexedKeySet reports a key set whose keys a plan indexes: at most
// maxKeySetColumns columns, each a column of a key type. Any other is
// compiled as its expansion.
func indexedKeySet(ks *KeySet) bool {
	if len(ks.Fields) > maxKeySetColumns {
		return false
	}
	for _, f := range ks.Fields {
		if f.Path != nil || !core.IsKeyType(f.DataType) {
			return false
		}
	}
	return true
}

func (c *compiler) keySet(i int, n *FilterNode) error {
	ks := n.Keys
	k := &keySetPlan{fields: ks.Fields, at: make([]int32, len(ks.Fields)), index: make(map[keyScalars]struct{}, len(ks.Keys)), keys: make([]keyScalars, len(ks.Keys))}
	for j, f := range ks.Fields {
		if c.positions == nil {
			break
		}
		at, err := c.position(f)
		if err != nil {
			return err
		}
		k.at[j] = at
	}
	for ki, key := range ks.Keys {
		if len(key) != len(ks.Fields) {
			err := fmt.Errorf("%w: key %d has %d values for %d columns", ErrPolicyInvalid, ki, len(key), len(ks.Fields))
			return err
		}
		null := false
		for j, f := range ks.Fields {
			s, isNull, err := operandOf(f, scalarInfo(f), key[j])
			if err != nil {
				return err
			}
			null = null || isNull
			k.keys[ki][j] = s
		}
		k.nullKeys = k.nullKeys || null
		if !null {
			k.index[k.keys[ki]] = struct{}{}
		}
	}
	c.plan[i].kind, c.plan[i].extra = planKeySet, &planExtra{keys: k}
	return nil
}

// frame is the row a plan evaluates and the elements its `$some` / `$none`
// nodes stand at. A row is a Row of domain values (row), or one stored by
// column (cols) or by position (at), whose values the plan reads as the
// columns hold them.
type frame struct {
	row  Row
	cols ColumnRow
	at   PositionRow
	// elem is the element of the scalar array that binds element fields.
	elem core.Scalar
	// doc and docAt are a JSON array document's element, entry docAt of
	// doc; decoded is its element decoded, where doc is nil.
	doc     *Document
	docAt   uint32
	decoded any
}

// truth is node i's truth on fr.
func (pl plan) truth(i int32, fr *frame) (Truth, error) {
	p := &pl[i]
	switch p.kind {
	case planConstant:
		return p.present, nil
	case planAnd, planOr:
		truth, err := pl.logical(i, fr)
		return truth, err
	case planNot:
		t, err := pl.truth(i+1, fr)
		if err != nil {
			return False, err
		}
		truth := negated(t)
		return truth, nil
	case planIsNotTrue:
		t, err := pl.truth(i+1, fr)
		if err != nil {
			return False, err
		}
		if t == True {
			return False, nil
		}
		return True, nil
	case planPresence:
		present, err := fr.present(p)
		if err != nil {
			return False, err
		}
		if present {
			return p.present, nil
		}
		return p.absent, nil
	case planCompare, planSet, planText:
		truth, err := fr.scalarTruth(p)
		return truth, err
	case planDocument:
		v, present, err := fr.documentValue(p)
		if err != nil {
			return False, err
		}
		if !present {
			return Unknown, nil
		}
		truth := documentTruth(p.node.Op, p.node.Value, p.operand.Text(), v)
		return truth, nil
	case planContains:
		truth, err := fr.containsTruth(p)
		return truth, err
	case planElements:
		truth, err := pl.elements(i, fr)
		return truth, err
	case planDocElements:
		truth, err := pl.docElements(i, fr)
		return truth, err
	case planKeySet:
		truth, err := fr.keySetTruth(p.extra.keys)
		return truth, err
	case planGeo:
		truth, err := fr.geoTruth(p)
		return truth, err
	}
	err := fmt.Errorf("filter: plan node %d of kind %d", i, p.kind)
	return False, err
}

// logical folds an `$and`'s or an `$or`'s children by Kleene's logic.
func (pl plan) logical(i int32, fr *frame) (Truth, error) {
	p := &pl[i]
	k := kleene{decides: False}
	if p.kind == planOr {
		k.decides = True
	}
	for c := i + 1; c < p.end; c = pl[c].end {
		t, err := pl.truth(c, fr)
		if err != nil {
			return False, err
		}
		if k.add(t) {
			return t, nil
		}
	}
	logical := k.undecided()
	return logical, nil
}

// scalarTruth is a comparison's, a set's or a text match's truth: Unknown
// on a NULL or absent value.
func (fr *frame) scalarTruth(p *planNode) (Truth, error) {
	if p.source == sourceRowElement {
		scalarTruth, err := fr.rowElementTruth(p)
		return scalarTruth, err
	}
	s, present, err := fr.scalar(p)
	if err != nil || !present {
		return Unknown, err
	}
	scalarTruth, err := p.decide(s, p.operand, &p.set)
	return scalarTruth, err
}

// decide is p's truth on s, a present value, against operand or set.
func (p *planNode) decide(s, operand core.Scalar, set *core.ScalarSet) (Truth, error) {
	if p.checked {
		err := checkedInstant(p.field, s)
		if err != nil {
			return False, err
		}
	}
	switch p.kind {
	case planCompare:
		c, ok := core.CompareScalars(s, operand)
		if !ok {
			err := fmt.Errorf("field %s: a %s value and its operand are incomparable", p.field.ExternalName, p.field.DataType)
			return False, err
		}
		decide := truthOf(p.match.ordered(c))
		return decide, nil
	case planSet:
		in := set.Has(s)
		if !in && p.null {
			return Unknown, nil
		}
		decide := truthOf(in != p.negate)
		return decide, nil
	}
	switch p.match {
	case matchContains:
		decide := truthOf(strings.Contains(s.Text(), operand.Text()))
		return decide, nil
	case matchLike:
		decide := truthOf(MatchLike(s.Text(), operand.Text(), false))
		return decide, nil
	}
	decide := truthOf(MatchLike(s.Text(), operand.Text(), true))
	return decide, nil
}

// checkedInstant refuses s, a timestamp member read by its shape
// (readPathScalar), where it names no instant, as PostgreSQL's cast that
// compares it does: "2026-02-30T00:00:00Z" has the shape and no day. A
// facet and a sort key read the member alike (typedMember).
func checkedInstant(f *FieldSchema, s core.Scalar) error {
	_, err := core.ScalarOf(core.TypeInfo{Type: core.FieldTypeTimestamp}, s.Text())
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return err
	}
	return nil
}

// rowElementTruth is the truth of a condition on an element field outside
// any `$some` / `$none`, on the element the Row holds for it (ElementRow):
// a json.Number, a path's element, compared as a document member, against
// its operand read so; any other value as a value of its type.
func (fr *frame) rowElementTruth(p *planNode) (Truth, error) {
	f := p.field
	v, present, err := fr.rowValue(p)
	if err != nil || !present {
		return Unknown, err
	}
	_, member := v.(json.Number)
	if member {
		m, _, err := heldMember(v, f.DataType)
		if err != nil {
			err = fmt.Errorf("field %s: %w", f.ExternalName, err)
			return False, err
		}
		rowElementTruth, err := p.decide(m, p.extra.member, &p.extra.members)
		return rowElementTruth, err
	}
	s, err := core.ScalarOf(scalarInfo(f), v)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return False, err
	}
	rowElementTruth, err := p.decide(s, p.operand, &p.set)
	return rowElementTruth, err
}

// rowValue is p's field's value in Row's domain: the Row's, or a stored
// row's column read by ColumnValue.
func (fr *frame) rowValue(p *planNode) (any, bool, error) {
	if fr.row != nil {
		row, ok, err := fr.row.Value(p.field)
		return row, ok, err
	}
	raw, err := fr.raw(p.field, p.at)
	if err != nil {
		return nil, false, err
	}
	columnValue, ok, err := ColumnValue(p.field, raw)
	return columnValue, ok, err
}

// raw is the Go value a stored row holds in f's column, at position at of
// a PositionRow.
func (fr *frame) raw(f *FieldSchema, at int32) (any, error) {
	if fr.at != nil {
		raw := fr.at(int(at))
		return raw, nil
	}
	raw, err := fr.cols.column(f)
	return raw, err
}

// scalar is p's field's value, present false for NULL or a member of
// another type: the element its `$some` binds, a member of its document
// element, or the row's.
func (fr *frame) scalar(p *planNode) (core.Scalar, bool, error) {
	f := p.field
	switch p.source {
	case sourceElement:
		return fr.elem, true, nil
	case sourceElementPath:
		elementMember, member, err := fr.elementMember(f)
		return elementMember, member, err
	}
	if f.Path == nil {
		columnScalar, scalar, err := fr.columnScalar(f, p.at)
		return columnScalar, scalar, err
	}
	if fr.row != nil {
		v, present, err := fr.row.Value(f)
		if err != nil || !present {
			return core.Scalar{}, false, err
		}
		m, present, err := heldMember(v, f.DataType)
		if err != nil {
			err = fmt.Errorf("field %s: %w", f.ExternalName, err)
			return core.Scalar{}, false, err
		}
		return m, present, nil
	}
	doc, err := fr.pathDocument(f, p.at)
	if err != nil {
		return core.Scalar{}, false, err
	}
	i, found := doc.path(f.Path.Segments)
	if !found {
		return core.Scalar{}, false, nil
	}
	m, present, err := readPathScalar(doc.scalarAt(i), f.DataType)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return core.Scalar{}, false, err
	}
	return m, present, nil
}

// columnScalar is column field f's value: a stored row's read in its type
// (storedScalar), a Row's domain value read so.
func (fr *frame) columnScalar(f *FieldSchema, at int32) (core.Scalar, bool, error) {
	if fr.row != nil {
		v, present, err := fr.row.Value(f)
		if err != nil || !present {
			return core.Scalar{}, false, err
		}
		s, err := core.ScalarOf(scalarInfo(f), v)
		if err != nil {
			err = fmt.Errorf("field %s: %w", f.ExternalName, err)
			return core.Scalar{}, false, err
		}
		return s, true, nil
	}
	raw, err := fr.raw(f, at)
	if err != nil {
		return core.Scalar{}, false, err
	}
	scalar, ok, err := storedScalar(f, raw)
	return scalar, ok, err
}

// storedScalar is raw, the Go value a row stores in scalar column f, as
// the Scalar ColumnValue's value is read as, false for NULL. A value of a
// type a store holds a column's canonical value in is read without boxing
// it (core.StoredScalarOf); any other through ColumnValue, which reads a
// nil map or slice as NULL.
func storedScalar(f *FieldSchema, raw any) (core.Scalar, bool, error) {
	switch raw.(type) {
	case nil, string, bool, int64, float64:
	default:
		v, present, err := ColumnValue(f, raw)
		if err != nil || !present {
			return core.Scalar{}, false, err
		}
		raw = v
	}
	s, present, err := core.StoredScalarOf(scalarInfo(f), raw)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return core.Scalar{}, false, err
	}
	return s, present, nil
}

// pathDocument is the Document a stored row holds path f's document
// column in, read as PathValue reads it; nil for SQL NULL.
func (fr *frame) pathDocument(f *FieldSchema, at int32) (*Document, error) {
	if isElementPath(f) {
		err := fmt.Errorf("field %s is an element path: read it on an element with ElementRow", f.ExternalName)
		return nil, err
	}
	raw, err := fr.raw(f, at)
	if err != nil {
		return nil, err
	}
	doc, err := readDocument(raw)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return nil, err
	}
	return doc, nil
}

// heldMember is v, a path's member a Row holds in its domain (PathValue's
// value), as a path of type t reads it (readPathScalar); a value of
// another form, which a Row of another domain holds, is read in the
// member's type (memberType), as a comparison of it boxed reads it.
func heldMember(v any, t core.FieldType) (core.Scalar, bool, error) {
	m, present, err := readPathScalar(scalarOf(v), t)
	if err != nil || present {
		return m, present, err
	}
	s, err := core.ScalarOf(memberType(t), v)
	if err != nil {
		return core.Scalar{}, false, err
	}
	return s, true, nil
}

// elementMember is element path f's member of the frame's document
// element: absent where the element holds none at the path, or none of
// its type, an element that is not an object among them.
func (fr *frame) elementMember(f *FieldSchema) (core.Scalar, bool, error) {
	var s jsonScalar
	if fr.doc != nil {
		i, found := fr.doc.pathFrom(fr.docAt, f.Path.Segments)
		if !found {
			return core.Scalar{}, false, nil
		}
		s = fr.doc.scalarAt(i)
	} else {
		v, found, err := decodedMember(f, fr.decoded)
		if err != nil || !found {
			return core.Scalar{}, false, err
		}
		s = scalarOf(v)
	}
	m, present, err := readPathScalar(s, f.DataType)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return core.Scalar{}, false, err
	}
	return m, present, nil
}

// decodedMember is the member element, a decoded JSON array document's
// element, holds at element path f's path; found is false where it holds
// none, and an element that is not decoded JSON is an error.
func decodedMember(f *FieldSchema, element any) (any, bool, error) {
	obj, ok := element.(map[string]any)
	if !ok {
		if isDecodedJSON(element) {
			return nil, false, nil
		}
		err := fmt.Errorf("field %s: element %s is not decoded JSON", f.ExternalName, gowalker.TypeText(reflect.TypeOf(element)))
		return nil, false, err
	}
	v, found := memberAt(obj, f.Path.Segments)
	return v, found, nil
}

// array is p's scalar array: an element path's of the frame's document
// element, a path's of the row's document, or a column's. null reports a
// NULL column or a Row's absent array.
func (fr *frame) array(p *planNode) (a scalarArray, null bool, err error) {
	f := p.field
	if p.source == sourceElementPath {
		a, err = fr.elementArray(f)
		return a, false, err
	}
	if fr.row != nil {
		v, present, err := fr.row.Value(f)
		if err != nil || !present {
			return scalarArray{}, true, err
		}
		a, err = readArray(f, v)
		return a, false, err
	}
	if f.Path != nil {
		doc, err := fr.pathDocument(f, p.at)
		if err != nil {
			return scalarArray{}, false, err
		}
		i, found := doc.path(f.Path.Segments)
		a = memberArray(f, doc, i, found)
		return a, false, nil
	}
	raw, err := fr.raw(f, p.at)
	if err != nil {
		return scalarArray{}, false, err
	}
	v, present, err := ColumnValue(f, raw)
	if err != nil || !present {
		return scalarArray{}, true, err
	}
	a, err = columnArray(f, v)
	return a, false, err
}

// elementArray is element path f's array member of the frame's document
// element, no elements where it holds none.
func (fr *frame) elementArray(f *FieldSchema) (scalarArray, error) {
	if fr.doc != nil {
		i, found := fr.doc.pathFrom(fr.docAt, f.Path.Segments)
		elementArray := memberArray(f, fr.doc, i, found)
		return elementArray, nil
	}
	v, found, err := decodedMember(f, fr.decoded)
	if err != nil {
		return scalarArray{}, err
	}
	a := scalarArray{field: f, reading: readMember}
	items, isList := v.([]any)
	if found && isList {
		a.items = items
	}
	return a, nil
}

// arrayPresent reports a, f's array, present: a column's not NULL, a
// path's holding an element of its type, as PathValue reads it.
func arrayPresent(f *FieldSchema, a *scalarArray, null bool) (bool, error) {
	if null {
		return false, nil
	}
	if f.Path == nil {
		return true, nil
	}
	present, err := a.present()
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return false, err
	}
	return present, nil
}

// documentValue is p's document, geo or any field's value, as ColumnValue
// holds it.
func (fr *frame) documentValue(p *planNode) (any, bool, error) {
	if fr.row != nil {
		row, ok, err := fr.row.Value(p.field)
		return row, ok, err
	}
	raw, err := fr.raw(p.field, p.at)
	if err != nil {
		return nil, false, err
	}
	columnValue, ok, err := ColumnValue(p.field, raw)
	return columnValue, ok, err
}

// present reports p's value present, reading no more of it than its
// presence: a NULL test compares nothing.
func (fr *frame) present(p *planNode) (bool, error) {
	switch {
	case p.shape == shapeArray:
		a, null, err := fr.array(p)
		if err != nil {
			return false, err
		}
		present, err := arrayPresent(p.field, &a, null)
		return present, err
	case p.shape == shapeDocument, p.source == sourceRowElement:
		_, present, err := fr.rowValue(p)
		return present, err
	case p.source == sourceRow && fr.row != nil:
		_, present, err := fr.row.Value(p.field)
		return present, err
	}
	_, present, err := fr.scalar(p)
	return present, err
}

// containsTruth is a scalar array's `$contains`: every listed element
// equals one of its elements, which no NULL one does. An absent array is
// Unknown.
func (fr *frame) containsTruth(p *planNode) (Truth, error) {
	f := p.field
	a, null, err := fr.array(p)
	if err != nil {
		return False, err
	}
	present, err := arrayPresent(f, &a, null)
	if err != nil || !present {
		return Unknown, err
	}
	for _, w := range p.extra.want {
		if w == (core.Scalar{}) {
			return False, nil
		}
		found, err := p.holds(&a, w)
		if err != nil || !found {
			return False, err
		}
	}
	return True, nil
}

// holds reports an element of a equals w.
func (p *planNode) holds(a *scalarArray, w core.Scalar) (bool, error) {
	for i := range a.len() {
		e, present, err := a.scalar(i)
		if err != nil {
			err = fmt.Errorf("field %s: %w", p.field.ExternalName, err)
			return false, err
		}
		if !present {
			continue
		}
		if p.checked {
			err = checkedInstant(p.field, e)
			if err != nil {
				return false, err
			}
		}
		c, ok := core.CompareScalars(e, w)
		if ok && c == 0 {
			return true, nil
		}
	}
	return false, nil
}

// elements is `$some` / `$none` on a scalar array: EXISTS / NOT EXISTS of
// an element its condition holds for, or of any element for none. An
// element of no value of its type, a path's of another type, is none, and
// an absent array has none.
func (pl plan) elements(i int32, fr *frame) (Truth, error) {
	p := &pl[i]
	a, _, err := fr.array(p)
	if err != nil {
		return False, err
	}
	child := i + 1
	sub := fr
	var bound frame
	if p.binds {
		bound = *fr
		sub = &bound
	}
	found := false
	for e := range a.len() {
		s, present, err := a.scalar(e)
		if err != nil {
			err = fmt.Errorf("field %s: %w", p.field.ExternalName, err)
			return False, err
		}
		if !present {
			continue
		}
		if child == p.end {
			found = true
			break
		}
		bound.elem = s
		t, err := pl.truth(child, sub)
		if err != nil {
			return False, err
		}
		if t == True {
			found = true
			break
		}
	}
	elements := truthOf(found != p.negate)
	return elements, nil
}

// docElements is `$some` / `$none` on a JSON array document: EXISTS / NOT
// EXISTS of an element its condition holds for, or of any element, JSON
// null among them, for none. A NULL document, or one that is no array, has
// none.
func (pl plan) docElements(i int32, fr *frame) (Truth, error) {
	p := &pl[i]
	v, present, err := fr.documentValue(p)
	if err != nil {
		return False, err
	}
	child := i + 1
	found := false
	if !present {
		docElements := truthOf(found != p.negate)
		return docElements, nil
	}
	sub := *fr
	d, held := asDocument(v)
	if held {
		top, ok := d.entry(d.top())
		if !ok || top.kind != nodeArray {
			docElements := truthOf(found != p.negate)
			return docElements, nil
		}
		sub.doc, sub.decoded = d, nil
		for e := top.at; e < top.at+top.n && !found; e++ {
			if child == p.end {
				found = true
				break
			}
			sub.docAt = e
			t, err := pl.truth(child, &sub)
			if err != nil {
				return False, err
			}
			found = t == True
		}
		docElements := truthOf(found != p.negate)
		return docElements, nil
	}
	items, err := documentArray(p.field, v)
	if err != nil {
		return False, err
	}
	for _, item := range items {
		if child == p.end {
			found = true
			break
		}
		sub.doc, sub.decoded = nil, item
		d, held := asDocument(item)
		if held {
			sub.doc, sub.docAt = d, d.top()
		}
		t, err := pl.truth(child, &sub)
		if err != nil {
			return False, err
		}
		if t == True {
			found = true
			break
		}
	}
	docElements := truthOf(found != p.negate)
	return docElements, nil
}

// keySetTruth is the key set's truth on the row: True where its columns
// equal one of the keys. A row holding NULL, or one whose read fails, is
// decided as the set's expansion decides it: key by key, column by
// column, a column compared with a NULL key value Unknown.
func (fr *frame) keySetTruth(k *keySetPlan) (Truth, error) {
	var row keyScalars
	var absent [maxKeySetColumns]bool
	var failed [maxKeySetColumns]error
	exact := true
	for j, f := range k.fields {
		s, present, err := fr.columnScalar(f, k.at[j])
		row[j], absent[j], failed[j] = s, !present, err
		exact = exact && present && err == nil
	}
	if exact && !k.nullKeys {
		_, in := k.index[row]
		keySetTruth := truthOf(in)
		return keySetTruth, nil
	}
	if exact {
		_, in := k.index[row]
		if in {
			return True, nil
		}
	}
	unknown := false
	for ki := range k.keys {
		key := &k.keys[ki]
		conj := True
		for j := range k.fields {
			if failed[j] != nil {
				err := failed[j]
				return False, err
			}
			if absent[j] || key[j] == (core.Scalar{}) {
				conj = Unknown
				continue
			}
			if row[j] != key[j] {
				conj = False
				break
			}
		}
		switch conj {
		case True:
			return True, nil
		case Unknown:
			unknown = true
		}
	}
	if unknown {
		return Unknown, nil
	}
	return False, nil
}

// geoTruth is a geo operator on a JSONB point, as PostGIS decides it: a
// NULL point, or a document that holds none, is Unknown.
func (fr *frame) geoTruth(p *planNode) (Truth, error) {
	f := p.field
	v, present, err := fr.documentValue(p)
	if err != nil || !present {
		return Unknown, err
	}
	doc, err := readDocument(v)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return False, err
	}
	g := &p.extra.geo
	pt, ok := doc.point(g.lat, g.lon)
	if !ok {
		return Unknown, nil
	}
	geoTruth := truthOf(g.holds(pt))
	return geoTruth, nil
}
