package msgpack

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// decodeFunc reads the value at the decoder's position into v, which can be
// set. A value v cannot hold is recorded and passed over.
type decodeFunc func(d *decoder, v reflect.Value)

// decodePlan is how one type is read. See encodePlan.
type decodePlan struct {
	decode decodeFunc
}

// decodePlans caches the finished plans. A program has a fixed set of types,
// which bounds it.
var decodePlans sync.Map //nolint:gochecknoglobals // planKey to *decodePlan: immutable per-type data

func decodePlanFor(t reflect.Type) *decodePlan {
	key := planKey{typ: t}
	cached, ok := decodePlans.Load(key)
	if ok {
		plan := cached.(*decodePlan)
		return plan
	}
	builder := decodeBuilder{plans: make(map[planKey]*decodePlan)}
	plan := builder.plan(t, false)
	for built, finished := range builder.plans {
		decodePlans.LoadOrStore(built, finished)
	}
	return plan
}

// decodeBuilder builds a type's plan and those it needs, publishing none of
// them until all are complete.
type decodeBuilder struct {
	plans map[planKey]*decodePlan
}

func (b *decodeBuilder) plan(t reflect.Type, quoted bool) *decodePlan {
	key := planKey{typ: t, quoted: quoted}
	cached, ok := decodePlans.Load(key)
	if ok {
		plan := cached.(*decodePlan)
		return plan
	}
	building, ok := b.plans[key]
	if ok {
		return building
	}
	plan := new(decodePlan)
	b.plans[key] = plan
	plan.decode = b.decoder(t, quoted)
	return plan
}

func (b *decodeBuilder) decoder(t reflect.Type, quoted bool) decodeFunc {
	switch t {
	case reflect.TypeFor[time.Time]():
		return decodeTime
	case reflect.TypeFor[json.RawMessage]():
		return decodeRawMessage
	case reflect.TypeFor[json.Number]():
		if quoted {
			return decodeQuoted
		}
		return decodeNumber
	}
	_, holdsUUID := uuidField(t)
	switch {
	case t.Kind() == reflect.Pointer:
		elem := b.plan(t.Elem(), quoted && t.Elem().Kind() != reflect.Pointer)
		decode := decodePointer(elem, quoted)
		return decode
	case t.Kind() == reflect.Interface:
		return decodeInterface
	case addressedHas[json.Unmarshaler](t):
		if holdsUUID {
			decode := decodeUUID(decodeJSONMethod, jsonFromUUID)
			return decode
		}
		return decodeJSONMethod
	case hasUnmarshalJSONFrom(t):
		return decodeThroughJSON
	case addressedHas[encoding.TextUnmarshaler](t):
		if holdsUUID {
			decode := decodeUUID(decodeTextMethod, textFromUUID)
			return decode
		}
		return decodeTextMethod
	case quoted:
		return decodeQuoted
	}
	decode := b.kind(t)
	return decode
}

func (b *decodeBuilder) kind(t reflect.Type) decodeFunc {
	var decode decodeFunc
	kind := t.Kind()
	switch kind {
	case reflect.Bool:
		return decodeBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return decodeInt
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return decodeUint
	case reflect.Float32, reflect.Float64:
		return decodeFloat
	case reflect.String:
		return decodeString
	case reflect.Struct:
		decode = b.structure(t)
	case reflect.Map:
		decode = b.mapping(t)
	case reflect.Slice:
		elem := t.Elem()
		decode = decodeSlice(b.plan(elem, false))
		if isByte(elem) {
			decode = decodeBytes(decode)
		}
	case reflect.Array:
		decode = decodeArray(b.plan(t.Elem(), false))
	default:
		return decodeUnsupported
	}
	return decode
}

// decodeUnsupported is for a kind no document value fits.
func decodeUnsupported(d *decoder, v reflect.Value) {
	start := d.pos
	h := d.next()
	if h.kind != wireNil {
		d.mismatch(start, h, v.Type())
	}
}

func decodePointer(elem *decodePlan, quoted bool) decodeFunc {
	decode := func(d *decoder, v reflect.Value) {
		isNil := d.nextIsNil() || (quoted && d.nextIsQuotedNull())
		switch {
		case (isNil || v.IsNil()) && !v.CanSet():
			d.fail(embeddedPointerError(v.Type()))
			if !isNil {
				d.pos = skip(d.data, d.pos)
			}
			return
		case isNil:
			v.SetZero()
			return
		case v.IsNil():
			v.Set(reflect.New(v.Type().Elem()))
		}
		elem.decode(d, v.Elem())
	}
	return decode
}

// embeddedPointerError reports a nil embedded pointer of type t that
// reflection cannot set, in encoding/json's words.
func embeddedPointerError(t reflect.Type) error {
	err := fmt.Errorf("json: cannot set embedded pointer to unexported struct: %v", t.Elem())
	return err
}

// nextIsQuotedNull consumes the string "null", which a field with the string
// option reads as null.
func (d *decoder) nextIsQuotedNull() bool {
	h, pos, _ := readHead(d.data, d.pos)
	if h.kind != wireString {
		return false
	}
	text, end := readText(d.data, pos, h)
	if string(text) != "null" {
		return false
	}
	d.pos = end
	return true
}

// decodeInterface fills an interface that has no methods with the plain Go
// value of whatever comes. One that already holds a pointer has the value
// decoded into what it points to, as encoding/json does.
func decodeInterface(d *decoder, v reflect.Value) {
	held, ok := heldTarget(v)
	isNil := d.nextIsNil()
	switch {
	case isNil && ok && held.Kind() == reflect.Pointer:
		held.SetZero()
		return
	case isNil:
		v.SetZero()
		return
	case ok:
		plan := decodePlanFor(held.Type())
		plan.decode(d, held)
		return
	case v.NumMethod() != 0:
		start := d.pos
		h := d.next()
		d.mismatch(start, h, v.Type())
		return
	}
	value := d.any()
	v.Set(reflect.ValueOf(value))
}

// heldTarget returns what the pointer in interface v points to, unless that
// is v itself.
func heldTarget(v reflect.Value) (reflect.Value, bool) {
	pointer := v.Elem()
	isPointer := pointer.Kind() == reflect.Pointer && !pointer.IsNil()
	if !isPointer {
		return reflect.Value{}, false
	}
	held := pointer.Elem()
	isOther := held.Type() != v.Type() || !v.CanAddr() || held.Addr().Pointer() != v.Addr().Pointer()
	return held, isOther
}

func decodeSlice(elem *decodePlan) decodeFunc {
	decode := func(d *decoder, v reflect.Value) {
		start := d.pos
		h := d.next()
		switch h.kind {
		case wireNil:
			v.SetZero()
			return
		case wireArray:
		default:
			d.mismatch(start, h, v.Type())
			return
		}
		// The check has read this many elements, so the count is real.
		count := int(h.n)
		if count == 0 {
			v.Set(reflect.MakeSlice(v.Type(), 0, 0))
			return
		}
		capacity := v.Cap()
		if count > capacity {
			v.Grow(count - v.Len())
		}
		v.SetLen(count)
		for i := range count {
			elem.decode(d, v.Index(i))
		}
	}
	return decode
}

func decodeArray(elem *decodePlan) decodeFunc {
	decode := func(d *decoder, v reflect.Value) {
		start := d.pos
		h := d.next()
		switch h.kind {
		case wireNil:
			return
		case wireArray:
		default:
			d.mismatch(start, h, v.Type())
			return
		}
		count := int(h.n)
		length := v.Len()
		for i := range count {
			if i < length {
				elem.decode(d, v.Index(i))
			} else {
				d.pos = skip(d.data, d.pos)
			}
		}
		for i := count; i < length; i++ {
			v.Index(i).SetZero()
		}
	}
	return decode
}

func (b *decodeBuilder) mapping(t reflect.Type) decodeFunc {
	setKey := mapKeySetter(t.Key())
	if setKey == nil {
		decode := decodeOtherMap(t)
		return decode
	}
	elem := b.plan(t.Elem(), false)
	decode := func(d *decoder, v reflect.Value) {
		start := d.pos
		h := d.next()
		switch h.kind {
		case wireNil:
			v.SetZero()
			return
		case wireMap:
		default:
			d.mismatch(start, h, v.Type())
			return
		}
		if v.IsNil() {
			v.Set(reflect.MakeMapWithSize(t, int(h.n)))
		}
		members, ok := reflect.TypeAssert[map[string]any](v)
		if ok {
			d.object(members, h)
			return
		}
		key := reflect.New(t.Key()).Elem()
		value := reflect.New(t.Elem()).Elem()
		for range h.n {
			keyStart := d.pos
			name := d.key()
			key.SetZero()
			err := setKey(key, name)
			if err != nil {
				d.failKey(err, keyStart, name, t.Key())
				d.pos = skip(d.data, d.pos)
				continue
			}
			value.SetZero()
			elem.decode(d, value)
			v.SetMapIndex(key, value)
		}
	}
	return decode
}

// decodeOtherMap is for keys encoding/json documents no text for. See
// encodeOtherMap.
func decodeOtherMap(t reflect.Type) decodeFunc {
	decode := func(d *decoder, v reflect.Value) {
		if d.nextIsNil() {
			v.SetZero()
			return
		}
		decodeThroughJSON(d, v)
	}
	return decode
}

// errMapKey marks a key that is not the number its map's key type needs.
var errMapKey = fmt.Errorf("msgpack: map key: %w", strconv.ErrSyntax)

// failKey reports a map key its map cannot hold. A key type's own method
// has its error returned as it is, as encoding/json does.
func (d *decoder) failKey(err error, start int, name []byte, t reflect.Type) {
	if !errors.Is(err, errMapKey) {
		d.fail(err)
		return
	}
	end := d.pos
	d.mismatchValue(start, "number "+string(name), t)
	d.pos = end
}

// mapKeySetter returns the function that stores a document's key in a map
// key of type t, or nil when there is none.
func mapKeySetter(t reflect.Type) func(key reflect.Value, name []byte) error {
	hasText := addressedHas[encoding.TextUnmarshaler](t)
	if hasText {
		setter := func(key reflect.Value, name []byte) error {
			err := key.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText(name)
			return err
		}
		return setter
	}
	kind := t.Kind()
	switch kind {
	case reflect.String:
		setter := func(key reflect.Value, name []byte) error {
			key.SetString(string(name))
			return nil
		}
		return setter
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		setter := func(key reflect.Value, name []byte) error {
			i, err := strconv.ParseInt(string(name), 10, t.Bits())
			if err != nil {
				return errMapKey
			}
			key.SetInt(i)
			return nil
		}
		return setter
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		setter := func(key reflect.Value, name []byte) error {
			u, err := strconv.ParseUint(string(name), 10, t.Bits())
			if err != nil {
				return errMapKey
			}
			key.SetUint(u)
			return nil
		}
		return setter
	}
	return nil
}

// decodeQuoted reads a field with the string option: the scalar's JSON text
// inside a string.
func decodeQuoted(d *decoder, v reflect.Value) {
	start := d.pos
	h := d.next()
	if h.kind == wireNil {
		return
	}
	text, ok := d.text(h)
	if !ok {
		d.mismatch(start, h, v.Type())
		return
	}
	literal := string(text)
	if literal == "null" {
		return
	}
	stored := setScalar(v, literal)
	if !stored {
		value := "string " + strconv.Quote(literal)
		d.mismatchValue(start, value, v.Type())
	}
}

// setScalar stores the JSON text of a scalar in v and reports whether it
// could. A number may have the leading zeros encoding/json allows here.
func setScalar(v reflect.Value, literal string) bool {
	kind := v.Kind()
	switch kind {
	case reflect.Bool:
		if literal != "true" && literal != "false" {
			return false
		}
		v.SetBool(literal == "true")
		return true
	case reflect.String:
		stored := setQuotedString(v, literal)
		return stored
	}
	// strconv also reads a plus sign, hexadecimal and names such as Inf.
	foreign := strings.Trim(literal, "0123456789+-.eE")
	if foreign != "" || strings.HasPrefix(literal, "+") {
		return false
	}
	bits := v.Type().Bits()
	switch {
	case v.CanInt():
		i, err := strconv.ParseInt(literal, 10, bits)
		if err != nil {
			return false
		}
		v.SetInt(i)
	case v.CanUint():
		u, err := strconv.ParseUint(literal, 10, bits)
		if err != nil {
			return false
		}
		v.SetUint(u)
	default:
		f, err := strconv.ParseFloat(literal, bits)
		if err != nil {
			return false
		}
		v.SetFloat(f)
	}
	return true
}

// setQuotedString stores a JSON string's text in v or, in a json.Number, the
// number the literal spells.
func setQuotedString(v reflect.Value, literal string) bool {
	isNumber := v.Type() == reflect.TypeFor[json.Number]()
	if isNumber {
		end, ok := scanNumber(literal, 0)
		if !ok || end != len(literal) {
			return false
		}
		v.SetString(literal)
		return true
	}
	var content string
	err := json.Unmarshal([]byte(literal), &content)
	if err != nil {
		return false
	}
	v.SetString(content)
	return true
}

// fieldDecoder reads one member of a struct.
type fieldDecoder struct {
	name  string
	index []int
	plan  *decodePlan
}

// structDecoder reads a struct's members by name.
type structDecoder struct {
	fields []fieldDecoder
	exact  map[string]int
	// folded finds a field by a name in another case. Of fields whose names
	// differ only in case, the shallowest is there.
	folded map[string]int
}

func (b *decodeBuilder) structure(t reflect.Type) decodeFunc {
	selected, ok := structFields(t)
	if !ok {
		return decodeThroughJSON
	}
	s := &structDecoder{
		fields: make([]fieldDecoder, len(selected)),
		exact:  make(map[string]int, len(selected)),
		folded: make(map[string]int, len(selected)),
	}
	for i := range selected {
		field := &selected[i]
		s.fields[i] = fieldDecoder{name: field.name, index: field.index, plan: b.plan(field.typ, field.quoted)}
		s.exact[field.name] = i
		folded := string(appendFolded(nil, []byte(field.name)))
		other, taken := s.folded[folded]
		if !taken || len(field.index) < len(selected[other].index) {
			s.folded[folded] = i
		}
	}
	decode := s.decode
	return decode
}

func (s *structDecoder) decode(d *decoder, v reflect.Value) {
	start := d.pos
	h := d.next()
	switch h.kind {
	case wireNil:
		return
	case wireMap:
	default:
		d.mismatch(start, h, v.Type())
		return
	}
	expected := 0
	for range h.n {
		keyStart := d.pos
		name := d.key()
		i, ok := s.find(name, expected)
		if !ok {
			if d.strict && d.err == nil {
				d.err = &UnknownFieldError{Pointer: pointerTo(d.data, keyStart)}
			}
			d.pos = skip(d.data, d.pos)
			continue
		}
		expected = i + 1
		field := &s.fields[i]
		target, err := settableField(v, field.index)
		if err != nil {
			d.fail(err)
			d.pos = skip(d.data, d.pos)
			continue
		}
		field.plan.decode(d, target)
	}
}

// find returns the field a key names. Members mostly arrive in the order
// the struct declares them, so it tries the field after the last one first.
func (s *structDecoder) find(name []byte, expected int) (int, bool) {
	if expected < len(s.fields) && s.fields[expected].name == string(name) {
		return expected, true
	}
	i, ok := s.exact[string(name)]
	if ok {
		return i, true
	}
	var buf [64]byte
	folded := appendFolded(buf[:0], name)
	i, ok = s.folded[string(folded)]
	return i, ok
}

// settableField returns the field at index in struct v, allocating the
// embedded pointers on the way.
func settableField(v reflect.Value, index []int) (reflect.Value, error) {
	last := len(index) - 1
	for _, position := range index[:last] {
		v = v.Field(position)
		isPointer := v.Kind() == reflect.Pointer
		if !isPointer {
			continue
		}
		missing := v.IsNil()
		if missing && !v.CanSet() {
			err := embeddedPointerError(v.Type())
			return reflect.Value{}, err
		}
		if missing {
			v.Set(reflect.New(v.Type().Elem()))
		}
		v = v.Elem()
	}
	field := v.Field(index[last])
	return field, nil
}

// appendFolded writes name so that two names come out equal when
// strings.EqualFold matches them, the way encoding/json falls back to a
// field in another case.
func appendFolded(buf, name []byte) []byte {
	for len(name) > 0 {
		c := name[0]
		if c < utf8.RuneSelf {
			if c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			buf = append(buf, c)
			name = name[1:]
			continue
		}
		r, size := utf8.DecodeRune(name)
		buf = utf8.AppendRune(buf, foldRune(r))
		name = name[size:]
	}
	return buf
}

// foldRune returns the smallest of the runes that differ from r only in
// case.
func foldRune(r rune) rune {
	for {
		next := unicode.SimpleFold(r)
		if next <= r {
			return next
		}
		r = next
	}
}
