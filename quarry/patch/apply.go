package patch

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"unsafe"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/exactjson"
	"github.com/ashtonian/pkg/quarry/internal/jsonmerge"
)

// ErrUnparsed is returned for a ParsedPatch no parser produced: one assembled
// by hand, whose operations skipped validation, or an operation without a
// path schema. Build patches with Parser.Parse, Parser.ParseOps,
// ParseMergePatch or ParseMergePatchMap.
var ErrUnparsed = errors.New("patch: not produced by a parser")

// checkParsed refuses a patch no parser produced.
func checkParsed(parsed *ParsedPatch) error {
	if parsed == nil {
		err := fmt.Errorf("%w: the patch is nil", ErrUnparsed)
		return err
	}
	if parsed.schema == nil {
		err := fmt.Errorf("%w: the patch records no schema", ErrUnparsed)
		return err
	}
	for i, op := range parsed.Operations {
		if op == nil || op.Schema == nil {
			err := fmt.Errorf("%w: operation %d has no path schema", ErrUnparsed, i)
			return err
		}
	}
	return nil
}

// Applier applies parsed patches to Go values of T: the counterpart of
// BuildPatchSQL for a value held in memory. Top-level replace, add and
// remove set struct fields directly; every other operation applies through
// T's JSON document, RFC 6902 operations with github.com/evanphx/json-patch
// and merge objects with RFC 7396. It is safe for concurrent use.
type Applier[T any] struct {
	applier *applier
}

// applier is an Applier without T: its rules, and the apply path over a
// reflect.Value of T. Go compiles a generic type's methods once for each
// type argument, so Applier[T] keeps to converting from and to T, and a
// program's patched types do not each compile the apply path again.
type applier struct {
	// copyBudget bounds the bytes a patch's copies may add
	// (ParserConfig.MaxPatchCopyBytes; 0 is unlimited).
	copyBudget int64
	gen        *core.SchemaGenerator
	// fieldNameTag names fields as the patch schemas do.
	fieldNameTag string
	// fields maps a top-level patch path's field name to T's field.
	fields map[string]*core.Field
	// columns maps a column to T's field holding it (RowApplier).
	columns map[string]*core.Field
	// unwritable are the names in fields that core.Field.CheckWritable
	// refuses, sorted (CheckSchema).
	unwritable []string
	// quoted maps each of fields encoding/json quotes (core.Field.Quoted)
	// to a one-member struct holding it under the string option, which its
	// document is read and written through.
	quoted map[*core.Field]reflect.Type
}

// NewApplier builds the applier for T, naming fields with gen, the generator
// T's patch schemas came from, within cfg's copy budget. A nil cfg is
// core.DefaultConfig.
func NewApplier[T any](gen *core.SchemaGenerator, cfg *core.ParserConfig) (*Applier[T], error) {
	a, err := newApplier(gen, cfg, reflect.TypeFor[T]())
	if err != nil {
		return nil, err
	}
	typed := &Applier[T]{applier: a}
	return typed, nil
}

// newApplier is NewApplier's applier for typ, T.
func newApplier(gen *core.SchemaGenerator, cfg *core.ParserConfig, typ reflect.Type) (*applier, error) {
	if gen == nil {
		err := errors.New("patch: NewApplier needs the schema generator")
		return nil, err
	}
	cfg = cfg.Effective()
	walk, err := gen.StructFields(typ)
	if err != nil {
		err = fmt.Errorf("patch: walking fields: %w", err)
		return nil, err
	}
	fields := patchFields(gen, walk)
	a := &applier{
		copyBudget:   cfg.MaxPatchCopyBytes,
		gen:          gen,
		fieldNameTag: gen.FieldNameTag(),
		fields:       fields,
		columns:      columnFields(gen, walk),
		unwritable:   unwritableFields(fields),
		quoted:       quotedForms(fields),
	}
	return a, nil
}

// patchFields maps each top-level patch field name to T's field, by the
// same walk the schemas came from. A hidden server field is addressed by its
// column, unless a visible field has that name.
func patchFields(gen *core.SchemaGenerator, walk *core.StructFields) map[string]*core.Field {
	m := make(map[string]*core.Field, walk.Len())
	for f := range walk.Fields() {
		if !f.Hidden() {
			m[f.External()] = f
		}
	}
	for f := range walk.Fields() {
		if !f.Hidden() {
			continue
		}
		name, ok := serverFieldName(gen, f)
		if ok {
			_, taken := m[name]
			if !taken {
				m[name] = f
			}
		}
	}
	return m
}

// columnFields maps each column to T's field holding it. A field whose
// column the generator refuses is in no schema, so no patch writes it.
func columnFields(gen *core.SchemaGenerator, walk *core.StructFields) map[string]*core.Field {
	m := make(map[string]*core.Field, walk.Len())
	for f := range walk.Fields() {
		column, ok, err := gen.FieldColumn(f)
		if err == nil && ok {
			m[column] = f
		}
	}
	return m
}

// unwritableFields returns the names of the fields a patch cannot write
// (core.Field.CheckWritable), sorted.
func unwritableFields(fields map[string]*core.Field) []string {
	var names []string
	for name, f := range fields {
		err := f.CheckWritable()
		if err != nil {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// quotedMember is the one member of a quoted field's struct.
const quotedMember = "value"

// quotedForms builds applier.quoted.
func quotedForms(fields map[string]*core.Field) map[*core.Field]reflect.Type {
	forms := make(map[*core.Field]reflect.Type)
	for _, f := range fields {
		if !f.Quoted() {
			continue
		}
		tag := reflect.StructTag("json:" + strconv.Quote(quotedMember+",string"))
		forms[f] = reflect.StructOf([]reflect.StructField{{Name: "Value", Type: f.Type(), Tag: tag}})
	}
	return forms
}

// document is target as the operations read it: each top-level field one
// of them names, under its patch name, as encoding/json writes its value in
// a T, numbers exact. A field behind a nil embedded pointer is not there.
// encoding/json writes a field through its address only where it reaches T
// through a pointer, which decides whether a MarshalJSON with a pointer
// receiver runs, so target is read as it was given.
func (a *applier) document(target reflect.Value, ops []*PatchOperation) (map[string]any, error) {
	root := reflect.ValueOf(target.Interface())
	for root.Kind() == reflect.Pointer {
		if root.IsNil() {
			err := errors.New("patch: cannot apply a patch to a nil pointer")
			return nil, err
		}
		root = root.Elem()
	}
	doc := map[string]any{}
	for _, op := range ops {
		for _, path := range []string{op.Path, op.From} {
			if path == "" {
				continue
			}
			tokens, err := core.ParsePointer(path)
			if err != nil || len(tokens) == 0 {
				err = fmt.Errorf("patch: invalid field path %q", path)
				return nil, err
			}
			name := tokens[0]
			field, ok := a.fields[name]
			_, read := doc[name]
			if !ok || read {
				continue
			}
			value, err := field.Value(root)
			if err != nil {
				continue // behind a nil embedded pointer
			}
			doc[name], err = a.fieldDocument(field, value)
			if err != nil {
				err = fmt.Errorf("patch: encoding field %s: %w", name, err)
				return nil, err
			}
		}
	}
	return doc, nil
}

// fieldDocument is the document of value, the field f's: a nullable
// wrapper's value, or null, as its column holds it, where encoding/json
// would write the wrapper's own fields.
func (a *applier) fieldDocument(f *core.Field, value reflect.Value) (any, error) {
	w, wrapped := wrapperField(f)
	if wrapped {
		doc, err := wrappedDocument(w, value)
		return doc, err
	}
	form, ok := a.quoted[f]
	if !ok {
		encoded := value.Interface()
		if value.CanAddr() {
			encoded = value.Addr().Interface()
		}
		doc, err := valueDocument(encoded)
		return doc, err
	}
	holder := reflect.New(form)
	holder.Elem().Field(0).Set(value)
	encoded := holder.Elem().Interface()
	if value.CanAddr() {
		encoded = holder.Interface()
	}
	doc, err := valueDocument(encoded)
	if err != nil {
		return nil, err
	}
	members, ok := doc.(map[string]any)
	if !ok {
		err = fmt.Errorf("%s encodes as no object", gowalker.TypeText(form))
		return nil, err
	}
	quoted := members[quotedMember]
	return quoted, nil
}

// valueDocument is v as encoding/json writes it, decoded with numbers
// exact.
func valueDocument(v any) (any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var doc any
	err = core.StdlibJSON{}.Decode(data, &doc)
	return doc, err
}

// setField sets dst, the field f, from its document: NULL for a nullable
// wrapper's null, and otherwise what encoding/json decodes into the field of
// a T.
func (a *applier) setField(dst reflect.Value, f *core.Field, doc any) error {
	w, wrapped := wrapperField(f)
	if wrapped {
		err := assignWrapped(dst, w, doc)
		return err
	}
	form, ok := a.quoted[f]
	if !ok {
		value, err := decodeInto(dst.Type(), doc)
		if err != nil {
			return err
		}
		dst.Set(value)
		return nil
	}
	holder, err := decodeInto(form, map[string]any{quotedMember: doc})
	if err != nil {
		return err
	}
	dst.Set(holder.Field(0))
	return nil
}

// decodeInto is doc, a document value, decoded into a new value of t.
func decodeInto(t reflect.Type, doc any) (reflect.Value, error) {
	data, err := json.Marshal(doc)
	if err != nil {
		return reflect.Value{}, err
	}
	value := reflect.New(t)
	err = core.StdlibJSON{}.Decode(data, value.Interface())
	if err != nil {
		return reflect.Value{}, err
	}
	elem := value.Elem()
	return elem, nil
}

// wrappedDocument is the document value of v, a wrapper or a pointer to
// one: its value as encoding/json writes it, nil while it is NULL.
func wrappedDocument(w core.NullWrapper, v reflect.Value) (any, error) {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil, nil
		}
		v = v.Elem()
	}
	held, valid := w.Held(v)
	if !valid {
		return nil, nil
	}
	doc, err := valueDocument(held.Interface())
	return doc, err
}

// assignWrapped sets dst, a wrapper field, from its document value: NULL
// for nil, else the value decoded into the wrapper's value type.
func assignWrapped(dst reflect.Value, w core.NullWrapper, doc any) error {
	if doc == nil {
		dst.SetZero()
		return nil
	}
	value, err := decodeInto(w.ValueType(), doc)
	if err != nil {
		return err
	}
	err = assignValue(dst, value.Interface())
	return err
}

// wrapperField is the layout of f's type, pointers stripped, when it is a
// nullable wrapper; false for a nil field.
func wrapperField(f *core.Field) (core.NullWrapper, bool) {
	if f == nil {
		return core.NullWrapper{}, false
	}
	t := f.Type()
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	nullWrapperOf, wrapperOf := core.NullWrapperOf(t)
	return nullWrapperOf, wrapperOf
}

// CheckSchema refuses a schema with a path that would write a field of T
// the applier cannot write: one promoted through an unexported embedded
// pointer (core.Field.CheckWritable), reached by an exact key or a pattern.
// GeneratePatchSchema refuses such a field's tags; this refuses a path added
// by hand (PatchSchema.AddPath). New checks its schemas once they
// are customized; a caller composing a schema and an applier itself checks
// the finished schema, or Apply fails the write.
func (a *Applier[T]) CheckSchema(schema *PatchSchema) error {
	err := a.applier.checkSchema(schema)
	return err
}

func (a *applier) checkSchema(schema *PatchSchema) error {
	if schema == nil {
		return nil
	}
	for _, name := range a.unwritable {
		key, ok := schema.reaching(core.FormatPointer(name))
		if !ok {
			continue
		}
		err := a.fields[name].CheckWritable()
		err = fmt.Errorf("patch schema %s: path %s: %w", schema.Resource, key, err)
		return err
	}
	return nil
}

// Apply applies a parsed patch to target and returns the patched value. It
// never writes target or anything target points to: the patch writes a
// workingCopy, so a patch that succeeds and one that fails part-way alike
// leave the caller's value, and any pointer it kept to an embedded parent,
// as they were. A patch no parser produced is ErrUnparsed, and one with
// findings ErrUnjudged: the value would hold what they refuse.
func (a *Applier[T]) Apply(parsed *ParsedPatch, target T) (T, error) {
	out := target
	err := a.applier.apply(parsed, reflect.ValueOf(&out).Elem())
	if err != nil {
		var zero T
		return zero, err
	}
	return out, nil
}

// apply is Apply, over out, a settable copy of the target that it patches:
// what out shares with the target, a pointer target's value or an embedded
// parent, it copies before writing (workingCopy).
func (a *applier) apply(parsed *ParsedPatch, out reflect.Value) error {
	err := checkParsed(parsed)
	if err != nil {
		return err
	}
	err = checkJudged(parsed)
	if err != nil {
		return err
	}
	kind := out.Kind()
	if kind == reflect.Pointer && out.IsNil() {
		err = errors.New("patch: cannot apply a patch to a nil pointer")
		return err
	}
	if canApplyDirect(parsed) {
		err = a.applyDirect(parsed, out)
		return err
	}
	err = a.applyDocument(parsed, out)
	return err
}

// workingCopy is the copy of a target that one Apply writes. It starts
// shallow: an embedded pointer a field is promoted through still points into
// the caller's value until field gives the copy its own parent.
type workingCopy struct {
	// root is the copy's struct, addressable.
	root reflect.Value
	// owned are the embedded parents field allocated.
	owned []unsafe.Pointer
}

// newWorkingCopy makes out, a settable copy of the target, the copy one
// Apply writes: a pointer target's value is copied first, so out points at
// a value of its own.
func newWorkingCopy(out reflect.Value) *workingCopy {
	w := &workingCopy{root: out}
	kind := out.Kind()
	if kind == reflect.Pointer {
		pointee := reflect.New(out.Type().Elem())
		pointee.Elem().Set(out.Elem())
		out.Set(pointee)
		w.root = pointee.Elem()
	}
	return w
}

// field returns f's field in the copy, ready to write. Each embedded pointer
// on f's route is first pointed at a parent the copy owns: a nil one at a new
// parent, as encoding/json allocates it, and one the copy still shares with
// the caller at a copy of that parent. A parent is copied once, so every
// write through it lands in the same copy. A field promoted through an
// unexported embedded pointer, whose parent can be neither, is refused
// before anything is written.
func (w *workingCopy) field(f *core.Field) (reflect.Value, error) {
	err := f.CheckWritable()
	if err != nil {
		return reflect.Value{}, err
	}
	v, err := f.SettableThrough(w.root, w.own)
	if err != nil {
		return reflect.Value{}, err
	}
	if !v.CanSet() {
		err = fmt.Errorf("field %s cannot be set", f.GoName())
		return reflect.Value{}, err
	}
	return v, nil
}

// own points p, an embedded pointer in the copy, at a parent the copy owns.
// field has refused every route through an unexported embedded pointer, so
// p is settable.
func (w *workingCopy) own(p reflect.Value) error {
	matched := !p.IsNil() && slices.Contains(w.owned, p.UnsafePointer())
	if matched {
		return nil
	}
	parent := reflect.New(p.Type().Elem())
	if !p.IsNil() {
		parent.Elem().Set(p.Elem())
	}
	p.Set(parent)
	w.owned = append(w.owned, parent.UnsafePointer())
	return nil
}

// canApplyDirect reports a patch whose operations are all top-level replace,
// add or remove (no nested paths, merge objects, move, copy or test),
// ordinary scalar merge patches included.
func canApplyDirect(parsed *ParsedPatch) bool {
	for _, op := range parsed.Operations {
		if op.Op != PatchOpReplace && op.Op != PatchOpRemove && op.Op != PatchOpAdd {
			return false
		}
		if op.Merge {
			// An RFC 7396 object deep-merges into the existing value; a
			// whole-field set would drop sibling keys.
			return false
		}
		tokens, err := core.ParsePointer(op.Path)
		if err != nil || len(tokens) != 1 {
			return false
		}
	}
	return true
}

// applyDirect sets struct fields directly via reflection, avoiding all
// serialization.
func (a *applier) applyDirect(parsed *ParsedPatch, target reflect.Value) error {
	out := newWorkingCopy(target)
	for _, op := range parsed.Operations {
		tokens, err := core.ParsePointer(op.Path)
		if err != nil || len(tokens) != 1 {
			err = fmt.Errorf("patch: direct apply: path %q is not a top-level field", op.Path)
			return err
		}
		fieldName := tokens[0]
		fv, err := a.writable(out, fieldName, op.Path)
		if err != nil {
			return err
		}
		value, cleared := wholeValue(op)
		if op.Schema.SQLType.IsJSON() {
			assignStoredJSONErr := assignStoredJSON(fv, value)
			if assignStoredJSONErr != nil {
				err = core.NewError(ECodePatchValueInvalid, fmt.Sprintf("setting JSON field %s: %v", fieldName, assignStoredJSONErr),
					core.WithPath(op.Path), core.WithCause(assignStoredJSONErr))
				return err
			}
			continue
		}
		if cleared {
			if value == nil {
				fv.SetZero()
			} else {
				// clearedValue is a fresh value on every call: the result's own.
				fv.Set(reflect.ValueOf(value))
			}
			continue
		}
		err = assignValue(fv, value)
		if err != nil {
			invalid := core.NewError(ECodePatchValueInvalid, fmt.Sprintf("setting field %s: %v", fieldName, err),
				core.WithPath(op.Path), core.WithCause(err))
			return invalid
		}
	}
	return nil
}

// writable is the working copy's field for a top-level patch path name,
// ready to set. The schema validated the path, so a field that is missing or
// cannot be set is drift between the schema's field tags and T: an error,
// never a skipped operation. A field the copy cannot write is no
// core.Error: construction refuses its path (GeneratePatchSchema,
// CheckSchema), so only a schema completed by hand and never checked
// reaches it, the server's fault and not the request's.
func (a *applier) writable(w *workingCopy, name, path string) (reflect.Value, error) {
	field, ok := a.fields[name]
	if !ok {
		err := core.NewError(ECodePatchFieldNotFound, fmt.Sprintf("schema-validated path %q has no matching %q-tagged struct field on %s", path, a.fieldNameTag, gowalker.TypeText(w.root.Type())),
			core.WithPath(path))
		return reflect.Value{}, err
	}
	fv, err := w.field(field)
	if err != nil {
		err = fmt.Errorf("patch: writing %s: %w", path, err)
		return reflect.Value{}, err
	}
	return fv, nil
}

// assignStoredJSON stores a declared JSON column's value with the decoder SQL
// row scanning uses, so a value applied in Go reads as one read back from the
// database.
func assignStoredJSON(dst reflect.Value, value any) error {
	if value == nil {
		dst.SetZero()
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	dst.SetZero()
	err = exactjson.For(dst.Type()).UnmarshalPresent(data, dst.Addr().Interface())
	return err
}

// assignValue stores a normalized patch value into dst through one checked,
// recursive conversion: integers and floats are range-checked against dst's
// exact kind (no wrap, no truncation), strings reach encoding.TextUnmarshaler
// destinations (time.Time, uuid.UUID), pointers are allocated and assigned
// through, a nullable wrapper (core.NullWrapperOf) holds the value Valid,
// and composite kinds (slices, maps, structs) decode through their JSON,
// every leaf range-checked. dst never shares memory with v: a
// value that can (a map, a slice, an interface holding a document) is
// decoded afresh, so each result is its own, and changing it changes
// neither the patch nor another result.
func assignValue(dst reflect.Value, v any) error {
	t := dst.Type()
	if v == nil {
		dst.SetZero()
		return nil
	}
	kind := t.Kind()
	if kind == reflect.Pointer {
		elem := reflect.New(t.Elem())
		err := assignValue(elem.Elem(), v)
		if err != nil {
			return err
		}
		dst.Set(elem)
		return nil
	}
	rv := reflect.ValueOf(v)
	rvType := rv.Type()
	if rvType == t && !sharesMemory(t) {
		dst.Set(rv)
		return nil
	}
	w, wrapped := core.NullWrapperOf(t)
	if wrapped {
		// A wrapper's column holds its value (columnType), which the
		// wrapper holds Valid.
		held := reflect.New(t).Elem()
		err := assignValue(w.Set(held), v)
		if err != nil {
			return err
		}
		dst.Set(held)
		return nil
	}
	text, vOK := v.(string)
	if vOK {
		tu, ok := dst.Addr().Interface().(encoding.TextUnmarshaler)
		if ok {
			err := tu.UnmarshalText([]byte(text))
			return err
		}
	}
	kind = t.Kind()
	switch kind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := core.NormalizeInt(v, t.Kind())
		if err != nil {
			return err
		}
		dst.SetInt(n)
		return nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := core.NormalizeUint(v, t.Kind())
		if err != nil {
			return err
		}
		dst.SetUint(n)
		return nil
	case reflect.Float32, reflect.Float64:
		f, err := core.NormalizeFloat(v, t.Kind())
		if err != nil {
			return err
		}
		dst.SetFloat(f)
		return nil
	case reflect.String:
		s, ok := v.(string)
		if !ok {
			err := fmt.Errorf("assigning %s to %s: incompatible types", gowalker.TypeText(reflect.TypeOf(v)), gowalker.TypeText(t))
			return err
		}
		dst.SetString(s)
		return nil
	case reflect.Bool:
		b, ok := v.(bool)
		if !ok {
			err := fmt.Errorf("assigning %s to %s: incompatible types", gowalker.TypeText(reflect.TypeOf(v)), gowalker.TypeText(t))
			return err
		}
		dst.SetBool(b)
		return nil
	case reflect.Interface:
		// A scalar is shared safely, and no document decodes into an
		// interface with methods: it holds the value parsed.
		matched := rv.Type().AssignableTo(t) && (!sharesMemory(rv.Type()) || t.NumMethod() > 0)
		if matched {
			dst.Set(rv)
			return nil
		}
	}
	decoded, err := decodeInto(t, v)
	if err != nil {
		err = fmt.Errorf("assigning %s to %s: %w", gowalker.TypeText(reflect.TypeOf(v)), gowalker.TypeText(t), err)
		return err
	}
	dst.Set(decoded)
	return nil
}

// sharesMemory reports whether two values of t can share memory that one
// of them changes: t is, or holds in an element or a field, a map, slice,
// pointer, interface, channel or function. A string shares only memory no
// one changes.
func sharesMemory(t reflect.Type) bool {
	kind := t.Kind()
	switch kind {
	case reflect.Map, reflect.Slice, reflect.Pointer, reflect.Interface, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		return true
	case reflect.Array:
		ok := sharesMemory(t.Elem())
		return ok
	case reflect.Struct:
		for i := range t.NumField() {
			field := t.Field(i)
			if sharesMemory(field.Type) {
				return true
			}
		}
	}
	return false
}

// dropEmptiedAt drops from doc, the target's document form, each of the
// members emptiable names below the field path names that holds an empty
// object or an empty array (dropEmptied).
func dropEmptiedAt(doc map[string]any, path string, emptiable [][]string) error {
	if len(emptiable) == 0 {
		return nil
	}
	tokens, err := core.ParsePointer(path)
	if err != nil {
		err = fmt.Errorf("patch: path %q: %w", path, err)
		return err
	}
	dropEmptied(doc[tokens[0]], emptiable)
	return nil
}

// applyDocument applies a patch through the target's document form: read
// the fields the operations name as JSON (document), apply each run of
// RFC 6902 operations with json-patch and each RFC 7396 merge object with
// jsonmerge, then decode the changed fields. Every other field keeps its
// value, neither encoded nor decoded.
func (a *applier) applyDocument(parsed *ParsedPatch, target reflect.Value) error {
	doc, err := a.document(target, parsed.Operations)
	if err != nil {
		return err
	}

	ops := parsed.Operations
	run := &jsonPatchRun{operations: ops, copyBudget: a.copyBudget}
	for i := 0; i < len(ops); {
		op := ops[i]
		switch {
		case op.Merge:
			// RFC 7396: nested keys merge, nested nulls delete, siblings
			// survive. Merge operations are top-level.
			tokens, pointerErr := core.ParsePointer(op.Path)
			if pointerErr != nil || len(tokens) != 1 {
				err = fmt.Errorf("patch: merge path %q is not a top-level field", op.Path)
				return err
			}
			value, err := wireValue(op)
			if err != nil {
				return err
			}
			merged, err := mergeField(op, doc[tokens[0]], value)
			if err != nil {
				return err
			}
			doc[tokens[0]] = merged
			i++
		case op.Op == PatchOpTest:
			// RFC 6902 §4.6: the target must exist and equal the value as
			// JSON — numbers by value, so 1.0 equals 1. json-patch compares
			// numbers by their spelling and treats a missing member as null,
			// so the test is decided here, against the document as it stands
			// at this step.
			err = testValue(doc, op, i)
			if err != nil {
				return err
			}
			i++
		case op.Op == PatchOpCopy || op.Op == PatchOpMove:
			value, exists := pointerValue(doc, op.From)
			if exists {
				err = validateTransferValue(op, value, i)
				if err != nil {
					return err
				}
			}
			w, err := wireOp(op)
			if err != nil {
				return err
			}
			doc, err = run.apply(doc, []map[string]any{w}, []int{i})
			if err != nil {
				return err
			}
			i++
		case op.appends():
			// An append, and an add at a native array's end, is `add
			// <array>/-`, preceded by `add <array> []` when the array is
			// missing or null at this step: the SQL backends' COALESCE to
			// empty.
			array := op.arrayPath()
			steps := []map[string]any{addOp(array+"/-", op.appended())}
			current, ok := pointerValue(doc, array)
			if !ok || current == nil {
				steps = append([]map[string]any{addOp(array, []any{})}, steps...)
			}
			doc, err = run.apply(doc, steps, slices.Repeat([]int{i}, len(steps)))
			if err != nil {
				return err
			}
			i++
		default:
			j := i
			var (
				wire    []map[string]any
				indexes []int
			)
			for j < len(ops) && !ops[j].Merge && ops[j].Op != PatchOpTest && !ops[j].appends() && ops[j].Op != PatchOpCopy && ops[j].Op != PatchOpMove {
				w, err := wireOp(ops[j])
				if err != nil {
					return err
				}
				wire = append(wire, w)
				indexes = append(indexes, j)
				j++
			}
			doc, err = run.apply(doc, wire, indexes)
			if err != nil {
				return err
			}
			i = j
		}
	}
	// What the patch leaves empty of the maps and lists a type leaves out
	// when they are empty is dropped after its last operation, as the
	// composed update drops it.
	for _, op := range ops {
		err = dropEmptiedAt(doc, op.Path, op.emptiable)
		if err != nil {
			return err
		}
		err = dropEmptiedAt(doc, op.From, op.fromEmptiable)
		if err != nil {
			return err
		}
	}

	storage := make(map[string]core.SQLType)
	var names []string
	for _, op := range parsed.Operations {
		if op.Op == PatchOpTest {
			continue
		}
		paths := []string{op.Path}
		if op.Op == PatchOpMove {
			paths = append(paths, op.From)
		}
		for _, path := range paths {
			tokens, err := core.ParsePointer(path)
			if err != nil || len(tokens) == 0 {
				err = fmt.Errorf("patch: invalid field path %q", path)
				return err
			}
			name := tokens[0]
			field, ok := a.fields[name]
			if !ok {
				err = core.NewError(ECodePatchFieldNotFound, fmt.Sprintf("patch path %q has no writable struct field", path),
					core.WithPath(path))
				return err
			}
			_, seen := storage[name]
			if !seen {
				info, err := a.gen.FieldType(field)
				if err != nil {
					err = fmt.Errorf("patch: field %s: %w", name, err)
					return err
				}
				storage[name] = info.SQLType
				names = append(names, name)
			}
		}
	}
	// Decode only changed fields: an unrelated custom decoder must neither
	// transform untouched state nor reject an otherwise valid update.
	out := newWorkingCopy(target)
	for _, name := range names {
		pointer := core.FormatPointer(name)
		dst, err := a.writable(out, name, pointer)
		if err != nil {
			return err
		}
		value, exists := doc[name]
		if storage[name].IsJSON() {
			err = assignStoredJSON(dst, value)
			if err != nil {
				err = core.NewError(ECodePatchValueInvalid, fmt.Sprintf("setting JSON field %s: %v", name, err),
					core.WithPath(pointer), core.WithCause(err))
				return err
			}
			continue
		}
		if !exists {
			dst.SetZero()
			continue
		}
		err = a.setField(dst, a.fields[name], value)
		if err != nil {
			err = core.NewError(ECodePatchValueInvalid, fmt.Sprintf("setting field %s: %v", name, err),
				core.WithPath(pointer), core.WithCause(err))
			return err
		}
	}
	return nil
}

// mergeField is value, op's merge object, merged into stored, its field's
// document: where the field holds no object and op writes its merged
// object whole (PatchOperation.mergedWhole), that object, or the refusal
// of it, as the SQL update writes it.
func mergeField(op *PatchOperation, stored, value any) (any, error) {
	_, object := stored.(map[string]any)
	if op.mergedWhole == nil || object {
		merged := jsonmerge.Apply(stored, value)
		return merged, nil
	}
	if op.wholeRefusal != nil {
		return nil, op.wholeRefusal
	}
	whole, err := documentValue(op.mergedWhole)
	return whole, err
}

// validateTransferValue validates a copy's or move's source value, resolved
// from the document as the operation applies (after the operations before
// it), against its destination.
func validateTransferValue(op *PatchOperation, value any, index int) error {
	tokens, err := core.ParsePointer(op.Path)
	if err == nil {
		err = checkNullability(op.Schema, PatchOpAdd, value, len(tokens))
	}
	if err == nil {
		var members []*memberError
		value, members, err = normalizeOpValue(op.Schema, PatchOpAdd, value, len(tokens), operationPatch)
		if err == nil && len(members) > 0 {
			err = members[0]
		}
	}
	if err == nil {
		for _, validate := range op.Schema.Validators {
			err = validate(value)
			if err != nil {
				break
			}
		}
	}
	if err == nil && len(tokens) == 1 {
		violations := memberViolations(op.Schema, value)
		if len(violations) > 0 {
			err = fmt.Errorf("member %s: %w", violations[0].below, violations[0].cause)
		}
	}
	if err != nil {
		err = core.NewError(ECodePatchValueInvalid, fmt.Sprintf("invalid transfer to path %q at index %d: %v", op.Path, index, err),
			core.WithPath(op.Path), core.WithIndex(index), core.WithCause(err))
		return err
	}
	return nil
}

// testValue evaluates a test operation against doc.
func testValue(doc map[string]any, op *PatchOperation, index int) error {
	fail := func(msg string) error {
		err := core.NewError(ECodePatchValueInvalid, fmt.Sprintf("test operation %d: %s", index, msg),
			core.WithPath(op.Path), core.WithIndex(index))
		return err
	}
	current, ok := pointerValue(doc, op.Path)
	if !ok {
		err := fail(fmt.Sprintf("path %s does not exist", op.Path))
		return err
	}
	have, err := core.NormalizeJSON(current)
	if err != nil {
		err = fail(fmt.Sprintf("value at %s: %v", op.Path, err))
		return err
	}
	value, err := wireValue(op)
	if err != nil {
		return err
	}
	want, err := core.NormalizeJSON(value)
	if err != nil {
		err = fail(fmt.Sprintf("test value: %v", err))
		return err
	}
	if !core.JSONEqual(have, want) {
		err = fail(fmt.Sprintf("value at %s does not equal the test value", op.Path))
		return err
	}
	return nil
}

// wireOp renders a parsed operation as an RFC 6902 operation object.
func wireOp(op *PatchOperation) (map[string]any, error) {
	topLevel := false
	tokens, parsePointerErr := core.ParsePointer(op.Path)
	if parsePointerErr == nil && len(tokens) == 1 {
		topLevel = true
	}
	// Top-level schema fields exist even when omitempty omits their current
	// value, so writing or clearing one adds the value it leaves
	// (wholeValue), as the direct path sets it; nested JSON members keep
	// RFC 6902's existence requirements.
	if topLevel && (op.Op == PatchOpAdd || op.Op == PatchOpReplace || op.Op == PatchOpRemove) {
		value, cleared := wholeValue(op)
		if cleared {
			entries := addOp(op.Path, value)
			return entries, nil
		}
		wire, err := wireValue(op)
		if err != nil {
			return nil, err
		}
		entries := addOp(op.Path, wire)
		return entries, nil
	}
	value, err := wireValue(op)
	if err != nil {
		return nil, err
	}
	w := map[string]any{memberOp: string(op.Op), memberPath: op.Path}
	switch op.Op {
	case PatchOpMove, PatchOpCopy:
		w[memberFrom] = op.From
	case PatchOpRemove:
	default:
		w[memberValue] = value
	}
	return w, nil
}

// wireValue is op's value as the target's JSON document holds it: a
// quoted field's (PathSchema.Wire) in its wire form, which the document
// decodes back into the field from.
func wireValue(op *PatchOperation) (any, error) {
	v, err := core.ToWire(op.Schema.Wire, op.Value)
	if err != nil {
		err = core.NewError(ECodePatchValueInvalid, fmt.Sprintf("value for path %s: %v", op.Path, err),
			core.WithPath(op.Path), core.WithCause(err))
		return nil, err
	}
	return v, nil
}

// addOp is the RFC 6902 operation adding value at path.
func addOp(path string, value any) map[string]any {
	op := map[string]any{memberOp: string(PatchOpAdd), memberPath: path, memberValue: value}
	return op
}

// pointerValue reads the value at a JSON Pointer in a decoded document,
// reporting whether it exists.
func pointerValue(doc map[string]any, pointer string) (any, bool) {
	tokens, err := core.ParsePointer(pointer)
	if err != nil {
		return nil, false
	}
	var cur any = doc
	for _, tok := range tokens {
		switch node := cur.(type) {
		case map[string]any:
			v, ok := node[tok]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(tok)
			if err != nil || i < 0 || i >= len(node) {
				return nil, false
			}
			cur = node[i]
		default:
			return nil, false
		}
	}
	return cur, true
}
