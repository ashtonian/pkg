package cbor

import (
	"encoding"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"strings"

	wire "github.com/fxamacker/cbor/v2"
)

// plan says how values of one Go type are written and read.
type plan struct {
	// direct is set when the CBOR library selects the fields and methods
	// encoding/json would. Other types go through their JSON document.
	direct bool
	// viaDocument is set when a direct type is still read through its JSON
	// document.
	viaDocument bool
	times       bool
	enc         wire.EncMode
	dec         wire.DecMode
}

func (c *Codec) planFor(t reflect.Type) (*plan, error) {
	cached, ok := c.plans.Load(t)
	if ok {
		return cached.(*plan), nil
	}
	in := inspection{seen: map[reflect.Type]bool{}}
	in.visit(t)
	p := &plan{times: in.times, viaDocument: in.textUUID}
	// The library's binary option covers every type at once: with it on, a
	// type that has a text form as well would lose it.
	p.direct = !in.differs && (in.uuid == nil || !in.binary)
	if p.direct {
		err := c.settings.modes(p, in.uuid)
		if err != nil {
			err = fmt.Errorf("preparing %s for CBOR: %w", t, err)
			return nil, err
		}
	}
	kept, _ := c.plans.LoadOrStore(t, p)
	return kept.(*plan), nil
}

type inspection struct {
	seen    map[reflect.Type]bool
	differs bool
	times   bool
	binary  bool         // a type other than a UUID has MarshalBinary
	uuid    reflect.Type // the UUID type that has MarshalBinary
	// textUUID is set for a UUID type with text methods only, such as the
	// standard library's. The library would copy a byte string of any length
	// into it.
	textUUID bool
}

func (in *inspection) visit(t reflect.Type) {
	if in.differs || in.seen[t] {
		return
	}
	in.seen[t] = true
	switch t {
	case reflect.TypeFor[*big.Int]():
		return
	case reflect.TypeFor[json.Number]():
		in.differs = true
		return
	}
	if isTime(t) {
		in.times = true
		return
	}
	if t.Kind() == reflect.Pointer {
		in.visit(t.Elem())
		return
	}
	if hasPointerMarshaler(t) {
		// encoding/json calls such a method only on an addressable value; the
		// library always does.
		in.differs = true
		return
	}
	hasJSON := implements(t, reflect.TypeFor[json.Marshaler](), reflect.TypeFor[json.Unmarshaler]())
	hasText := implements(t, reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextUnmarshaler]())
	hasBinary := implements(t, reflect.TypeFor[encoding.BinaryMarshaler](), reflect.TypeFor[encoding.BinaryUnmarshaler]())
	hasCBOR := implements(t, reflect.TypeFor[wire.Marshaler](), reflect.TypeFor[wire.Unmarshaler]())
	switch {
	case hasCBOR:
		return
	case hasBinary && hasText && !hasJSON && isUUID(t):
		in.differs = in.uuid != nil
		in.uuid = t
		return
	case hasJSON:
		// The library would call a text or binary method before MarshalJSON.
		in.differs = hasText || hasBinary
		return
	case hasBinary:
		in.binary = true
	}
	if hasText {
		in.textUUID = in.textUUID || isUUID(t)
		return
	}
	in.visitKind(t)
}

func (in *inspection) visitKind(t reflect.Type) {
	switch t.Kind() {
	case reflect.Interface:
		in.differs = true
	case reflect.Slice, reflect.Array:
		in.visit(t.Elem())
	case reflect.Map:
		key := t.Key()
		if key.Kind() != reflect.String || implements(key, reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextUnmarshaler]()) {
			in.differs = true
			return
		}
		in.visit(t.Elem())
	case reflect.Struct:
		for field := range t.Fields() {
			in.visitField(field)
		}
	}
}

func (in *inspection) visitField(field reflect.StructField) {
	_, tagged := field.Tag.Lookup("cbor")
	if tagged {
		in.differs = true
		return
	}
	tag := field.Tag.Get("json")
	if tag == "-" || (!field.IsExported() && !field.Anonymous) {
		return
	}
	name, options, _ := strings.Cut(tag, ",")
	if !isPlainName(name) || !areKnownOptions(options) {
		in.differs = true
		return
	}
	in.visit(field.Type)
}

func isPlainName(name string) bool {
	for _, r := range name {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		digit := r >= '0' && r <= '9'
		if !letter && !digit && r != '_' && r != '-' && r != '.' {
			return false
		}
	}
	return true
}

func areKnownOptions(options string) bool {
	for option := range strings.SplitSeq(options, ",") {
		if option != "" && option != "omitempty" && option != "omitzero" {
			return false
		}
	}
	return true
}

func implements(t reflect.Type, methods ...reflect.Type) bool {
	pointer := reflect.PointerTo(t)
	for _, method := range methods {
		if pointer.Implements(method) {
			return true
		}
	}
	return false
}

func hasPointerMarshaler(t reflect.Type) bool {
	pointer := reflect.PointerTo(t)
	for _, method := range []reflect.Type{reflect.TypeFor[json.Marshaler](), reflect.TypeFor[encoding.TextMarshaler]()} {
		if pointer.Implements(method) && !t.Implements(method) {
			return true
		}
	}
	return false
}

func isUUID(t reflect.Type) bool {
	return t.Kind() == reflect.Array && t.Len() == 16 && t.Elem().Kind() == reflect.Uint8
}

func (s settings) modes(p *plan, uuid reflect.Type) error {
	encOptions := wire.EncOptions{
		OmitEmpty:               wire.OmitEmptyGoValue,
		NaNConvert:              wire.NaNConvertReject,
		InfConvert:              wire.InfConvertReject,
		ByteArray:               wire.ByteArrayToArray,
		Time:                    wire.TimeUnixMicro,
		TimeTag:                 wire.EncTagRequired,
		BinaryMarshaler:         wire.BinaryMarshalerNone, // the library's default calls it
		TextMarshaler:           wire.TextMarshalerTextString,
		JSONMarshalerTranscoder: jsonToCBOR{},
	}
	if s.textForms {
		encOptions.Time = wire.TimeRFC3339NanoUTC
	}
	decOptions := s.decOptions()
	decOptions.BinaryUnmarshaler = wire.BinaryUnmarshalerNone
	decOptions.TextUnmarshaler = wire.TextUnmarshalerTextString
	document, err := s.decOptions().DecMode()
	if err != nil {
		return err
	}
	decOptions.JSONUnmarshalerTranscoder = cborToJSON{document: document}
	if s.unknownFields {
		decOptions.ExtraReturnErrors = wire.ExtraDecErrorUnknownField
	}
	tags := wire.NewTagSet()
	if uuid != nil {
		decOptions.BinaryUnmarshaler = wire.BinaryUnmarshalerByteString
	}
	if uuid != nil && !s.textForms {
		encOptions.BinaryMarshaler = wire.BinaryMarshalerByteString
		err = tags.Add(wire.TagOptions{EncTag: wire.EncTagRequired, DecTag: wire.DecTagOptional}, uuid, uuidTag)
		if err != nil {
			return err
		}
	}
	p.enc, err = encOptions.EncModeWithTags(tags)
	if err != nil {
		return err
	}
	p.dec, err = decOptions.DecModeWithTags(tags)
	return err
}

func (s settings) decOptions() wire.DecOptions {
	options := wire.DecOptions{
		DupMapKey:        wire.DupMapKeyEnforcedAPF,
		MaxNestedLevels:  s.maxDepth,
		MaxArrayElements: s.maxItems,
		MaxMapPairs:      s.maxItems,
		BigIntDec:        wire.BigIntDecodePointer,
		DefaultMapType:   reflect.TypeFor[map[string]any](),
	}
	return options
}
