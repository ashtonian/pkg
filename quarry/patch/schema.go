package patch

import (
	"errors"
	"fmt"
	"iter"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/ashtonian/pkg/quarry/core"
)

// PatchOp represents a JSON Patch operation type.
type PatchOp string

const (
	PatchOpAdd     PatchOp = "add"
	PatchOpRemove  PatchOp = "remove"
	PatchOpReplace PatchOp = "replace"
	PatchOpMove    PatchOp = "move"
	PatchOpCopy    PatchOp = "copy"
	PatchOpTest    PatchOp = "test"

	// PatchOpArrayAppend is the extension to JSON Patch RFC 6902
	// for atomic single-statement array append. BuildPatchSQL renders it
	// to dialect-specific SQL:
	//
	//   Postgres: col = array_append(COALESCE(col, '{}'), $1)
	//   SQLite:   col = json_insert(COALESCE(col, '[]'), '$[#]', $1)
	//
	// Concurrent appenders converge without read-modify-write.
	PatchOpArrayAppend PatchOp = "array_append"
)

// ops are the recognized patch operations, in documentation order.
var ops = []PatchOp{PatchOpAdd, PatchOpRemove, PatchOpReplace, PatchOpMove, PatchOpCopy, PatchOpTest, PatchOpArrayAppend}

// IsValidOp reports whether op is a recognized patch operation.
func IsValidOp(op PatchOp) bool {
	isValidOp := slices.Contains(ops, op)
	return isValidOp
}

// Ops returns the recognized patch operations, in documentation order. The
// slice is the caller's.
func Ops() []PatchOp {
	patchOps := slices.Clone(ops)
	return patchOps
}

// DefaultMaxOperations is the operation limit a PatchSchema has unless its
// MaxOperations is set.
const DefaultMaxOperations = 50

// DefaultMaxRelationValues is the number of keys one operation on a relation
// path may name, once repeats are removed, unless a PatchSchema's
// MaxRelationValues is set.
const DefaultMaxRelationValues = 1000

// PatchSchema defines the paths a resource's patches may write and the
// limits a patch is held to. Build one with NewPatchSchema, or generate it
// with GeneratePatchSchema; AddPath adds a path, and every parse after it
// sees the path. It is safe for concurrent use.
type PatchSchema struct {
	Resource string
	// MaxOperations bounds the operations of one patch; 0 is unlimited.
	MaxOperations int
	// MaxRelationValues bounds the keys one operation on a relation path
	// names, once repeats are removed (E2119); 0 is unlimited.
	MaxRelationValues int

	// mu serializes AddPath; readers load paths without it.
	mu    sync.Mutex
	paths atomic.Pointer[pathSet]
}

// pathSet is one immutable version of a schema's paths: an exact key is
// looked up in byKey, and a wildcard key is tried in patterns, most specific
// first, so resolution is deterministic and a matched pattern always has its
// path schema.
type pathSet struct {
	byKey    map[string]*PathSchema
	patterns []pathPattern
}

// NewPatchSchema builds the schema of resource's patches with paths, keyed by
// JSON Pointer or pattern (a token is a literal, * for exactly one token or
// ** for zero or more), MaxOperations DefaultMaxOperations and
// MaxRelationValues DefaultMaxRelationValues. It refuses a
// key whose token holds * among other characters, a nil path schema and an
// unknown operation. The schema keeps copies of paths' path schemas, so
// changing one after the call changes nothing the schema parses.
func NewPatchSchema(resource string, paths map[string]*PathSchema) (*PatchSchema, error) {
	s := &PatchSchema{Resource: resource, MaxOperations: DefaultMaxOperations, MaxRelationValues: DefaultMaxRelationValues}
	set := &pathSet{byKey: make(map[string]*PathSchema, len(paths))}
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(paths)) {
		err := set.add(key, paths[key])
		if err != nil {
			errs = append(errs, err)
		}
	}
	err := errors.Join(errs...)
	if err != nil {
		err = fmt.Errorf("patch schema %s: %w", resource, err)
		return nil, err
	}
	set.sort()
	s.paths.Store(set)
	return s, nil
}

// AddPath adds a copy of ps to the schema under key, checked as
// NewPatchSchema checks a path; a key the schema already has is refused.
// Parses that start after it see the path, and none sees a partial change.
func (s *PatchSchema) AddPath(key string, ps *PathSchema) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.pathSet()
	_, exists := current.byKey[key]
	if exists {
		err := fmt.Errorf("patch schema %s: path %q is declared twice", s.Resource, key)
		return err
	}
	next := &pathSet{byKey: maps.Clone(current.byKey), patterns: slices.Clone(current.patterns)}
	if next.byKey == nil {
		next.byKey = map[string]*PathSchema{}
	}
	err := next.add(key, ps)
	if err != nil {
		err = fmt.Errorf("patch schema %s: %w", s.Resource, err)
		return err
	}
	next.sort()
	s.paths.Store(next)
	return nil
}

// UpdatePath changes the path schema declared under key: update changes a
// copy, which is checked as NewPatchSchema checks a path and replaces the
// declared one. Parses that start after it see the change, and none sees a
// partial one. A key the schema does not declare is refused.
func (s *PatchSchema) UpdatePath(key string, update func(*PathSchema)) error {
	if update == nil {
		err := fmt.Errorf("patch schema %s: path %q: UpdatePath needs an update", s.Resource, key)
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.pathSet()
	declared, ok := current.byKey[key]
	if !ok {
		err := fmt.Errorf("patch schema %s: path %q is not declared", s.Resource, key)
		return err
	}
	changed := declared.clone()
	update(changed)
	err := checkPathSchema(key, changed)
	if err != nil {
		err = fmt.Errorf("patch schema %s: %w", s.Resource, err)
		return err
	}
	// The key, and so the patterns, are unchanged; a published pathSet is
	// never changed, so the next one shares them.
	next := &pathSet{byKey: maps.Clone(current.byKey), patterns: current.patterns}
	// Published as a copy of its own, so a pointer update kept changes nothing.
	next.byKey[key] = changed.clone()
	s.paths.Store(next)
	return nil
}

// Path returns a copy of the path schema declared under key, a JSON
// Pointer or pattern as given to NewPatchSchema; it does not match
// patterns. Changing the copy changes nothing the schema parses: AddPath
// and UpdatePath change a schema.
func (s *PatchSchema) Path(key string) (*PathSchema, bool) {
	ps, ok := s.pathSet().byKey[key]
	if !ok {
		return nil, false
	}
	pathSchema := ps.clone()
	return pathSchema, true
}

// Paths yields the schema's keys and copies of their path schemas, as Path
// returns them, in key order.
func (s *PatchSchema) Paths() iter.Seq2[string, *PathSchema] {
	set := s.pathSet()
	paths := func(yield func(string, *PathSchema) bool) {
		for _, key := range slices.Sorted(maps.Keys(set.byKey)) {
			pathSchema := set.byKey[key].clone()
			if !yield(key, pathSchema) {
				return
			}
		}
	}
	return paths
}

// keys yields the schema's keys in key order.
func (s *PatchSchema) keys() iter.Seq[string] {
	keys := slices.Values(slices.Sorted(maps.Keys(s.pathSet().byKey)))
	return keys
}

// reaching returns the first key, in key order, that admits pointer or a
// path below it.
func (s *PatchSchema) reaching(pointer string) (string, bool) {
	tokens := pointerTokens(pointer)
	for key := range s.keys() {
		pattern := pathPattern{text: key, tokens: pointerTokens(key)}
		if pattern.reaches(tokens) {
			return key, true
		}
	}
	return "", false
}

// Clone returns a deep copy of the schema: it parses as s does, and its
// paths can be added to or changed without changing s. Validators are
// shared.
func (s *PatchSchema) Clone() *PatchSchema {
	if s == nil {
		return nil
	}
	out := &PatchSchema{Resource: s.Resource, MaxOperations: s.MaxOperations, MaxRelationValues: s.MaxRelationValues}
	set := s.pathSet()
	next := &pathSet{byKey: make(map[string]*PathSchema, len(set.byKey)), patterns: slices.Clone(set.patterns)}
	for key, ps := range set.byKey {
		next.byKey[key] = ps.clone()
	}
	out.paths.Store(next)
	return out
}

func (p *PathSchema) clone() *PathSchema {
	out := *p
	out.AllowedOps = slices.Clone(p.AllowedOps)
	out.Validators = slices.Clone(p.Validators)
	out.EnumValues = slices.Clone(p.EnumValues)
	out.Bounds = p.Bounds.Clone()
	out.Relation = p.Relation.Clone()
	out.RelationKey = slices.Clone(p.RelationKey)
	pathSchema := &out
	return pathSchema
}

// pathSet is the schema's current paths; none for a zero PatchSchema.
func (s *PatchSchema) pathSet() *pathSet {
	set := s.paths.Load()
	if set != nil {
		return set
	}
	p := &pathSet{}
	return p
}

// resolve returns the path schema for a request path: its exact key, else
// the most specific pattern that matches it.
func (set *pathSet) resolve(path string) (*PathSchema, bool) {
	ps, ok := set.byKey[path]
	if ok {
		return ps, true
	}
	tokens := pointerTokens(path)
	for _, pattern := range set.patterns {
		if pattern.matches(tokens) {
			pathSchema := set.byKey[pattern.text]
			return pathSchema, true
		}
	}
	return nil, false
}

func (set *pathSet) add(key string, ps *PathSchema) error {
	pattern, err := parsePattern(key)
	if err != nil {
		err = fmt.Errorf("path: %w", err)
		return err
	}
	err = checkPathSchema(key, ps)
	if err != nil {
		return err
	}
	// The schema is safe for concurrent use only while nothing outside it
	// can change what it parses with.
	set.byKey[key] = ps.clone()
	if pattern.isWildcard() {
		set.patterns = append(set.patterns, pattern)
	}
	return nil
}

// checkPathSchema refuses a missing path schema and an unknown operation.
func checkPathSchema(key string, ps *PathSchema) error {
	if ps == nil {
		err := fmt.Errorf("path %q has no path schema", key)
		return err
	}
	for _, op := range ps.AllowedOps {
		if !IsValidOp(op) {
			err := fmt.Errorf("path %q: unknown patch operation %q", key, op)
			return err
		}
	}
	return nil
}

func (set *pathSet) sort() { slices.SortFunc(set.patterns, compareSpecificity) }

// PathSchema defines a single patchable path.
type PathSchema struct {
	AllowedOps []PatchOp
	DataType   core.FieldType
	// SQLType distinguishes declared JSON from native driver-value storage.
	SQLType core.SQLType
	// GoType is the Go type the path's value decodes into (the struct
	// field's type, pointer included). It drives parse-time validation so an
	// accepted operation always applies: numeric range against the exact
	// kind, nullability (a field accepts null or remove when its type holds
	// NULL, core.IsNullableType: a pointer, slice, map or interface, or a
	// type such as sql.NullInt64 whose zero value writes NULL and scans NULL
	// back; inside a document, where encoding/json writes null), array
	// element types, and the shape of struct / map values. A nullable
	// wrapper (core.NullWrapperOf) validates as its value's type. nil —
	// hand-built schemas — validates by DataType alone over the widest
	// numeric domain and admits null.
	GoType reflect.Type
	// Wire is the form operations give the path's value in: core.WireString
	// for a bool, integer or float field tagged json:",string", whose value
	// is a JSON string ("42", not 42), as encoding/json writes the field.
	// Values normalize from it, so SQL binds and validators see the number.
	// A relation path's wire is each key's: its target key's.
	Wire       core.Wire
	Validators []Validator
	// EnumValues is the path's `enum` allowlist (also a Validator), for
	// schema discovery.
	EnumValues []string
	// Bounds are the path's minlen, maxlen, min and max bounds (also a
	// Validator) and its minitems and maxitems element counts (checked on
	// an array set whole, and by Nullable), for schema discovery.
	Bounds    core.Bounds
	SQLColumn string
	// Required are the writes that must give the path's member a value:
	// those its field's required tag names (core.Field.MemberRules), and
	// in a create schema WriteCreate for a key column the body carries
	// (GenerateCreateSchema). A create or a replace body it holds must name
	// the member; a patch, which need not name it, may neither remove it
	// nor set it to null.
	Required core.WriteOperations

	// Relation is non-nil when the path patches an M2M relation rather
	// than a scalar column. When set, BuildPatchSQL emits
	// junction INSERT/DELETE statements into PatchSQLResult.RelationOps
	// instead of touching SQLColumn (which is "" for relation paths).
	// AllowedOps for a generated relation path is the relation-verb subset
	// (replace / add / remove), so the parser refuses RFC 6902's
	// move/copy/test there (E2064); BuildPatchSQL refuses one a hand-built
	// schema allows (E2117).
	Relation *core.RelationSchema
	// RelationKey are a membership path's target key columns when the key
	// has several (RelationPath): each key is a JSON array of a value per
	// column, normalized to a core.Key. A one-column key's type is GoType's
	// element.
	RelationKey []RelationKey
}

// Nullable reports whether the path accepts null: its Go type can hold
// null, and null does not clear it to an empty array its least element count
// refuses. Unknown types (GoType nil) are treated as nullable.
func (p *PathSchema) Nullable() bool {
	nullable := p.GoType == nil || acceptsNull(p.GoType, p.Bounds)
	return nullable
}

// clearedValue is what removing the path, or setting it to null, stores:
// nil (SQL NULL) for pointers, interfaces, types such as sql.NullInt64 whose
// zero value is NULL, and untyped paths, and the empty value for a slice or
// map. Slice and map columns are usually NOT NULL with
// an empty default, where NULL fails the write, and empty is a valid cleared
// value for a nullable one too — so clearing empties them on every backend.
func (p *PathSchema) clearedValue() any {
	if p == nil || p.GoType == nil || p.Relation != nil {
		return nil
	}
	switch {
	case clearsToEmptySlice(p.GoType):
		clearedValue := reflect.MakeSlice(p.GoType, 0, 0).Interface()
		return clearedValue
	case p.GoType.Kind() == reflect.Map:
		clearedValue := reflect.MakeMap(p.GoType).Interface()
		return clearedValue
	}
	return nil
}

// wholeValue is what op, an add, replace or remove of its whole field,
// leaves there, and whether op cleared the field: op's value, or for a
// remove or a null the path's clearedValue, nil where it clears to SQL
// NULL. Apply and every SQL path start from it, so members written after a
// clear, or a clear after members, leave one value on every backend.
func wholeValue(op *PatchOperation) (value any, cleared bool) {
	if op.Op == PatchOpRemove || op.Value == nil {
		value = op.Schema.clearedValue()
		return value, true
	}
	return op.Value, false
}

// clearsToEmptySlice reports a slice type a clear empties; []byte and
// json.RawMessage clear to NULL.
func clearsToEmptySlice(t reflect.Type) bool {
	ok := t.Kind() == reflect.Slice && t.Elem().Kind() != reflect.Uint8
	return ok
}

// acceptsNull reports whether a path of Go type t bounded by b accepts null:
// t can hold null, and null does not clear it to an empty array b refuses.
func acceptsNull(t reflect.Type, b core.Bounds) bool {
	ok := core.IsNullableType(t) && !mustHoldElement(t, b)
	return ok
}

// mustHoldElement reports a slice path, which a clear empties, whose least
// element count is above zero.
func mustHoldElement(t reflect.Type, b core.Bounds) bool {
	holdElement := b.MinItems != nil && *b.MinItems > 0 && clearsToEmptySlice(t)
	return holdElement
}

// AllowsOp checks whether op is in the path's allowed ops list.
func (p *PathSchema) AllowsOp(op PatchOp) bool {
	allowsOp := slices.Contains(p.AllowedOps, op)
	return allowsOp
}

// RefusesClear reports whether a replace of the field p with value, written
// whole, clears it where its operations allow no remove: value is null (a
// typed nil pointer included), p is nullable and no relation's, and
// p.AllowedOps lacks remove. A parser refuses such a replace (E2064); a
// body written whole over a stored row holds it to the stored NULL
// instead. A null for a field that is not nullable clears nothing: a
// parser refuses it as it refuses on every path (E2077).
func (p *PathSchema) RefusesClear(value any) bool {
	null := normalizeNilPointer(value) == nil
	refuses := null && p.Nullable() && clearsStored(p, PatchOpReplace, nil, 1) && !p.AllowsOp(PatchOpRemove)
	return refuses
}

// PatchOperation represents a validated patch operation.
type PatchOperation struct {
	Op   PatchOp
	Path string
	From string
	// Value is what the operation writes: nil for a remove of a field and
	// for a move or copy, whose value is read from the document as the patch
	// applies. A relation's remove holds the members it removes, and a test
	// the document it compares.
	Value any
	// Schema is the path schema the operation was validated against: the
	// schema's own, shared with every parse of the path, so it is read,
	// never changed. PatchSchema.Path returns a copy to change.
	Schema *PathSchema
	// fromSchema is a move's or copy's source path schema.
	fromSchema *PathSchema
	// array is, for an add at the end of a native array field ("/tags/-"),
	// the field's path schema, and element the value normalized as the
	// field's element, as an array_append's value is: the add is an append
	// to the field (BuildPatchSQL).
	array   *PathSchema
	element any

	// Merge marks an op derived from an RFC 7396 merge patch whose value is
	// an object — it requires RECURSIVE merge semantics, not whole-value
	// replace. The apply path deep-merges via
	// internal/jsonmerge; BuildPatchSQL compiles it to json_patch on SQLite
	// and per-level jsonb construction on PostgreSQL, so sibling keys survive.
	Merge bool
	// mergedWhole is, for a merge into a typed document (mergeWritesWhole),
	// the merged object written whole, as its type writes it: what the merge
	// stores where the column holds no object to merge into, such as NULL.
	// nil for any other operation. wholeRefusal is, where that whole write
	// is refused (a member it leaves without a value a patch needs, or a
	// member constraint it breaks), the error of an update that meets such
	// a column (Precondition.Err).
	mergedWhole  any
	wholeRefusal *core.Error
	// emptiable are the maps and lists of the field's typed document, each
	// by its members' names below the field, that the operation may leave
	// empty and the document's type leaves out when they are empty: the
	// parent of an entry a remove takes out, and a map whose merge only
	// deletes keys. An update drops each one it leaves empty, after the
	// field's last operation, so the document is one its type writes
	// (dropEmptied). fromEmptiable are those of a move's source field, which
	// the move removes its source from.
	emptiable     [][]string
	fromEmptiable [][]string
}

// appends reports whether op appends one element to a native array: an
// array_append, or an add at the array's end.
func (op *PatchOperation) appends() bool {
	appends := op.Op == PatchOpArrayAppend || op.array != nil
	return appends
}

// appended is the element an appending op appends.
func (op *PatchOperation) appended() any {
	if op.array != nil {
		return op.element
	}
	return op.Value
}

// arrayPath is the path of the array an appending op appends to.
func (op *PatchOperation) arrayPath() string {
	if op.array != nil {
		arrayPath := fieldPath(op)
		return arrayPath
	}
	return op.Path
}

// columnSchema is the path schema of the column op writes: the array's for
// an add at its end, op.Schema otherwise.
func (op *PatchOperation) columnSchema() *PathSchema {
	if op.array != nil {
		return op.array
	}
	return op.Schema
}

// ParsedPatch is a validated patch: what Parser.Parse and ParseOps make of a
// JSON Patch document, and ParseMergePatch and ParseMergePatchMap of a merge
// patch.
type ParsedPatch struct {
	Operations []*PatchOperation
	// AffectedPaths are the paths the operations write, sorted and once each:
	// a move's source included, a test's path not.
	AffectedPaths []string

	// schema is the schema the parser validated the patch against; a patch
	// without one was not produced by a parser (ErrUnparsed).
	schema *PatchSchema
	// policy is the policy ApplyPolicy held the patch to.
	policy *PatchPolicyConstraints
	// indexed reports operations a JSON Patch document's client wrote, so a
	// refusal of one names its index; a merge patch's and a document's
	// members are named by their path alone.
	indexed bool
	// findings are the constraints the patch breaks (Findings).
	findings []Finding
}

// ParsedFor reports whether a parser validated the patch against schema: a
// resource applies and compiles only the patches it parsed.
func (p *ParsedPatch) ParsedFor(schema *PatchSchema) bool {
	parsedFor := p != nil && schema != nil && p.schema == schema
	return parsedFor
}

// AuditInfo returns a map of audit-relevant information.
func (p *ParsedPatch) AuditInfo() map[string]any {
	info := map[string]any{
		"operation_count": len(p.Operations),
		"affected_paths":  p.AffectedPaths,
	}
	if p.policy != nil {
		info["forbidden_path_count"] = len(p.policy.forbidden)
		info["value_constraint_count"] = len(p.policy.constraints)
		info["validator_count"] = len(p.policy.validators)
	}
	return info
}
