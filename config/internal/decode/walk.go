package decode

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/config/internal/jsontext"
	"github.com/ashtonian/pkg/config/internal/keypath"
)

// Hook sees each value bound for a target before it is converted, and returns
// the value to convert in its place, or nil to leave the target as it is.
type Hook func(from, to reflect.Value) (any, error)

// Result is what a decode could not set.
type Result struct {
	// Unused is the keys no field took. They are complete only when nothing
	// failed.
	Unused   []keypath.Path
	Failures []Failure
}

// Failure is one value that does not decode.
type Failure struct {
	At keypath.Path
	// Inside is a failure of something within the value at At, which no key
	// names.
	Inside bool
	// Cause is a *ScalarError, a *ParseError, a *TypeError, a *ShapeError, an
	// untyped error of this package's, which quotes no value either, or what
	// Foreign code returned.
	Cause error
	// Foreign is a cause a hook or a type's own method returned. It may quote
	// the value.
	Foreign bool
}

// maxPointers bounds a walk through pointers: a chain of values can loop back
// on itself through an interface (var x any; x = &x).
const maxPointers = 32

// Decode sets dst, a settable value of p's type, from src. What src leaves out
// keeps its value. hook may be nil.
func (p *Plan) Decode(src any, dst reflect.Value, hook Hook) Result {
	w := walk{hook: hook}
	w.value(p, src, dst)
	return w.result
}

// New is a new value decoded from src with no hook. Its error is the first
// value in src that does not decode, or the first key no field reads.
func (p *Plan) New(src any) (reflect.Value, error) {
	v := reflect.New(p.typ).Elem()
	result := p.Decode(src, v, nil)
	if len(result.Failures) > 0 {
		failure := result.Failures[0]
		err := failure.Cause
		if len(failure.At) > 0 {
			err = fmt.Errorf("%s: %w", failure.At, err)
		}
		return reflect.Value{}, err
	}
	if len(result.Unused) > 0 {
		err := fmt.Errorf("no field reads %s", result.Unused[0])
		return reflect.Value{}, err
	}
	return v, nil
}

// walk is one decode under way.
type walk struct {
	hook   Hook
	at     keypath.Path // the key of the value being set
	inside int          // values around it that no key names anything in
	result Result
}

func (w *walk) fail(cause error) {
	failure := Failure{At: slices.Clone(w.at), Inside: w.inside > 0, Cause: cause}
	w.result.Failures = append(w.result.Failures, failure)
}

func (w *walk) failForeign(cause error) {
	w.fail(cause)
	w.result.Failures[len(w.result.Failures)-1].Foreign = true
}

func (w *walk) unused(name string) {
	at := slices.Clone(w.at)
	if w.inside == 0 {
		at = append(at, keypath.MemberSegment(name))
	}
	w.result.Unused = append(w.result.Unused, at)
}

// beneath sets dst, which p's value holds at s.
func (w *walk) beneath(p *Plan, s keypath.Segment, elem *Plan, src any, dst reflect.Value) {
	switch {
	case p.whole:
		w.inside++
		w.value(elem, src, dst)
		w.inside--
	case w.inside > 0:
		w.value(elem, src, dst)
	default:
		w.at = append(w.at, s)
		w.value(elem, src, dst)
		w.at = w.at[:len(w.at)-1]
	}
}

// value sets dst from src. nil sets nothing.
func (w *walk) value(p *Plan, src any, dst reflect.Value) {
	if isNil(src) {
		return
	}
	if w.hook != nil {
		out, err := w.hook(reflect.ValueOf(src), dst)
		if err != nil {
			w.failForeign(err)
			return
		}
		held, ok := out.(reflect.Value)
		switch {
		case ok && held.IsValid():
			out = held.Interface()
		case ok:
			out = nil
		}
		if isNil(out) {
			return
		}
		src = out
	}
	switch {
	case p.form == formPointer:
		w.pointer(p, src, dst)
	case p.form == formInterface:
		w.inInterface(p, src, dst)
	case p.decodesItself:
		w.decodeItself(p, src, dst)
	default:
		w.convert(p, src, dst)
	}
}

// isNil reports nil, or a nil pointer, which is no value either.
func isNil(src any) bool {
	if src == nil {
		return true
	}
	v := reflect.ValueOf(src)
	ok := v.Kind() == reflect.Pointer && v.IsNil()
	return ok
}

// valueOf is the value src holds, past any pointers to it; not valid when one
// is nil.
func valueOf(src any) reflect.Value {
	v := reflect.ValueOf(src)
	for range maxPointers {
		kind := v.Kind()
		if kind != reflect.Pointer && kind != reflect.Interface {
			return v
		}
		v = v.Elem()
	}
	return reflect.Value{}
}

func (w *walk) pointer(p *Plan, src any, dst reflect.Value) {
	v := valueOf(src)
	kind := v.Kind()
	location, isLocation := src.(*time.Location)
	namesLocation := kind == reflect.String && v.Len() > 0
	if p.elem.typ == LocationType && (isLocation || namesLocation) {
		w.location(location, v, dst)
		return
	}
	switch kind {
	case reflect.Invalid:
		dst.SetZero()
		return
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Slice:
		if v.IsNil() && !IsStdText(p.elem.typ) {
			dst.SetZero()
			return
		}
	case reflect.String:
		empty := v.Len() == 0
		if empty && IsStdText(p.elem.typ) {
			return // no URL or location at all, rather than a pointer to an empty one
		}
	}
	if !dst.IsNil() {
		w.value(p.elem, src, dst.Elem())
		return
	}
	made := reflect.New(p.elem.typ)
	w.value(p.elem, src, made.Elem())
	dst.Set(made)
}

// location sets dst, a pointer to a location, to location, or when that is nil
// to the one text names. It is never a copy: time.Local and time.UTC are known
// by their pointers.
func (w *walk) location(location *time.Location, text, dst reflect.Value) {
	if location == nil {
		named, err := time.LoadLocation(text.String())
		if err != nil {
			w.fail(err)
			return
		}
		location = named
	}
	dst.Set(reflect.ValueOf(location))
}

// inInterface sets an interface to what the source holds, or, when it already
// holds a value, sets that one.
func (w *walk) inInterface(p *Plan, src any, dst reflect.Value) {
	if !dst.IsNil() {
		held := reflect.New(dst.Elem().Type()).Elem()
		held.Set(dst.Elem())
		w.value(p.plans.Of(held.Type()), src, held)
		dst.Set(held)
		return
	}
	v := reflect.ValueOf(src)
	given := v.Type()
	pointsToOne := given == reflect.PointerTo(p.typ)
	if pointsToOne {
		v = v.Elem()
		given = v.Type()
	}
	if !given.AssignableTo(p.typ) {
		w.fail(&TypeError{Given: given, Target: p.typ})
		return
	}
	dst.Set(v)
}

// decodeItself sets a type that decodes itself: from its text where it reads
// some, as a copy of a value of its own type, or else by handing it src.
func (w *walk) decodeItself(p *Plan, src any, dst reflect.Value) {
	number, isJSON := src.(json.Number)
	isJSON = isJSON && isScalar(p.typ.Kind())
	if isJSON {
		n, err := jsontext.Number(number)
		if err != nil {
			w.fail(err)
			return
		}
		src = n
	}
	v := reflect.ValueOf(src)
	given := v.Type()
	pointsToStruct := given.Kind() == reflect.Pointer && given.Elem().Kind() == reflect.Struct
	pointsToOne := given == reflect.PointerTo(p.typ)
	if pointsToStruct || pointsToOne {
		v = v.Elem()
		given = v.Type()
	}
	if p.readsText {
		done := w.fromText(p, v, dst)
		if done {
			return
		}
	}
	if given == p.typ {
		dst.Set(deepcopy.Value(v))
		return
	}
	err := dst.Addr().Interface().(Unmarshaler).UnmarshalMapstructure(src)
	if err != nil {
		w.failForeign(err)
	}
}

// fromText sets dst, of a type that reads text, when v is some: text itself,
// or a struct of another type that marshals to it. A struct's exported fields
// alone would lose what it keeps in the others. It reports whether v was text,
// whatever came of it.
func (w *walk) fromText(p *Plan, v, dst reflect.Value) bool {
	marshals := p.form == formStruct && v.Kind() == reflect.Struct && v.Type() != p.typ && MarshalsText(v.Type())
	var text string
	switch {
	case v.Kind() == reflect.String:
		text = v.String()
	case marshals:
		var err error
		text, _, err = TextOf(v)
		if err != nil {
			w.failForeign(err)
			return true
		}
	default:
		return false
	}
	err := readText(text, dst)
	switch {
	case err == nil:
	case IsStdText(p.typ):
		w.fail(err)
	default:
		w.failForeign(err)
	}
	return true
}

// convert sets dst, of a type that does not decode itself, from the value src
// holds.
func (w *walk) convert(p *Plan, src any, dst reflect.Value) {
	v := valueOf(src)
	if !v.IsValid() {
		return
	}
	isJSON := v.Type() == jsonNumberType && isScalar(p.typ.Kind())
	if isJSON {
		n, err := jsontext.Number(json.Number(v.String()))
		if err != nil {
			w.fail(err)
			return
		}
		v = reflect.ValueOf(n)
	}
	if p.readsText {
		done := w.fromText(p, v, dst)
		if done {
			return
		}
		isStruct := v.Kind() == reflect.Struct
		if !isStruct && IsStdText(p.typ) {
			w.fail(&ShapeError{Given: v.Type(), text: fmt.Sprintf("expected text, got %q", v.Kind())})
			return
		}
	}
	switch p.form {
	case formBool, formInt, formUint, formFloat:
		w.scalar(p, v, dst)
	case formString:
		w.string(p, v, dst)
	case formComplex:
		if !v.CanComplex() {
			w.fail(&TypeError{Given: v.Type(), Target: p.typ})
			return
		}
		dst.SetComplex(v.Complex())
	case formList:
		w.list(p, src, v, dst)
	case formArray:
		w.array(p, src, v, dst)
	case formMap:
		w.mapping(p, v, dst)
	case formStruct:
		w.section(p, v, dst)
	case formFunc:
		given := v.Type()
		if given != p.typ {
			w.fail(&TypeError{Given: given, Target: p.typ})
			return
		}
		dst.Set(v)
	default:
		w.fail(&ShapeError{Given: v.Type(), text: "unsupported type: " + p.typ.Kind().String()})
	}
}

func (w *walk) scalar(p *Plan, v, dst reflect.Value) {
	var err error
	switch {
	case v.Kind() == reflect.String:
		err = setFromText(v.String(), dst)
	case isScalar(v.Kind()):
		err = setScalar(v, dst)
	default:
		err = &TypeError{Given: v.Type(), Target: p.typ}
	}
	if err != nil {
		w.fail(err)
	}
}

func (w *walk) string(p *Plan, v, dst reflect.Value) {
	switch {
	case v.Kind() == reflect.String:
		dst.SetString(v.String())
	case isScalar(v.Kind()):
		err := setScalar(v, dst)
		if err != nil {
			w.fail(err)
		}
	case isList(v) && v.Type().Elem().Kind() == reflect.Uint8:
		text := make([]byte, v.Len())
		reflect.Copy(reflect.ValueOf(text), v)
		dst.SetString(string(text))
	default:
		w.fail(&TypeError{Given: v.Type(), Target: p.typ})
	}
}

func isList(v reflect.Value) bool {
	ok := v.Kind() == reflect.Slice || v.Kind() == reflect.Array
	return ok
}

// list sets a slice: from a list, from text split at its commas, or from one
// value as its only element. A map is not one: it may be a list's elements by
// name, or one of them. An empty map is no elements, as an empty list is no
// entries. v is the value src holds.
func (w *walk) list(p *Plan, src any, v, dst reflect.Value) {
	holdsBytes := p.elem.form == formUint && p.elem.typ.Kind() == reflect.Uint8
	switch {
	case v.Kind() == reflect.Slice && v.IsNil():
		return
	case isList(v):
	case v.Kind() == reflect.String && holdsBytes:
		v = reflect.ValueOf([]byte(v.String()))
	case v.Kind() == reflect.String:
		v = reflect.ValueOf(splitText(v.String()))
	case v.Kind() == reflect.Map && v.Len() == 0:
		v = reflect.ValueOf([]any{})
	case v.Kind() == reflect.Map:
		w.fail(&TypeError{Given: v.Type(), Target: p.typ})
		return
	default:
		v = reflect.ValueOf([]any{src})
	}
	n := v.Len()
	if n == 0 && dst.IsNil() {
		dst.Set(reflect.MakeSlice(p.typ, 0, 0)) // an empty list is not an absent one
		return
	}
	resize(dst, n)
	w.elements(p, v, dst)
}

// resize gives slice s n elements: its first ones, and zeros past them.
func resize(s reflect.Value, n int) {
	kept := min(s.Len(), n)
	s.Grow(n - kept)
	s.SetLen(n)
	for i := kept; i < n; i++ {
		s.Index(i).SetZero() // a slice's spare capacity may hold what it held before
	}
}

func (w *walk) array(p *Plan, src any, v, dst reflect.Value) {
	switch {
	case isList(v):
	case v.Kind() == reflect.Map && v.Len() == 0:
		dst.SetZero()
		return
	case v.Kind() == reflect.Map:
		w.fail(&TypeError{Given: v.Type(), Target: p.typ})
		return
	default:
		v = reflect.ValueOf([]any{src})
	}
	given, holds := v.Len(), dst.Len()
	if given > holds {
		text := fmt.Sprintf("expected source data to have length less or equal to %d, got %d", holds, given)
		w.fail(&ShapeError{Given: v.Type(), text: text})
		return
	}
	w.elements(p, v, dst)
}

// elements sets the first elements of dst from those of list v.
func (w *walk) elements(p *Plan, v, dst reflect.Value) {
	list, ok := v.Interface().([]any)
	for i := range v.Len() {
		var src any
		if ok {
			src = list[i]
		} else {
			src = v.Index(i).Interface()
		}
		w.beneath(p, keypath.Segment{Kind: keypath.SegIndex, Index: i}, p.elem, src, dst.Index(i))
	}
}

// mapping sets a map's entries: from a map, from text that is key=value
// entries, or from a struct's fields. A list of none is no entries, as a source
// that has one word for both writes it.
func (w *walk) mapping(p *Plan, v, dst reflect.Value) {
	switch {
	case v.Kind() == reflect.Map:
		w.entries(p, v, dst)
	case v.Kind() == reflect.String && p.readsEntries:
		entries, err := ReadEntries(v.String())
		if err != nil {
			w.fail(err)
			return
		}
		w.entries(p, reflect.ValueOf(entries), dst)
	case v.Kind() == reflect.Struct:
		w.structEntries(p, v, dst)
	case isList(v) && v.Len() == 0:
		if dst.IsNil() {
			dst.Set(reflect.MakeMap(p.typ))
		}
	default:
		w.fail(&TypeError{Given: v.Type(), Target: p.typ})
	}
}

// structEntries sets dst to the fields of struct v, a struct among them to a
// map of its own.
func (w *walk) structEntries(p *Plan, v, dst reflect.Value) {
	entries := reflect.MakeMap(p.typ)
	key := reflect.New(p.key.typ).Elem()
	fields := p.plans.shapes.Entries(v)
	namesEntries := p.key.form == formString || p.key.form == formInterface
	if len(fields) > 0 && !namesEntries {
		w.fail(&TypeError{Given: v.Type(), Target: p.typ})
		return
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		value := reflect.ValueOf(fields[name])
		held := valueOf(fields[name])
		isStruct := held.Kind() == reflect.Struct
		if isStruct && p.elem.form == formInterface {
			nested := reflect.New(p.typ).Elem()
			w.structEntries(p, held, nested)
			value = nested
		}
		if !value.IsValid() {
			value = reflect.Zero(p.elem.typ)
		}
		given := value.Type()
		if !given.AssignableTo(p.elem.typ) {
			text := fmt.Sprintf("cannot assign type %q to map value field of type %q", given, p.elem.typ)
			w.fail(&ShapeError{Given: given, text: text})
			return
		}
		key.Set(reflect.ValueOf(name).Convert(p.key.typ))
		entries.SetMapIndex(key, value)
	}
	dst.Set(entries)
}

// entries sets dst's entries from those of map v, each decoded anew.
func (w *walk) entries(p *Plan, v, dst reflect.Value) {
	if v.IsNil() {
		dst.SetZero()
		return
	}
	n := v.Len()
	if dst.IsNil() {
		dst.Set(reflect.MakeMapWithSize(p.typ, n))
	}
	if n == 0 {
		return
	}
	failures, unused := len(w.result.Failures), len(w.result.Unused)
	e := w.entriesOf(p, dst)
	keyed, ok := v.Interface().(map[string]any)
	if ok {
		for name, src := range keyed {
			e.named(keypath.Segment{Kind: keypath.SegKey, Name: name}, name, src)
		}
	} else {
		for it := v.MapRange(); it.Next(); {
			name := p.plans.shapes.EntryName(it.Key())
			e.keyed(keypath.Segment{Kind: keypath.SegKey, Name: name}, it.Key().Interface(), it.Value().Interface())
		}
	}
	w.inKeyOrder(failures, unused)
}

// inKeyOrder puts what a map's entries added, failures and unused keys, in the
// order of their keys: a map gives its entries in none.
func (w *walk) inKeyOrder(failures, unused int) {
	slices.SortStableFunc(w.result.Failures[failures:], func(a, b Failure) int {
		order := comparePaths(a.At, b.At)
		return order
	})
	slices.SortStableFunc(w.result.Unused[unused:], comparePaths)
}

func comparePaths(a, b keypath.Path) int {
	order := slices.CompareFunc(a, b, func(x, y keypath.Segment) int {
		if x.Index != y.Index {
			byIndex := x.Index - y.Index
			return byIndex
		}
		byName := strings.Compare(x.Name, y.Name)
		return byName
	})
	return order
}

// entrySetter sets the entries of one map. Each entry is decoded into the same
// two values, which the map then copies.
type entrySetter struct {
	w     *walk
	p     *Plan
	into  reflect.Value
	key   reflect.Value
	value reflect.Value
	// plain is a map whose keys are the source's as they are.
	plain bool
}

func (w *walk) entriesOf(p *Plan, into reflect.Value) entrySetter {
	plain := w.hook == nil && p.key.form == formString && !p.key.readsText && !p.key.decodesItself
	e := entrySetter{
		w: w, p: p, into: into, plain: plain,
		key: reflect.New(p.key.typ).Elem(), value: reflect.New(p.elem.typ).Elem(),
	}
	return e
}

// named sets the entry at s from src, its key given as text.
func (e entrySetter) named(s keypath.Segment, name string, src any) {
	if !e.plain {
		e.keyed(s, name, src)
		return
	}
	e.key.SetString(name)
	e.set(s, src)
}

// keyed sets the entry at s from src, unless its key fails.
func (e entrySetter) keyed(s keypath.Segment, key, src any) {
	failures := len(e.w.result.Failures)
	e.key.SetZero()
	e.w.beneath(e.p, s, e.p.key, key, e.key)
	if len(e.w.result.Failures) > failures {
		return
	}
	e.set(s, src)
}

// set sets the entry of the key held from src, unless src fails.
func (e entrySetter) set(s keypath.Segment, src any) {
	failures := len(e.w.result.Failures)
	e.value.SetZero()
	e.w.beneath(e.p, s, e.p.elem, src, e.value)
	if len(e.w.result.Failures) > failures {
		return
	}
	e.into.SetMapIndex(e.key, e.value)
}

// section sets a struct: a copy of a value of its own type, or its fields from
// a map or from a struct of another type.
func (w *walk) section(p *Plan, v, dst reflect.Value) {
	given := v.Type()
	if given == p.typ {
		if p.typ == LocationType {
			v = Detach(v)
		}
		dst.Set(v)
		return
	}
	kind := v.Kind()
	switch kind {
	case reflect.Map:
		keys := given.Key().Kind()
		if keys != reflect.String && keys != reflect.Interface {
			w.fail(&ShapeError{Given: given, text: fmt.Sprintf("needs a map with string keys, has %q keys", keys)})
			return
		}
		w.fields(p, p.plans.stringKeyed(v), dst)
	case reflect.Struct:
		w.fields(p, p.plans.shapes.Entries(v), dst)
	default:
		w.fail(&ShapeError{Given: given, text: fmt.Sprintf("expected a map or struct, got %q", kind)})
	}
}

// stringKeyed is map v with its entries by name.
func (ps *Plans) stringKeyed(v reflect.Value) map[string]any {
	keyed, ok := v.Interface().(map[string]any)
	if ok {
		return keyed
	}
	keyed = make(map[string]any, v.Len())
	for it := v.MapRange(); it.Next(); {
		name := ps.shapes.EntryName(it.Key())
		keyed[name] = it.Value().Interface()
	}
	return keyed
}

// fields sets the fields of struct dst from src. A key that is a field's but
// for letter case sets it when no key is the field's exactly.
func (w *walk) fields(p *Plan, src map[string]any, dst reflect.Value) {
	for _, index := range p.squashed {
		squashed := dst.FieldByIndex(index)
		if squashed.IsNil() {
			squashed.Set(reflect.New(squashed.Type().Elem()))
		}
	}
	taken := 0
	for i := range p.fields {
		f := &p.fields[i]
		value, ok := src[f.key]
		if !ok {
			continue
		}
		if !f.repeats {
			taken++
		}
		w.field(p, f, value, dst)
	}
	if taken < len(src) {
		w.leftover(p, src, dst)
	}
}

func (w *walk) field(p *Plan, f *field, src any, dst reflect.Value) {
	into := dst.FieldByIndex(f.index)
	w.beneath(p, keypath.Segment{Kind: keypath.SegField, Name: f.key}, f.plan, src, into)
}

// leftover is given the keys of src that are no field's exactly.
func (w *walk) leftover(p *Plan, src map[string]any, dst reflect.Value) {
	left := make(map[string]bool, len(src))
	for name := range src {
		left[name] = true
	}
	for i := range p.fields {
		delete(left, p.fields[i].key)
	}
	names := slices.Sorted(maps.Keys(left))
	for i := range p.fields {
		f := &p.fields[i]
		_, exact := src[f.key]
		if exact {
			continue
		}
		at := slices.IndexFunc(names, func(name string) bool {
			ok := strings.EqualFold(name, f.key)
			return ok
		})
		if at < 0 {
			continue
		}
		delete(left, names[at])
		w.field(p, f, src[names[at]], dst)
	}
	names = slices.DeleteFunc(names, func(name string) bool {
		gone := !left[name]
		return gone
	})
	if len(names) == 0 {
		return
	}
	if p.remain == nil {
		for _, name := range names {
			w.unused(name)
		}
		return
	}
	if p.whole {
		w.inside++
		defer func() { w.inside-- }()
	}
	rest := dst.FieldByIndex(p.remain.index)
	if rest.IsNil() {
		rest.Set(reflect.MakeMapWithSize(rest.Type(), len(names)))
	}
	e := w.entriesOf(p.remain.plan, rest)
	for _, name := range names {
		e.named(keypath.MemberSegment(name), name, src[name])
	}
}
