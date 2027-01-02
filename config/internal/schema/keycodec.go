package schema

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-viper/mapstructure/v2"

	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/gowalker"
)

// A map entry is named in a key by its key's text: ports["80"],
// levels["WARN"], routes["10.0.0.0/8"]. One KeyCodec per key type says
// what that text is and reads it back, and every walk that names an entry
// or follows a named one goes through it, so the key a source tree, a
// decoded config, an edit and a validation failure name an entry by is one
// key.
//
// The text is the key's own: what MarshalText writes for a type that reads
// text back with UnmarshalText, a time.Duration's String, and otherwise the
// key's kind — a string as it is, a number in decimal, an fs.FileMode in
// octal, a bool as true or false. Text is read back exactly as a load
// decodes a source's key into the map: weakly typed, through the built-in
// decode hooks, so "010" is the integer 10 and "0x10" is 16 (see
// scalarText). A WithDecodeHook that reads a key type its own way is not
// consulted: a key's spelling does not depend on a load's options. Text
// names an entry only when its key is one entry a map can hold and name
// again: a key equal to itself whose own text reads back to it, so "60s"
// and "1m" are one entry, written "1m0s".
//
// A map keyed by any other type — an interface, a struct without text
// methods, a type that reads text but writes none — has no codec: it is
// decoded whole, and its field owns what lies beneath it. A url.URL is one of
// them: a key's name is shown as it is, and a URL's text may hold a password.

// KeyCodec writes and reads the keys of one map key type.
type KeyCodec struct {
	typ   reflect.Type
	write func(k reflect.Value) (string, error)
	// Plain is a string kind no built-in hook reads: its text is the key.
	Plain bool
	// decoders holds idle *keyDecoder: building a mapstructure decoder costs
	// more than the decode it runs. There is one pool per codec and one codec
	// per key type, and a pool keeps only the decoders reads used at once
	// until the GC releases them, so nothing here grows with input.
	decoders sync.Pool
}

// keyDecoder decodes into its own result, which no other read touches
// while it is out of the pool. The built-in hooks hold no state between
// decodes.
type keyDecoder struct {
	dec    *mapstructure.Decoder
	result reflect.Value
}

// keyCodecs holds each key type's codec: reflect.Type → *KeyCodec, nil for
// a type with none.
var keyCodecs sync.Map //nolint:gochecknoglobals // process-wide cache of immutable per-type data, bounded by the program's types

// KeyCodecOf is t's codec, built once per type, or nil when a key of type t
// has no text.
func KeyCodecOf(t reflect.Type) *KeyCodec {
	c, ok := keyCodecs.Load(t)
	if ok {
		codecOf := c.(*KeyCodec)
		return codecOf
	}
	c, _ = keyCodecs.LoadOrStore(t, newKeyCodec(t))
	codecOf := c.(*KeyCodec)
	return codecOf
}

func newKeyCodec(t reflect.Type) *KeyCodec {
	p := reflect.PointerTo(t)
	if p.Implements(mapstructureUnmarshaler) {
		return nil // it reads its input its own way
	}
	readsText := p.Implements(textUnmarshaler)
	c := &KeyCodec{typ: t, Plain: t.Kind() == reflect.String && !readsText}
	switch {
	case t == decode.DurationType:
		c.write = func(k reflect.Value) (string, error) {
			duration := time.Duration(k.Int()).String()
			return duration, nil
		}
	case t == decode.FileModeType:
		c.write = func(k reflect.Value) (string, error) {
			mode := FileModeText(k.Uint())
			return mode, nil
		}
	case readsText && decode.MarshalsText(t):
		c.write = writeText
	case readsText && t.Kind() != reflect.String:
		return nil // it reads text, but has none of its own to be named by
	default:
		c.write = kindText(t)
	}
	if c.write == nil {
		return nil
	}
	return c
}

// kindText writes a key of t by its kind, as the decoder reads one.
func kindText(t reflect.Type) func(reflect.Value) (string, error) {
	kind := t.Kind()
	switch kind {
	case reflect.String:
		text := func(k reflect.Value) (string, error) {
			text := k.String()
			return text, nil
		}
		return text
	case reflect.Bool:
		text := func(k reflect.Value) (string, error) {
			text := strconv.FormatBool(k.Bool())
			return text, nil
		}
		return text
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		text := func(k reflect.Value) (string, error) {
			text := strconv.FormatInt(k.Int(), 10)
			return text, nil
		}
		return text
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		text := func(k reflect.Value) (string, error) {
			text := strconv.FormatUint(k.Uint(), 10)
			return text, nil
		}
		return text
	case reflect.Float32, reflect.Float64:
		bits := t.Bits()
		text := func(k reflect.Value) (string, error) {
			text := strconv.FormatFloat(k.Float(), 'g', -1, bits)
			return text, nil
		}
		return text
	}
	return nil
}

func writeText(k reflect.Value) (string, error) {
	text, _, err := decode.TextOf(k)
	if err != nil {
		err = fmt.Errorf("writing a %s map key as text: %w", gowalker.TypeText(k.Type()), err)
		return "", err
	}
	return text, nil
}

// text is k's text, k a key of the codec's type or an interface holding one.
func (c *KeyCodec) text(k reflect.Value) (string, error) {
	kind := k.Kind()
	if kind == reflect.Interface {
		k = k.Elem()
	}
	kType := k.Type()
	if kType != c.typ {
		k = k.Convert(c.typ)
	}
	text, err := c.write(k)
	return text, err
}

// Parse reads text as a load decodes a source's key into the map.
func (c *KeyCodec) Parse(text string) (reflect.Value, error) {
	k, _, err := c.read(text)
	return k, err
}

// Canonical is the one text of the key text reads as: "010" is "10".
func (c *KeyCodec) Canonical(text string) (string, error) {
	_, canonical, err := c.read(text)
	return canonical, err
}

// Read is the key text reads as and that key's own text. It refuses a key
// the map cannot hold as one entry named by its text: one unequal to
// itself, which no lookup finds, or one whose text reads back to another
// key, which that text would name instead.
func (c *KeyCodec) read(text string) (key reflect.Value, canonical string, err error) {
	if c.Plain {
		key = reflect.ValueOf(text).Convert(c.typ)
		return key, text, nil
	}
	key, err = c.decode(text)
	if err != nil {
		return reflect.Value{}, "", err
	}
	canonical, err = c.text(key)
	if err != nil {
		return reflect.Value{}, "", err
	}
	// Text that is its key's own has just been read back: decoding is
	// deterministic, so only the comparison is left to make.
	again := key
	if canonical != text {
		again, err = c.decode(canonical)
	}
	if err != nil || !again.Equal(key) {
		err = fmt.Errorf("%q reads as a %s key that its text %q does not read back to", text, gowalker.TypeText(c.typ), canonical)
		return reflect.Value{}, "", err
	}
	return key, canonical, nil
}

// decode is a new key decoded from text. The pooled result is zeroed first,
// so a decode that sets part of it, or fails, leaves nothing for the next.
func (c *KeyCodec) decode(text string) (reflect.Value, error) {
	d, ok := c.decoders.Get().(*keyDecoder)
	if !ok {
		var err error
		d, err = c.newDecoder()
		if err != nil {
			return reflect.Value{}, err
		}
	}
	defer c.decoders.Put(d)
	d.result.SetZero()
	err := d.dec.Decode(text)
	if err != nil {
		return reflect.Value{}, err
	}
	key := reflect.New(c.typ).Elem()
	key.Set(d.result)
	return key, nil
}

func (c *KeyCodec) newDecoder() (*keyDecoder, error) {
	result := reflect.New(c.typ)
	dec, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		DecodeHook:       BuiltinDecodeHook(),
		WeaklyTypedInput: true,
		Result:           result.Interface(),
	})
	if err != nil {
		return nil, err
	}
	d := &keyDecoder{dec: dec, result: result.Elem()}
	return d, nil
}

// BuiltinDecodeHooks is the decode hooks every load runs, after a caller's:
// a number or bool to one of another type when it fits (checkedScalar),
// string → time.Duration, comma-separated string → slice, a struct to one of
// another type through text (textBetween), TextUnmarshaler, string → url.URL
// and time.Location (readStdText), text bound for a number or a bool by the
// rules of its field's type (scalarText), and last a value already of its
// target type set as it is (setTyped, setLocation).
func BuiltinDecodeHooks() []mapstructure.DecodeHookFunc {
	hooks := []mapstructure.DecodeHookFunc{
		mapstructure.DecodeHookFuncType(plainInput),
		mapstructure.DecodeHookFuncValue(checkedScalar),
		mapstructure.StringToTimeDurationHookFunc(),
		mapstructure.DecodeHookFuncType(stringToSlice),
		mapstructure.DecodeHookFuncType(stringToMap),
		mapstructure.DecodeHookFuncType(textBetween),
		mapstructure.TextUnmarshallerHookFunc(),
		mapstructure.DecodeHookFuncType(readStdText),
		mapstructure.DecodeHookFuncType(scalarText),
		mapstructure.DecodeHookFuncValue(setTyped),
		mapstructure.DecodeHookFuncValue(setLocation),
	}
	return hooks
}

// BuiltinDecodeHook is BuiltinDecodeHooks as one, for a decode no caller's
// hook takes part in: a key's text, a tag's, a secret.
func BuiltinDecodeHook() mapstructure.DecodeHookFunc {
	hook := mapstructure.ComposeDecodeHookFunc(BuiltinDecodeHooks()...)
	return hook
}

// EntryName is the text naming the entry of key k in a map a source, a
// tree or a config holds: its codec's text. A key with no text, or whose
// MarshalText fails, is named by how it prints, so a diagnostic can still
// point at it; no key selects that entry.
func EntryName(k reflect.Value) string {
	kind := k.Kind()
	if kind == reflect.Interface && !k.IsNil() {
		k = k.Elem()
	}
	c := KeyCodecOf(k.Type())
	if c != nil {
		text, err := c.text(k)
		if err == nil {
			return text
		}
	}
	name := fmt.Sprint(k.Interface())
	return name
}

// EntryKey is the key of map m whose entry text names, read as a load
// reads a source's key into m; ok is false when m holds no such entry.
func EntryKey(m reflect.Value, text string) (reflect.Value, bool) {
	c := KeyCodecOf(m.Type().Key())
	if c == nil {
		return reflect.Value{}, false
	}
	k, err := c.Parse(text)
	failed := err != nil || !m.MapIndex(k).IsValid()
	if failed {
		return reflect.Value{}, false
	}
	return k, true
}

// NamedEntry is one entry of a map, named by its key's text.
type NamedEntry struct {
	Name  string
	Value reflect.Value
}

// SortedEntries is m's entries in the order of their names.
func SortedEntries(m reflect.Value) []NamedEntry {
	out := make([]NamedEntry, 0, m.Len())
	for it := m.MapRange(); it.Next(); {
		out = append(out, NamedEntry{Name: EntryName(it.Key()), Value: it.Value()})
	}
	slices.SortFunc(out, func(a, b NamedEntry) int {
		cmp := strings.Compare(a.Name, b.Name)
		return cmp
	})
	return out
}

// setTyped sets data that is already a value of its target's type, or a
// pointer to one, as a copy of it, where the target decodes itself
// (mapstructure.Unmarshaler), and stops the decode there. Its
// UnmarshalMapstructure reads what a source writes, such as a map, and is
// handed whatever data is: a typed value from a provider, WithDefaults or
// a baseline config would reach it too. mapstructure already sets a value
// of any other type as it is.
func setTyped(from, to reflect.Value) (any, error) {
	matched := !from.IsValid() || !to.CanSet() || !decodesInput(to.Type())
	if matched {
		typed := from.Interface()
		return typed, nil
	}
	v := from
	matched = v.Type() != to.Type() && v.Kind() == reflect.Pointer && v.Type().Elem() == to.Type() && !v.IsNil()
	if matched {
		v = v.Elem()
	}
	vType := v.Type()
	toType := to.Type()
	if vType != toType {
		typed := from.Interface()
		return typed, nil
	}
	to.Set(deepcopy.Value(v))
	return nil, nil // nothing left to decode
}

// decodesInput reports a type whose value, or pointer, reads its decode
// input itself (mapstructure.Unmarshaler).
func decodesInput(t reflect.Type) bool {
	ok := t.Implements(mapstructureUnmarshaler) || reflect.PointerTo(t).Implements(mapstructureUnmarshaler)
	return ok
}
