package patch

import (
	"bytes"
	"encoding"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/jsonkeys"
	"github.com/ashtonian/pkg/quarry/internal/jsonmerge"
)

// checkJSONMembers rejects members of data, a value encoded as JSON, that a
// decode into t would silently discard, inside typed maps, arrays and
// embedded structs too. A type with its own UnmarshalJSON owns what it
// reads.
func checkJSONMembers(t reflect.Type, data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	err := dec.Decode(reflect.New(t).Interface())
	if err != nil {
		err = fmt.Errorf("value does not fit %s: %w", gowalker.TypeText(t), err)
		return err
	}
	return nil
}

// memberError is the failure of an operation that would leave a member of a
// typed document as the document's type never writes it: missing, where the
// type always writes it, or empty, where the type leaves it out. The
// operation itself can be carried out, and what it leaves decodes into the
// type, so the row can be judged; SQL would store that document as it is.
type memberError struct {
	// below is the member's JSON Pointer below the operation's path, empty
	// for the member the operation names.
	below string
	// container marks the fixed-size array holding the member the
	// operation names instead, whose length the operation would change.
	container bool
	reason    string
}

func (e *memberError) Error() string { return e.reason }

// pointer is the member's JSON Pointer, for an operation on path.
func (e *memberError) pointer(path string) string {
	if !e.container {
		member := path + e.below
		return member
	}
	tokens, err := core.ParsePointer(path)
	if err != nil || len(tokens) == 0 {
		return path
	}
	holder := core.FormatPointer(tokens[:len(tokens)-1]...)
	return holder
}

// newMemberError is the failure of member name of the object being merged.
func newMemberError(name, format string, args ...any) *memberError {
	failure := &memberError{below: core.FormatPointer(name), reason: fmt.Sprintf(format, args...)}
	return failure
}

// membersOf are members, those of the value a merge names name and the
// document holds as key, as members of the object around it.
func membersOf(name, key string, members []*memberError) []*memberError {
	around := make([]*memberError, len(members))
	for i, member := range members {
		around[i] = &memberError{below: core.FormatPointer(key) + member.below, reason: fmt.Sprintf("member %q: %s", name, member.reason)}
	}
	return around
}

// normalizeMergeValue is normalizeTypedMerge of v where ps declares a
// document's type and v merges into it, else normalizeOpValue's value. An
// object for a column that holds the text its type writes is refused
// (mergeIntoWrittenText).
func normalizeMergeValue(ps *PathSchema, op PatchOp, v any) (any, []*memberError, error) {
	obj, object := v.(map[string]any)
	if !object || ps.GoType == nil || ps.Relation != nil {
		mergeValue, members, err := normalizeOpValue(ps, op, v, 1, operationPatch)
		return mergeValue, members, err
	}
	err := mergeIntoWrittenText(ps)
	if err != nil {
		return nil, nil, err
	}
	t := ps.GoType
	if mergeWritesWhole(ps) {
		// A column that holds no object takes the merged object whole
		// (mergedWhole), so the merge reaches only a stored document, even
		// of a nullable type.
		t = derefType(t)
	}
	mergeValue, members, err := normalizeTypedMerge(t, obj, true, ps.SQLType.IsJSON())
	return mergeValue, members, err
}

// writesItself reports whether ps is a document column that holds the text
// its type's driver.Valuer writes (core.TypeInfo.WritesItself): a struct,
// a map or a list of documents in a column not declared JSON. That text
// need not be JSON, so the database can neither merge into it nor reach a
// member or an element of it. A list of scalars, whose elements a SQL
// update reaches only by appending, is left to the update's composition,
// where the catalog says whether its column is a native array holding them
// (appendToWrittenText); a path with no column is applied in Go, where the
// type is what encoding/json writes.
func writesItself(ps *PathSchema) bool {
	document := ps.DataType == core.FieldTypeObject || ps.DataType == core.FieldTypeJSON
	if !document || ps.SQLColumn == "" || ps.GoType == nil || ps.Relation != nil {
		return false
	}
	writes := pathType(ps).WritesItself()
	return writes
}

// writtenTextError is why the database cannot reach inside the column ps,
// which holds the text its type writes.
func writtenTextError(ps *PathSchema) error {
	err := fmt.Errorf("column %q holds whatever text %s's Value method writes, which need not be JSON, so the database cannot reach inside it; "+
		"write the field whole, or declare the column JSON so that it holds the value's JSON: quarry.ColumnType(%q, core.SQLJSONB), or storage:%q or storage:%q on the field for a column of text or json",
		ps.SQLColumn, gowalker.TypeText(columnType(ps.GoType)), ps.SQLColumn, core.StorageText, core.StorageJSON)
	return err
}

// mergeIntoWrittenText refuses a merge patch's object for the column ps
// where it holds the text its struct or map type writes (writesItself). An
// object merges into no list, declared JSON or not, which the merge itself
// reports.
func mergeIntoWrittenText(ps *PathSchema) error {
	if !writesItself(ps) {
		return nil
	}
	kind := derefType(ps.GoType).Kind()
	if kind != reflect.Struct && kind != reflect.Map {
		return nil
	}
	err := writtenTextError(ps)
	return err
}

// wholeWrites are the columns, by path, that the operations of a patch so
// far write whole. An operation below one of them folds into the value
// written, in Go, rather than reaching what the column stores
// (folder.document).
type wholeWrites map[string]bool

// note records op, an operation the parse took, where it writes its column
// whole: a replace, an add, a remove, a move or a copy of the column
// itself.
func (w wholeWrites) note(op *PatchOperation) {
	tokens, err := core.ParsePointer(op.Path)
	if err != nil || len(tokens) != 1 {
		return
	}
	switch op.Op {
	case PatchOpReplace, PatchOpAdd, PatchOpRemove, PatchOpMove, PatchOpCopy:
		w[core.FormatPointer(tokens[0])] = true
	}
}

// belowText refuses an operation that reaches below the column path's
// first token names, a member or an element of it, where that column holds
// the text its type writes (writesItself) and no earlier operation of the
// patch writes it whole.
func (w wholeWrites) belowText(schema *PatchSchema, path string) error {
	tokens, err := core.ParsePointer(path)
	if err != nil {
		return err
	}
	if len(tokens) < 2 {
		return nil
	}
	columnPath := core.FormatPointer(tokens[0])
	if w[columnPath] {
		return nil
	}
	column, ok := schema.pathSet().resolve(columnPath)
	if !ok || !writesItself(column) {
		return nil
	}
	refused := writtenTextError(column)
	return refused
}

// mergeWritesWhole reports whether a merge patch's object into the field ps
// writes the merged object whole where the column holds no object to merge
// into, such as NULL (mergedWhole): a struct document, which its type writes
// with every member, that encoding/json decodes (no core.CustomJSON) and
// that writes no text of its own (no driver.Valuer). A map's merge into {}
// is the object its type writes, each new entry supplied whole, and an
// untyped document takes the merge into {}, as RFC 7396 merges into a
// target that is no object.
func mergeWritesWhole(ps *PathSchema) bool {
	if ps.GoType == nil || ps.Relation != nil {
		return false
	}
	t := derefType(ps.GoType)
	kind := t.Kind()
	if kind != reflect.Struct || core.CustomJSON(t) {
		return false
	}
	info := core.TypeOf(t)
	writes := !info.Valuer
	return writes
}

// mergedWhole is merge, a merge patch's object into the field ps as sent,
// merged into no document and written whole as its type writes it, with a
// patch's defaults: what the merge stores where the column holds no
// object. The failures are why that whole write is refused: a member it
// leaves without a value a patch needs (resolveDocument), and a member
// constraint it breaks (memberViolations).
func mergedWhole(ps *PathSchema, merge any) (any, []stepFailure, error) {
	patch, err := documentOf(merge)
	if err != nil {
		return nil, nil, err
	}
	document := jsonmerge.Apply(nil, patch)
	whole, members, err := normalizeOpValue(ps, PatchOpReplace, document, 1, operationPatch)
	if err != nil {
		return nil, nil, err
	}
	var failures []stepFailure
	for _, member := range members {
		failures = append(failures, invalidValue(member)...)
	}
	failures = append(failures, memberViolations(ps, whole)...)
	return whole, failures, nil
}

// normalizeTypedMerge preserves the set of supplied members. Full replacement
// normalization would fill omitted struct fields with zeros and overwrite siblings.
// present means the existing canonical document necessarily contains this object.
// Nullable objects and map entries can be absent, so their patch must also be a
// complete canonical value when applied to an empty object.
//
// A member the merge writes whole, a value neither an object nor null, is
// resolved for a patch first (resolveMergeMembers). A merge that could
// leave members of the document as t never writes them, or without a value
// a patch needs, is returned whole, with a failure for each in a fixed
// order: those of the members it writes whole, then an object's supplied
// members by name, then the ones it lacks. An error is of a merge that
// cannot be carried out, and comes with the members found before it.
func normalizeTypedMerge(t reflect.Type, obj map[string]any, present, declared bool) (any, []*memberError, error) {
	for t.Kind() == reflect.Pointer {
		present = false
		t = t.Elem()
	}
	if untypedDocument(t) {
		typedMerge, err := documentValue(obj)
		return typedMerge, nil, err
	}
	if core.CustomJSON(t) {
		err := customObjectMerge(t)
		return nil, nil, err
	}

	rules, err := rulesOf(t)
	if err != nil {
		return nil, nil, err
	}
	obj, members, err := resolveMergeMembers(rules, obj)
	if err != nil {
		return nil, members, err
	}
	out := make(map[string]any, len(obj))
	kind := t.Kind()
	switch kind {
	case reflect.Map:
		// A member names its key as encoding/json decodes one (an integer
		// kind in base 10, a type with text methods through them) and is
		// written under the name encoding/json writes for that key, so the
		// stored document holds one spelling per key and "01" merges into
		// "1". A string key without text methods is its own name.
		canonicalize := declared || t.Key().Kind() != reflect.String
		sources := make(map[string]string, len(obj))
		for _, name := range slices.Sorted(maps.Keys(obj)) {
			value := obj[name]
			canonical := name
			if canonicalize {
				_, key, err := jsonkeys.CanonicalMapKey(t.Key(), name)
				if err != nil {
					return nil, members, err
				}
				canonical = key
				err = claimJSONMapKey(sources, name, canonical)
				if err != nil {
					return nil, members, err
				}
			}
			if value == nil {
				out[canonical] = nil // map members can actually disappear
				continue
			}
			n, nested, err := normalizeMergeMember(t.Elem(), value, false, declared)
			members = append(members, membersOf(name, canonical, nested)...)
			if err != nil {
				err = fmt.Errorf("member %q: %w", name, err)
				return nil, members, err
			}
			out[canonical] = n
		}
		return out, members, nil
	case reflect.Struct:
		fields, err := mergeStructFields(t)
		if err != nil {
			return nil, members, err
		}
		// Decode once to check the entire input, including unknown nested
		// fields. Only the members the merge names are encoded again: one it
		// leaves out keeps what the document stores, and its zero value may
		// encode to nothing (core.Date's).
		decoded, err := decodeTyped(t, obj)
		if err != nil {
			return nil, members, err
		}
		textMarshaler := reflect.TypeFor[encoding.TextMarshaler]()
		if t.Implements(textMarshaler) {
			err = fmt.Errorf("object merge into %s, which does not encode an object, is not supported; set it whole with JSON Patch add", gowalker.TypeText(t))
			return nil, members, err
		}
		// Sorted, as the map branch is: the first failure reported must not
		// depend on map order.
		for _, name := range slices.Sorted(maps.Keys(obj)) {
			value := obj[name]
			field, ok := fields[name]
			if !ok {
				err = fmt.Errorf("unknown or noncanonical JSON member %q in %s", name, gowalker.TypeText(t))
				return nil, members, err
			}
			if value == nil {
				switch {
				case rules.members[name].rules.Required.Has(core.WritePatch):
					members = append(members, newMemberError(name, "member %q is required on patch, so a merge cannot delete it", name))
				case rewritesRemovedMember(field):
					members = append(members, rewrittenMember(t, name, field))
				}
				out[name] = nil
				continue
			}
			// The decode allocated any embedded struct the member is
			// promoted from.
			var decodedMember reflect.Value
			decodedMember, err = field.Value(decoded.Elem())
			if err != nil {
				err = fmt.Errorf("member %q: %w", name, err)
				return nil, members, err
			}
			if jsonFieldOmitted(field, decodedMember) {
				members = append(members, newMemberError(name, "JSON member %q is omitted by %s when it is empty; use null to delete it", name, gowalker.TypeText(t)))
				// The type's encoding holds no form of it: the client's stands.
				out[name], err = documentValue(value)
				if err != nil {
					err = fmt.Errorf("member %q: %w", name, err)
					return nil, members, err
				}
				continue
			}
			// An object merges into the member, checked as a merge; any other
			// value is the member written whole, as a whole write writes it,
			// and an array still needs a fixed-size array's exact length,
			// which decoding would fill or cut.
			var n any
			_, object := value.(map[string]any)
			if object {
				var below []*memberError
				n, below, err = normalizeMergeMember(field.Type(), value, present && !fieldOmits(field), declared)
				members = append(members, membersOf(name, name, below)...)
			} else {
				n, _, err = writtenMember(field.Type(), field.Tags().FieldNameOptions, value, true, declared)
				_, array := core.AnySlice(value)
				if err == nil && array && !declared {
					_, err = normalizeTyped(field.Type(), value)
				}
			}
			if err == nil && declared {
				err = rejectCustomObjectMerge(field.Type(), value, n)
			}
			if err != nil {
				err = fmt.Errorf("member %q: %w", name, err)
				return nil, members, err
			}
			out[name] = n
		}
		if !present {
			members = append(members, unsuppliedMembers(t, fields, decoded.Elem(), out)...)
		}
		return out, members, nil
	default:
		err := fmt.Errorf("merging an object into %s: it holds no members", gowalker.TypeText(t))
		return nil, nil, err
	}
}

// unsuppliedMembers are the failures of a merge into struct t, which may be
// absent, of each member of fields the type writes of decoded, the merge's
// object decoded, that the merge, normalized as out, does not supply: merged
// into no object, it would leave them out. A member the type leaves out, as
// it is empty or behind an embedded struct's nil pointer, needs none.
func unsuppliedMembers(t reflect.Type, fields map[string]*core.Field, decoded reflect.Value, out map[string]any) []*memberError {
	var members []*memberError
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		_, supplied := out[name]
		if supplied {
			continue
		}
		field := fields[name]
		value, err := field.Value(decoded)
		if err != nil || jsonFieldOmitted(field, value) {
			continue
		}
		members = append(members, newMemberError(name, "object merge into %s, which may be absent, must supply member %q", gowalker.TypeText(t), name))
	}
	return members
}

// resolveMergeMembers is obj, a merge patch's object into a document of the
// rules' type, with each member it writes whole, a value neither an object,
// which merges, nor null, which deletes, resolved as a patch resolves the
// value of a member it writes (typedMember.resolve), and the members that
// leaves without a value a patch needs, by their pointers below obj. obj is
// not changed.
func resolveMergeMembers(rules *documentRules, obj map[string]any) (map[string]any, []*memberError, error) {
	if rules == nil || (rules.kind != reflect.Struct && rules.kind != reflect.Map) {
		return obj, nil, nil
	}
	r := newDocumentResolver(operationPatch)
	out := obj
	changed := false
	for _, name := range slices.Sorted(maps.Keys(obj)) {
		value := obj[name]
		_, object := value.(map[string]any)
		null := jsonNil(reflect.ValueOf(value))
		if object || null {
			continue
		}
		var resolved any
		var valueChanged bool
		var err error
		at := []string{name}
		if rules.kind == reflect.Map {
			resolved, valueChanged, err = r.entry(rules, value, 1, at)
		} else {
			member, named := rules.members[name]
			if !named {
				// The merge refuses a member no field takes.
				continue
			}
			resolved, _, valueChanged, err = r.member(member, value, 1, at)
		}
		if err != nil {
			err = fmt.Errorf("member %q: %w", name, err)
			return nil, r.failures, err
		}
		if !valueChanged {
			continue
		}
		if !changed {
			out = maps.Clone(obj)
			changed = true
		}
		out[name] = resolved
	}
	return out, r.failures, nil
}

// resolveDocument is v, the value a write serving operation sets a field of
// type t to whole, resolved to t's members: the one place a whole write
// decides what its document leaves out. A struct member the document
// leaves out, or sends as a null its type holds none of, has no value: it
// takes its default for operation, else is refused where operation
// requires it, else takes its zero value, which the decode gives it, but
// for a struct held by value whose members' rules fill it, written as an
// object that names no member (documentResolver.missing). A map entry, or
// a list element within the document, sent as such a null takes its
// element's zero value, a struct's as an object that names no member. The
// members refused come back as memberErrors, by their pointers below the
// field. v is not changed: a document this resolves is a copy.
func resolveDocument(t reflect.Type, operation writeOperation, v any) (any, []*memberError, error) {
	rules, err := rulesOf(t)
	if err != nil {
		return nil, nil, err
	}
	r := newDocumentResolver(operation)
	resolved, _, err := r.value(rules, v, 0, nil)
	if err != nil {
		return nil, nil, err
	}
	return resolved, r.failures, nil
}

// documentResolver resolves a decoded document written whole as a value of
// a Go type, for the write it serves (resolveDocument), by the type's rules
// (rulesOf). A type that decodes itself (core.CustomJSON) owns what it
// reads, an interface or json.RawMessage holds any document, and a Go
// value that is no decoded document is its type's already. onPath holds
// the objects and lists being resolved: a Go value that holds itself is
// left at the cycle, which encoding it then refuses. failures are the
// members left without a value they need, in the order found. root names
// the value resolved where it is itself a member (typedMember.resolve).
type documentResolver struct {
	operation writeOperation
	onPath    map[uintptr]bool
	failures  []*memberError
	root      string
}

func newDocumentResolver(operation writeOperation) *documentResolver {
	r := &documentResolver{operation: operation, onPath: map[uintptr]bool{}}
	return r
}

// fail records the member at at, the pointer's tokens below the value
// resolved, as left without a value it needs, for reason.
func (r *documentResolver) fail(at []string, format string, args ...any) {
	failure := &memberError{below: core.FormatPointer(at...), reason: r.phrase(at) + " " + fmt.Sprintf(format, args...)}
	r.failures = append(r.failures, failure)
}

// phrase names the member at at in a message: by its name, and by its
// pointer below the value resolved where it is nested deeper; the value
// itself by its root name.
func (r *documentResolver) phrase(at []string) string {
	if len(at) == 0 {
		root := fmt.Sprintf("member %q", r.root)
		return root
	}
	name := fmt.Sprintf("member %q", at[len(at)-1])
	if len(at) == 1 {
		return name
	}
	phrase := name + " at " + core.FormatPointer(at...)
	return phrase
}

// value is v, a value of the rules' type depth levels below its field, at
// at, resolved, and whether resolving changed it.
func (r *documentResolver) value(rules *documentRules, v any, depth int, at []string) (any, bool, error) {
	if depth > maxDocumentDepth || rules == nil {
		// Nothing decodes deeper; the decode refuses what nests further.
		return v, false, nil
	}
	switch value := v.(type) {
	case map[string]any:
		switch rules.kind {
		case reflect.Struct:
			resolved, changed, err := r.object(rules, value, depth, at)
			return resolved, changed, err
		case reflect.Map:
			resolved, changed, err := r.entries(rules, value, depth, at)
			return resolved, changed, err
		}
	case []any:
		if rules.kind == reflect.Slice || rules.kind == reflect.Array {
			resolved, changed, err := r.list(rules, value, depth, at)
			return resolved, changed, err
		}
	}
	return v, false, nil
}

// enter marks container, a map or a slice that holds something, as being
// resolved, and reports false where it already is: a cycle.
func (r *documentResolver) enter(container reflect.Value) (uintptr, bool) {
	at := container.Pointer()
	if r.onPath[at] {
		return at, false
	}
	r.onPath[at] = true
	return at, true
}

// object is obj, an object decoding into a struct of the rules, resolved:
// each member it sends, which encoding/json matches by name, exactly or
// else in any case, then each it leaves without a value (missing).
func (r *documentResolver) object(rules *documentRules, obj map[string]any, depth int, at []string) (map[string]any, bool, error) {
	if len(obj) > 0 {
		key, entered := r.enter(reflect.ValueOf(obj))
		if !entered {
			return obj, false, nil
		}
		defer delete(r.onPath, key)
	}
	out := obj
	changed := false
	set := func(name string, value any) {
		if !changed {
			out = maps.Clone(obj)
			changed = true
		}
		out[name] = value
	}
	var given map[string]bool
	if rules.fills {
		given = make(map[string]bool, len(obj))
	}
	for _, name := range slices.Sorted(maps.Keys(obj)) {
		member := rules.decoded(name)
		if member == nil {
			// The decode refuses a member no field takes.
			continue
		}
		if given != nil {
			given[member.name] = true
		}
		resolved, present, memberChanged, err := r.member(member, obj[name], depth+1, append(slices.Clip(at), member.name))
		if err != nil {
			err = fmt.Errorf("member %q: %w", name, err)
			return nil, false, err
		}
		switch {
		case !present:
			if !changed {
				out = maps.Clone(obj)
				changed = true
			}
			delete(out, name)
		case memberChanged:
			set(name, resolved)
		}
	}
	if given == nil {
		return out, changed, nil
	}
	for _, member := range rules.ordered {
		if given[member.name] {
			continue
		}
		resolved, present, err := r.missing(member, depth+1, append(slices.Clip(at), member.name))
		if err != nil {
			err = fmt.Errorf("member %q: %w", member.name, err)
			return nil, false, err
		}
		if present {
			set(member.name, resolved)
		}
	}
	return out, changed, nil
}

// member is v, the value an object sends for struct member m at at,
// resolved, whether m has a value, and whether resolving changed v. A null
// m holds none of is no value (missing); one it holds is its value, but
// where a patch requires m, which a patch can neither remove nor set to
// null.
func (r *documentResolver) member(m *memberRule, v any, depth int, at []string) (any, bool, bool, error) {
	null := jsonNil(reflect.ValueOf(v))
	switch {
	case null && holdsJSONNull(m.t):
		if r.operation == operationPatch && m.rules.Required.Has(core.WritePatch) {
			r.fail(at, "is required on patch, so it cannot be null")
		}
		return v, true, false, nil
	case null:
		resolved, present, err := r.missing(m, depth, at)
		return resolved, present, true, err
	}
	resolved, changed, err := r.value(m.doc, v, depth, at)
	return resolved, true, changed, err
}

// missing is the value of struct member m at at where a whole write gives
// it none, and whether it has one: its default for the write, which is
// resolved as any value; else none, refused where the write requires m or
// its type writes no zero value (memberRule.unwritten); else, for a struct
// held by value whose members' rules fill it, an object that names no
// member, resolved as any other; else none, so that the decode gives it
// its zero value.
func (r *documentResolver) missing(m *memberRule, depth int, at []string) (any, bool, error) {
	switch {
	case m.rules.DefaultOn.Has(r.operation):
		value, _ := copyDocument(m.defaultValue, 0)
		resolved, _, err := r.value(m.doc, value, depth, at)
		return resolved, true, err
	case m.rules.Required.Has(r.operation):
		r.fail(at, "is required on %s", r.operation)
		return nil, false, nil
	case m.unwritten:
		r.fail(at, "needs a value: %s has no zero value a document holds", gowalker.TypeText(m.t))
		return nil, false, nil
	case m.opens && m.doc != nil && m.doc.fills:
		resolved, _, err := r.object(m.doc, map[string]any{}, depth, at)
		return resolved, true, err
	}
	return nil, false, nil
}

// entries is obj, an object decoding into a map of the rules, resolved: a
// null entry its value type holds none of takes the value type's zero
// value (zero).
func (r *documentResolver) entries(rules *documentRules, obj map[string]any, depth int, at []string) (map[string]any, bool, error) {
	if len(obj) == 0 {
		return obj, false, nil
	}
	key, entered := r.enter(reflect.ValueOf(obj))
	if !entered {
		return obj, false, nil
	}
	defer delete(r.onPath, key)
	out := obj
	changed := false
	for _, name := range slices.Sorted(maps.Keys(obj)) {
		resolved, entryChanged, err := r.entry(rules, obj[name], depth+1, append(slices.Clip(at), name))
		if err != nil {
			err = fmt.Errorf("member %q: %w", name, err)
			return nil, false, err
		}
		if !entryChanged {
			continue
		}
		if !changed {
			out = maps.Clone(obj)
			changed = true
		}
		out[name] = resolved
	}
	return out, changed, nil
}

// entry is v, an entry of a map, or an element of a list within a
// document, of the rules, resolved, and whether resolving changed it: a
// null the rules' element type holds none of is its zero value.
func (r *documentResolver) entry(rules *documentRules, v any, depth int, at []string) (any, bool, error) {
	null := jsonNil(reflect.ValueOf(v))
	switch {
	case null && holdsJSONNull(rules.elemType):
		return v, false, nil
	case null:
		resolved, err := r.zero(rules.elemType, rules.elem, depth, at)
		return resolved, true, err
	}
	resolved, changed, err := r.value(rules.elem, v, depth, at)
	return resolved, changed, err
}

// list is items, a list decoding into a slice or an array of the rules,
// resolved. A list written at its field (depth 0) keeps its elements to
// normalizeValue, which refuses a null its element type holds none of;
// within a document such a null is the element's zero value.
func (r *documentResolver) list(rules *documentRules, items []any, depth int, at []string) ([]any, bool, error) {
	if len(items) == 0 {
		return items, false, nil
	}
	key, entered := r.enter(reflect.ValueOf(items))
	if !entered {
		return items, false, nil
	}
	defer delete(r.onPath, key)
	out := items
	changed := false
	for i, item := range items {
		null := jsonNil(reflect.ValueOf(item))
		if depth == 0 && null {
			continue
		}
		resolved, itemChanged, err := r.entry(rules, item, depth+1, append(slices.Clip(at), strconv.Itoa(i)))
		if err != nil {
			err = fmt.Errorf("element %d: %w", i, err)
			return nil, false, err
		}
		if !itemChanged {
			continue
		}
		if !changed {
			out = slices.Clone(items)
			changed = true
		}
		out[i] = resolved
	}
	return out, changed, nil
}

// zero is the document of t's zero value, of rules, which a map entry or a
// list element within a document takes for a null t holds none of: for a
// struct encoding/json decodes, an object that names no member, resolved
// as any other; for any other type, its own JSON of its zero value.
func (r *documentResolver) zero(t reflect.Type, rules *documentRules, depth int, at []string) (any, error) {
	kind := t.Kind()
	if rules != nil && rules.kind == reflect.Struct && kind == reflect.Struct {
		empty, _, err := r.object(rules, map[string]any{}, depth, at)
		return empty, err
	}
	data, err := json.Marshal(reflect.Zero(t).Interface())
	if err != nil {
		return nil, err
	}
	var document any
	err = decodeJSONDocument(data, &document)
	if err != nil {
		return nil, err
	}
	return document, nil
}

// untypedDocument reports a type that holds any JSON document: an interface,
// or json.RawMessage, which implements the marshaler interfaces but keeps a
// merged object's shape verbatim, so a merge into it merges as into any
// document.
func untypedDocument(t reflect.Type) bool {
	ok := t.Kind() == reflect.Interface || t == reflect.TypeFor[json.RawMessage]()
	return ok
}

// Declared JSON uses Go's JSON contract before scalar/driver conversion. The
// decoded value validates the input and controls ordinary field omission; custom
// subtrees retain their original representation for the single storage decode.
func normalizeDeclaredJSON(t reflect.Type, value any) (any, error) {
	rv := reflect.ValueOf(value)
	if jsonNil(rv) {
		return nil, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoded := reflect.New(t)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	err = dec.Decode(decoded.Interface())
	if err != nil {
		err = fmt.Errorf("value does not fit %s: %w", gowalker.TypeText(t), err)
		return nil, err
	}
	elem := decoded.Elem()
	if jsonNil(elem) {
		err = fmt.Errorf("JSON document decodes to nil %s; use json.RawMessage to preserve JSON null", gowalker.TypeText(t))
		return nil, err
	}
	var document any
	err = decodeJSONDocument(raw, &document)
	if err != nil {
		return nil, err
	}
	canonical, err := canonicalJSONReplacement(decoded.Elem(), document)
	if err == nil && canonical == nil {
		// A present JSON null is different from the nil Go input handled above.
		declaredJSON := json.RawMessage(raw)
		return declaredJSON, nil
	}
	return canonical, err
}

// typedMember is the member of a field's typed document that an
// operation below the field names (typedMemberAt): member name of
// parent, a struct, a map or a list, of type t. field is the struct field
// it is, which tags how encoding/json writes it, nil in a map or a list.
// holder is the struct field whose value parent is, nil where parent is
// the field's own value or an entry of a map or a list, and holderPath its
// members' names below the field. declared marks a field declared JSON,
// which a whole write writes as normalizeDeclaredJSON does.
type typedMember struct {
	parent     reflect.Type
	name       string
	t          reflect.Type
	field      *core.Field
	holder     *core.Field
	holderPath []string
	declared   bool
	// rule is field's rule in parent (memberRule), nil in a map or a list,
	// and holderRule holder's, nil without one.
	rule, holderRule *memberRule
}

// typedMemberAt is the member path names below a field whose Go type
// declares its document's shape, nil where the field has no Go type or the
// member is within an interface, a json.RawMessage or a type that decodes
// itself, whose document's shape is its own. It refuses a path
// ApplyValidatedPatch, decoding the field once the patch applies, would
// refuse: a member a struct does not name exactly, a map key encoding/json
// does not decode or writes under another name (two names for one key),
// and a member of a value that has none. SQL writes a stored document
// without decoding it, so this, with what an operation writes of the member
// (typedMember.written) or leaves once it removes it
// (typedMember.removal), is what holds that document to its type.
func typedMemberAt(schema *PatchSchema, path string) (*typedMember, error) {
	tokens, err := core.ParsePointer(path)
	if err != nil {
		return nil, err
	}
	column, ok := schema.pathSet().resolve(core.FormatPointer(tokens[0]))
	if !ok {
		return nil, nil
	}
	t := column.GoType
	var holder *core.Field
	var holderPath []string
	var holderRule *memberRule
	for i, token := range tokens[1:] {
		for t != nil && t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t == nil || untypedDocument(t) || core.CustomJSON(t) {
			return nil, nil
		}
		parent := t
		var field *core.Field
		var rule *memberRule
		switch {
		case t.Kind() == reflect.Map:
			err = checkMapKey(t, token)
			if err != nil {
				return nil, err
			}
			t = t.Elem()
		case t.Kind() == reflect.Struct:
			field = jsonMember(t, token)
			if field == nil {
				err = fmt.Errorf("%s has no member %q", gowalker.TypeText(t), token)
				return nil, err
			}
			rule, err = memberRuleOf(t, token)
			if err != nil {
				return nil, err
			}
			t = field.Type()
		case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8:
			err = fmt.Errorf("%s encodes as a string, which has no members", gowalker.TypeText(t))
			return nil, err
		case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
			t = t.Elem()
		default:
			err = fmt.Errorf("%s has no members", gowalker.TypeText(t))
			return nil, err
		}
		last := i == len(tokens)-2
		if last {
			member := &typedMember{parent: parent, name: token, t: t, field: field, holder: holder, holderPath: holderPath, declared: column.SQLType.IsJSON(), rule: rule, holderRule: holderRule}
			return member, nil
		}
		holder, holderPath, holderRule = field, slices.Clip(tokens[1:i+2]), rule
	}
	return nil, nil
}

// checkMapKey refuses token as a key of map type t where encoding/json does
// not decode it, or writes the key it decodes under another name: the
// document would hold two names for one key.
func checkMapKey(t reflect.Type, token string) error {
	_, canonical, err := jsonkeys.CanonicalMapKey(t.Key(), token)
	if err != nil {
		err = fmt.Errorf("member %q: %w", token, err)
		return err
	}
	if canonical != token {
		err = fmt.Errorf("member %q is the %s key encoding/json writes as %q", token, gowalker.TypeText(t.Key()), canonical)
		return err
	}
	return nil
}

// written is value, which an add or a replace writes whole as m, as m's
// type writes it there, the way a whole write of the field writes it
// (typedMember.write). The memberErrors are of an operation whose document
// m's type writes by no value: one m's type leaves out once written, an add
// to a fixed-size array, which changes how many elements it holds, and one
// that leaves a member, m or one within it, without a value it needs
// (resolveDocument). The value they come with is the one sent, or for the
// last, the one written.
func (m *typedMember) written(op PatchOp, value any) (any, []*memberError, error) {
	parentKind := m.parent.Kind()
	if op == PatchOpAdd && parentKind == reflect.Array {
		resized := []*memberError{m.resized()}
		return value, resized, nil
	}
	written, present, members, err := m.write(value)
	if err != nil {
		return nil, members, err
	}
	if !present && len(members) == 0 {
		omitted := []*memberError{{reason: fmt.Sprintf("%s leaves out %s when it is empty; remove it instead", gowalker.TypeText(m.parent), slotName(m.parent, m.name))}}
		return value, omitted, nil
	}
	return written, members, nil
}

// write is value as m's type writes it, false where the type leaves m out,
// and the members left without a value they need. The value is resolved
// as a whole write of m's parent resolves its member (typedMember.resolve),
// so a null that m, or a member, entry or element within it, holds none of
// is no value, then decoded as m, which refuses a value that does not fit
// it, and encoded again: a part of an object is filled with its members'
// defaults or zero values, and a number has its type's one spelling.
func (m *typedMember) write(value any) (any, bool, []*memberError, error) {
	member, present, members, err := m.resolve(value)
	if err != nil {
		return nil, false, members, err
	}
	if len(members) > 0 {
		// Refused for what it leaves out, which may not encode: a member of
		// a type that writes no zero value.
		return member, true, members, nil
	}
	if present {
		err = checkMemberFits(m.parent, m.name, member)
		if err != nil {
			return nil, false, members, err
		}
	}
	written, present, err := writtenMember(m.t, m.options(), member, present, m.declared)
	if err != nil {
		err = fmt.Errorf("member %q: %w", m.name, err)
		return nil, false, members, err
	}
	return written, present, members, nil
}

// resolve is value, which an add or a replace writes as m, resolved as a
// whole write resolves its document (resolveDocument) for a patch, as m
// alone: a null m holds none of is no value, false, as a struct member's
// is, which takes its patch default, or else its zero value, as a map
// entry's or a list element's does, and the document within it is
// resolved as any other. The memberErrors are of m, or of a member within
// it, left without a value a patch needs: required on patch, or of a type
// that writes no zero value.
func (m *typedMember) resolve(value any) (any, bool, []*memberError, error) {
	r := newDocumentResolver(operationPatch)
	r.root = m.name
	if m.rule != nil {
		member, present, _, err := r.member(m.rule, value, 1, nil)
		return member, present, r.failures, err
	}
	rules, err := rulesOf(m.parent)
	if err != nil {
		return nil, false, nil, err
	}
	if rules == nil {
		return value, true, nil, nil
	}
	member, _, err := r.entry(rules, value, 1, nil)
	return member, true, r.failures, err
}

// options are the tag options encoding/json writes m by: its struct
// field's, none in a map or a list.
func (m *typedMember) options() string {
	if m.field == nil {
		return ""
	}
	options := m.field.Tags().FieldNameOptions
	return options
}

// removal is the memberError of a remove of m that a patch may not make or
// that leaves a document m's type writes by no value, nil for one that
// leaves one it writes: the remove of a member a patch requires
// (requiredRemoval), of a struct member the type writes again
// (rewritesRemovedMember), and of a fixed-size array's element. A remove
// that empties a map or a list the type leaves out when it is empty leaves
// a document it writes, since the update drops the member (emptiable).
func (m *typedMember) removal() *memberError {
	parentKind := m.parent.Kind()
	required := m.requiredRemoval()
	switch {
	case required != nil:
		return required
	case m.field != nil && rewritesRemovedMember(m.field):
		removed := &memberError{reason: fmt.Sprintf("removing member %q: %s writes it again as its zero value; replace it instead", m.name, gowalker.TypeText(m.parent))}
		return removed
	case parentKind == reflect.Array:
		resized := m.resized()
		return resized
	}
	return nil
}

// requiredRemoval is the memberError of an operation that removes m, a
// member a patch requires, which a patch can neither remove nor set to
// null; nil for any other member.
func (m *typedMember) requiredRemoval() *memberError {
	if m.rule == nil || !m.rule.rules.Required.Has(core.WritePatch) {
		return nil
	}
	required := &memberError{reason: fmt.Sprintf("member %q is required on patch, so it cannot be removed", m.name)}
	return required
}

// emptiable is what a remove of m may leave empty of the members a type
// leaves out when they are empty (PatchOperation.emptiable): m's parent,
// where m is an entry of a map or a list its holder omits when empty.
func (m *typedMember) emptiable() [][]string {
	if m.holder == nil || !omitsEmpty(m.holder) {
		return nil
	}
	emptiable := [][]string{m.holderPath}
	return emptiable
}

// resized is the memberError of an operation that changes how many elements
// m's parent, a fixed-size array, holds.
func (m *typedMember) resized() *memberError {
	failure := &memberError{container: true, reason: fmt.Sprintf("%s holds exactly %d elements; replace the array whole instead", gowalker.TypeText(m.parent), m.parent.Len())}
	return failure
}

// omitsEmpty reports whether encoding/json leaves struct member f out once
// it is an empty map or list (omitempty).
func omitsEmpty(f *core.Field) bool {
	t := f.Type()
	var empty reflect.Value
	kind := t.Kind()
	switch kind {
	case reflect.Map:
		empty = reflect.MakeMap(t)
	case reflect.Slice:
		empty = reflect.MakeSlice(t, 0, 0)
	default:
		return false
	}
	omits := jsonFieldOmitted(f, empty)
	return omits
}

// slotName names token, a member of parent, in a message: a struct's member,
// a map's key, a list's element.
func slotName(parent reflect.Type, token string) string {
	kind := parent.Kind()
	switch kind {
	case reflect.Struct:
		name := fmt.Sprintf("member %q", token)
		return name
	case reflect.Map:
		name := fmt.Sprintf("key %q", token)
		return name
	}
	name := "element " + token
	return name
}

// writtenMember is value decoded as a member of type t tagged with options
// and encoded again, as a whole write of a field declared JSON or not
// writes it (normalizeMergeReplacement), or the member with no value where
// present is false: the member as its type writes it, as a decoded JSON
// document, and false where the type leaves it out.
func writtenMember(t reflect.Type, options string, value any, present, declared bool) (any, bool, error) {
	wrapped := map[string]any{}
	if present {
		wrapped["value"] = value
	}
	written, err := normalizeMergeReplacement(memberWrapper(t, options), wrapped, declared)
	if err != nil {
		return nil, false, err
	}
	document, _ := written.(map[string]any)
	member, kept := document["value"]
	return member, kept, nil
}

// memberWrapper is a struct of one member, "value", of type t tagged with
// options, so that encoding/json applies them to a member alone as it does
// in its own struct: omitempty, omitzero and ,string.
func memberWrapper(t reflect.Type, options string) reflect.Type {
	tag := reflect.StructTag("json:" + strconv.Quote("value,"+options))
	wrapper := reflect.StructOf([]reflect.StructField{{Name: "Value", Type: t, Tag: tag}})
	return wrapper
}

// checkMemberFits decodes value as member name of parent inside a
// one-member instance of parent, so the member's tag options apply as
// encoding/json applies them.
func checkMemberFits(parent reflect.Type, name string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var wrapped []byte
	matched := parent.Kind() == reflect.Slice || parent.Kind() == reflect.Array
	if matched {
		wrapped = slices.Concat([]byte("["), raw, []byte("]"))
	} else {
		var key []byte
		key, err = json.Marshal(name)
		if err != nil {
			return err
		}
		wrapped = slices.Concat([]byte("{"), key, []byte(":"), raw, []byte("}"))
	}
	err = checkJSONMembers(parent, wrapped)
	if err != nil {
		err = fmt.Errorf("member %q: %w", name, err)
		return err
	}
	return nil
}

// jsonMember is the field of struct type t that encoding/json names name,
// matched exactly: RFC 6901 names a member by its exact name, where a
// decode would also take a field's name in another case.
func jsonMember(t reflect.Type, name string) *core.Field {
	walk, err := core.JSONFieldsOf(t)
	if err != nil {
		return nil
	}
	f, _ := walk.External(name)
	return f
}

func jsonNil(v reflect.Value) bool {
	if !v.IsValid() {
		return true
	}
	kind := v.Kind()
	switch kind {
	case reflect.Map, reflect.Slice, reflect.Pointer, reflect.Interface:
		isNil := v.IsNil()
		return isNil
	}
	return false
}

func canonicalJSONReplacement(value reflect.Value, document any) (any, error) {
	t := value.Type()
	matched := core.CustomJSON(t) || t.Kind() == reflect.Interface
	if matched {
		return document, nil
	}
	kind := value.Kind()
	if kind == reflect.Pointer {
		if value.IsNil() {
			return nil, nil
		}
		jsonReplacement, err := canonicalJSONReplacement(value.Elem(), document)
		return jsonReplacement, err
	}
	kind = value.Kind()
	switch kind {
	case reflect.Struct:
		fields, err := mergeStructFields(t)
		if err != nil {
			return nil, err
		}
		input, _ := document.(map[string]any)
		out := make(map[string]any, len(fields))
		for _, name := range slices.Sorted(maps.Keys(fields)) {
			field := fields[name]
			fv, err := field.Value(value)
			if err != nil { // encoding/json omits fields behind a nil embedded pointer.
				continue
			}
			if jsonFieldOmitted(field, fv) {
				continue
			}
			member, present, err := replacementMember(input, name)
			if err != nil {
				return nil, err
			}
			if !present {
				member, present, err = missingJSONMember(field, fv)
				if err != nil {
					err = fmt.Errorf("member %q: %w", name, err)
					return nil, err
				}
				if !present {
					continue
				}
			} else if !field.Quoted() {
				member, err = canonicalJSONReplacement(fv, member)
				if err != nil {
					err = fmt.Errorf("member %q: %w", name, err)
					return nil, err
				}
			}
			out[name] = member
		}
		return out, nil
	case reflect.Map:
		input, ok := document.(map[string]any)
		if !ok {
			return document, nil
		}
		out := make(map[string]any, len(input))
		sources := make(map[string]string, len(input))
		for _, name := range slices.Sorted(maps.Keys(input)) {
			key, canonical, err := jsonkeys.CanonicalMapKey(t.Key(), name)
			if err != nil {
				return nil, err
			}
			err = claimJSONMapKey(sources, name, canonical)
			if err != nil {
				return nil, err
			}
			member, err := canonicalJSONReplacement(value.MapIndex(key), input[name])
			if err != nil {
				err = fmt.Errorf("member %q: %w", name, err)
				return nil, err
			}
			out[canonical] = member
		}
		return out, nil
	case reflect.Slice, reflect.Array:
		elem := t.Elem().Kind()
		if elem == reflect.Uint8 {
			jsonReplacement, err := encodedJSONDocument(value.Interface())
			return jsonReplacement, err
		}
		input, ok := document.([]any)
		if !ok {
			return document, nil
		}
		matched = t.Kind() == reflect.Array && len(input) != t.Len()
		if matched {
			err := fmt.Errorf("expected exactly %d elements for %s, got %d", t.Len(), gowalker.TypeText(t), len(input))
			return nil, err
		}
		out := make([]any, len(input))
		for i, member := range input {
			normalized, err := canonicalJSONReplacement(value.Index(i), member)
			if err != nil {
				err = fmt.Errorf("element %d: %w", i, err)
				return nil, err
			}
			out[i] = normalized
		}
		return out, nil
	default:
		jsonReplacement, err := encodedJSONDocument(value.Interface())
		return jsonReplacement, err
	}
}

func encodedJSONDocument(value any) (any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var document any
	err = decodeJSONDocument(raw, &document)
	if err != nil {
		return nil, err
	}
	return document, nil
}

func replacementMember(input map[string]any, name string) (any, bool, error) {
	var result any
	found := false
	for key, value := range input {
		if strings.EqualFold(key, name) {
			if found {
				err := fmt.Errorf("multiple JSON members resolve to %q", name)
				return nil, false, err
			}
			result, found = value, true
		}
	}
	return result, found, nil
}

func jsonFieldOmitted(field *core.Field, value reflect.Value) bool {
	if field.HasFieldNameOption(jsonOmitEmpty) {
		kind := value.Kind()
		switch kind {
		case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
			valueLen := value.Len()
			if valueLen == 0 {
				return true
			}
		case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
			reflect.Float32, reflect.Float64, reflect.Interface, reflect.Pointer:
			if value.IsZero() {
				return true
			}
		}
	}
	if field.HasFieldNameOption(jsonOmitZero) {
		zeroer := reflect.TypeFor[interface{ IsZero() bool }]()
		v := value.Type()
		if v.Implements(zeroer) {
			matched := (value.Kind() == reflect.Pointer && value.IsNil()) ||
				(value.Kind() == reflect.Interface && (value.IsNil() || (value.Elem().Kind() == reflect.Pointer && value.Elem().IsNil())))
			if matched {
				return true
			}
			zero, ok := value.Interface().(interface{ IsZero() bool })
			isZero := ok && zero.IsZero()
			return isZero
		}
		pointerTo := reflect.PointerTo(value.Type())
		if pointerTo.Implements(zeroer) {
			copy := reflect.New(value.Type())
			copy.Elem().Set(value)
			zero, ok := copy.Interface().(interface{ IsZero() bool })
			matched := ok && zero.IsZero()
			return matched
		}
		isZero := value.IsZero()
		return isZero
	}
	return false
}

func missingJSONMember(field *core.Field, value reflect.Value) (any, bool, error) {
	// The stdlib owns ,string and custom-method/addressability rules. Encoding
	// this missing zero field cannot replay a supplied custom value's encoding.
	wrapper := reflect.New(memberWrapper(field.Type(), field.Tags().FieldNameOptions)).Elem()
	wrapper.Field(0).Set(value)
	raw, err := json.Marshal(wrapper.Interface())
	if err != nil {
		return nil, false, err
	}
	err = json.Unmarshal(raw, reflect.New(wrapper.Type()).Interface())
	if err != nil {
		return nil, false, err
	}
	var document map[string]any
	err = decodeJSONDocument(raw, &document)
	if err != nil {
		return nil, false, err
	}
	member, present := document["value"]
	return member, present, nil
}

func normalizeMergeMember(t reflect.Type, value any, present, declared bool) (any, []*memberError, error) {
	obj, ok := value.(map[string]any)
	if ok {
		mergeMember, members, err := normalizeTypedMerge(t, obj, present, declared)
		return mergeMember, members, err
	}
	normalized, err := normalizeMergeReplacement(t, value, declared)
	if err == nil && declared {
		err = rejectCustomObjectMerge(t, value, normalized)
	}
	return normalized, nil, err
}

func normalizeMergeReplacement(t reflect.Type, value any, declared bool) (any, error) {
	if declared {
		mergeReplacement, err := normalizeDeclaredJSON(t, value)
		return mergeReplacement, err
	}
	mergeReplacement, err := normalizeTyped(t, value)
	return mergeReplacement, err
}

func rejectCustomObjectMerge(t reflect.Type, value, normalized any) error {
	_, object := normalized.(map[string]any)
	if !object {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	// A json.RawMessage member is a document like an interface one; a value
	// of a custom-encoded Go type merges into neither.
	matched := (core.CustomJSON(t) && !untypedDocument(t)) || core.CustomJSON(reflect.TypeOf(value))
	if matched {
		err := customObjectMerge(t)
		return err
	}
	return nil
}

// customObjectMerge is the refusal of an object merged into t, a type that
// codes itself as JSON (core.CustomJSON): only t's own decoder can tell what
// such a merge leaves, so the client sets the value whole, which a JSON
// Patch add does whether or not the document holds it.
func customObjectMerge(t reflect.Type) error {
	err := fmt.Errorf("object merge into %s, which codes itself as JSON, is not supported; set it whole with JSON Patch add", gowalker.TypeText(t))
	return err
}

// rewrittenMember is the memberError of a merge's null for member name of
// struct t, which t writes again once it is deleted (rewritesRemovedMember),
// naming what makes the change: the value t writes for the member when it
// is empty, which a merge sends but for a null, which it cannot, and an
// object of a type that codes itself, which it cannot merge.
func rewrittenMember(t reflect.Type, name string, field *core.Field) *memberError {
	empty, _, err := missingJSONMember(field, reflect.Zero(field.Type()))
	var text []byte
	if err == nil {
		text, err = json.Marshal(empty)
	}
	_, object := empty.(map[string]any)
	remedy := fmt.Sprintf("send %s instead", text)
	switch {
	case err != nil:
		remedy = "send a value instead"
	case empty == nil:
		remedy = "set it to null with JSON Patch replace"
	case object && core.CustomJSON(derefType(field.Type())):
		remedy = "set it whole with JSON Patch add"
	}
	failure := newMemberError(name, "deleting JSON member %q: %s writes it again as its zero value; %s", name, gowalker.TypeText(t), remedy)
	return failure
}

func claimJSONMapKey(sources map[string]string, name, canonical string) error {
	previous, exists := sources[canonical]
	if exists {
		err := fmt.Errorf("JSON map keys %q and %q both encode as %q", previous, name, canonical)
		return err
	}
	sources[canonical] = name
	return nil
}

// mergeStructFields are the members a JSON object merge into t may name:
// the fields encoding/json writes, as it names them (core.JSONFieldsOf).
func mergeStructFields(t reflect.Type) (map[string]*core.Field, error) {
	walk, err := core.JSONFieldsOf(t)
	if err != nil {
		return nil, err
	}
	fields := make(map[string]*core.Field, walk.Len())
	for f := range walk.Fields() {
		if !f.Hidden() {
			fields[f.External()] = f
		}
	}
	return fields, nil
}

// The encoding/json tag options that omit a member's value.
const (
	jsonOmitEmpty = "omitempty"
	jsonOmitZero  = "omitzero"
)

// rewritesRemovedMember reports whether encoding/json writes struct member
// f again once a patch deletes it from the stored document: decoded, the
// member holds its zero value, which only an omitempty or omitzero the
// zero value satisfies leaves out. SQL deletes the member, so deleting one
// the type writes again would store a document the type never writes.
func rewritesRemovedMember(f *core.Field) bool {
	ok := !jsonFieldOmitted(f, reflect.Zero(f.Type()))
	return ok
}

func fieldOmits(f *core.Field) bool {
	ok := f.HasFieldNameOption(jsonOmitEmpty) || f.HasFieldNameOption(jsonOmitZero)
	return ok
}

// mergeEmptiable is what merge, the normalized object of a merge patch into
// a document of type t, may leave empty of the maps t leaves out when they
// are empty (PatchOperation.emptiable), each by its members' names below
// the document, prefixed by at: a struct member omitted when empty whose
// merge deletes keys and sets none (mergeMayOmitMap), at any depth.
func mergeEmptiable(t reflect.Type, merge map[string]any, at []string) [][]string {
	t = derefType(t)
	if t == nil || untypedDocument(t) || core.CustomJSON(t) {
		return nil
	}
	var emptiable [][]string
	for _, name := range slices.Sorted(maps.Keys(merge)) {
		nested, object := merge[name].(map[string]any)
		if !object {
			continue
		}
		path := append(slices.Clip(at), name)
		var member reflect.Type
		kind := t.Kind()
		switch kind {
		case reflect.Map:
			member = t.Elem()
		case reflect.Struct:
			field := jsonMember(t, name)
			if field == nil {
				continue
			}
			member = field.Type()
			if omitsEmpty(field) && mergeMayOmitMap(member, nested) {
				emptiable = append(emptiable, path)
			}
		default:
			continue
		}
		emptiable = append(emptiable, mergeEmptiable(member, nested, path)...)
	}
	return emptiable
}

// mergeMayOmitMap reports whether obj, merged into a map of type t, may
// leave it empty: it deletes keys and sets none, so the map keeps only the
// keys the row holds beside them. One it sets guarantees a key remains.
func mergeMayOmitMap(t reflect.Type, obj map[string]any) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	kind := t.Kind()
	if kind != reflect.Map {
		return false
	}
	for _, value := range obj {
		if value != nil {
			return false
		}
	}
	return true
}
