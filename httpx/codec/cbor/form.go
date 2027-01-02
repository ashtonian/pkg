package cbor

import (
	"encoding/json"
	"fmt"
	"reflect"

	wire "github.com/fxamacker/cbor/v2"
)

// form is one configuration of the library's encoder. Its options cover every
// type at once, so a value can only be written with a form that suits all the
// types in it.
type form struct {
	text      bool         // call MarshalText; without it MarshalJSON is reached
	binary    bool         // call MarshalBinary
	textTimes bool         // write times as RFC 3339 text
	uuid      reflect.Type // written under tag 37; the library allows one per tag
	numbers   bool         // mark each json.Number with tagNumber
}

// formFor returns the form that meets n, or false when none does.
func (s settings) formFor(n needs) (form, bool) {
	f := form{text: n.text, textTimes: s.textForms, numbers: n.numbers}
	// Only the UUIDs of uuid may be under tag 37 when its zero value is looked for.
	isClear := !n.ownZero || !n.ownCBOR
	if n.uuid != nil && !n.uuids && !s.textForms && isClear {
		// Without its MarshalBinary a UUID is written as the array it is, which
		// a type that is no UUID may be too.
		f.binary = n.binaryUUID && !n.noBinary
		if f.binary || !n.text && !n.byteArrays {
			f.uuid = n.uuid
		}
	}
	f.text = f.text || n.uuid != nil && f.uuid == nil
	conflicts := f.text && n.noText || n.quoted && n.readsJSON
	ok := !n.document && !conflicts
	return f, ok
}

func (c *Codec) encoderFor(f form) (wire.EncMode, error) {
	cached, ok := c.encoders.Load(f)
	if ok {
		encoder := cached.(wire.EncMode)
		return encoder, nil
	}
	made, err := c.settings.newEncoder(f)
	if err != nil {
		err = fmt.Errorf("configuring the CBOR encoder: %w", err)
		return nil, err
	}
	kept, _ := c.encoders.LoadOrStore(f, made)
	encoder := kept.(wire.EncMode)
	return encoder, nil
}

func (s settings) newEncoder(f form) (wire.EncMode, error) {
	options := wire.EncOptions{
		Sort:                    wire.SortBytewiseLexical, // the library's default is the order of Go's range
		OmitEmpty:               wire.OmitEmptyGoValue,
		NaNConvert:              wire.NaNConvertReject,
		InfConvert:              wire.InfConvertReject,
		ByteArray:               wire.ByteArrayToArray,
		Time:                    wire.TimeUnixDynamic, // TimeUnixMicro rounds twice, which can lose a microsecond
		TimeTag:                 wire.EncTagRequired,
		BinaryMarshaler:         wire.BinaryMarshalerNone, // the library's default calls it
		TextMarshaler:           wire.TextMarshalerNone,
		JSONMarshalerTranscoder: s.toCBOR(),
	}
	if f.textTimes {
		options.Time = wire.TimeRFC3339NanoUTC
	}
	if f.text {
		options.TextMarshaler = wire.TextMarshalerTextString
	}
	tags := wire.NewTagSet()
	if f.binary {
		options.BinaryMarshaler = wire.BinaryMarshalerByteString
	}
	if f.uuid != nil {
		if !f.binary {
			options.ByteArray = wire.ByteArrayToByteSlice
		}
		err := tags.Add(wire.TagOptions{EncTag: wire.EncTagRequired, DecTag: wire.DecTagOptional}, f.uuid, tagUUID)
		if err != nil {
			return nil, err
		}
	}
	if f.numbers {
		err := tags.Add(wire.TagOptions{EncTag: wire.EncTagRequired, DecTag: wire.DecTagOptional}, reflect.TypeFor[json.Number](), tagNumber)
		if err != nil {
			return nil, err
		}
	}
	encoder, err := options.EncModeWithTags(tags)
	return encoder, err
}

func (s settings) documentOptions() wire.DecOptions {
	options := wire.DecOptions{
		DupMapKey:         wire.DupMapKeyEnforcedAPF,
		MaxNestedLevels:   s.maxDepth,
		MaxArrayElements:  s.maxItems,
		MaxMapPairs:       s.maxItems,
		BigIntDec:         wire.BigIntDecodePointer,
		DefaultMapType:    reflect.TypeFor[map[string]any](),
		NaN:               wire.NaNDecodeForbidden,
		Inf:               wire.InfDecodeForbidden,
		BinaryUnmarshaler: wire.BinaryUnmarshalerNone, // the library's default calls it
	}
	return options
}

func (s settings) decoderOptions(document wire.DecMode) wire.DecOptions {
	options := s.documentOptions()
	options.TextUnmarshaler = wire.TextUnmarshalerTextString
	options.JSONUnmarshalerTranscoder = s.toJSON(document)
	if s.goPeers {
		options.IntDec = wire.IntDecConvertSignedOrBigInt
	}
	if s.unknownFields {
		options.ExtraReturnErrors = wire.ExtraDecErrorUnknownField
	}
	return options
}
