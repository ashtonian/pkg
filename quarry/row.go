package quarry

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// The members a Row writes after its item's (Row.MarshalJSONTo), named as
// a page names the same maps; Define refuses them as members of T's
// (checkRowMembers).
const (
	rowRelationsMember = "_relations"
	rowTruncatedMember = "_truncated"
	rowExpandedMember  = "_expanded"
)

// MarshalJSONTo writes the row to enc as enc's options encode it: Item's
// encoding whole when the row carries no related keys or rows, and
// otherwise Item's JSON object, its members in the order and with the
// bytes Item's encoding wrote them, followed by _relations, _truncated and
// _expanded, each only when not empty. An Item that does not then encode as
// a JSON object is an error.
func (r *Row[T]) MarshalJSONTo(enc *jsontext.Encoder) error {
	if len(r.Relations) == 0 && len(r.Truncated) == 0 && len(r.Expanded) == 0 {
		err := jsonv2.MarshalEncode(enc, &r.Item)
		return err
	}
	item, err := jsonv2.Marshal(&r.Item, enc.Options())
	if err != nil {
		return err
	}
	dec := jsontext.NewDecoder(bytes.NewReader(item))
	kind := dec.PeekKind()
	if kind != '{' {
		err = fmt.Errorf("quarry: a row carrying related keys encodes as a JSON object, and its item encodes as %v", kind)
		return err
	}
	err = copyMembers(enc, dec)
	if err != nil {
		return err
	}
	err = writeMember(enc, rowRelationsMember, r.Relations, len(r.Relations))
	if err != nil {
		return err
	}
	err = writeMember(enc, rowTruncatedMember, r.Truncated, len(r.Truncated))
	if err != nil {
		return err
	}
	err = writeMember(enc, rowExpandedMember, r.Expanded, len(r.Expanded))
	if err != nil {
		return err
	}
	err = enc.WriteToken(jsontext.EndObject)
	return err
}

// MarshalJSON is the row as encoding/json encodes it (MarshalJSONTo), for
// a row reached by value and an encoder that calls only json.Marshaler.
func (r Row[T]) MarshalJSON() ([]byte, error) {
	data, err := jsonv2.Marshal(&r, json.DefaultOptionsV1())
	return data, err
}

// copyMembers writes the object dec holds to enc but for its closing
// brace: its opening brace, then each member's name and value as read.
func copyMembers(enc *jsontext.Encoder, dec *jsontext.Decoder) error {
	start, err := dec.ReadToken()
	if err != nil {
		return err
	}
	err = enc.WriteToken(start)
	if err != nil {
		return err
	}
	var (
		name  jsontext.Token
		value jsontext.Value
	)
	for dec.PeekKind() != '}' {
		name, err = dec.ReadToken()
		if err != nil {
			return err
		}
		err = enc.WriteToken(name)
		if err != nil {
			return err
		}
		value, err = dec.ReadValue()
		if err != nil {
			return err
		}
		err = enc.WriteValue(value)
		if err != nil {
			return err
		}
	}
	return nil
}

// writeMember writes the member name with value to enc, unless value is
// empty (size zero).
func writeMember(enc *jsontext.Encoder, name string, value any, size int) error {
	if size == 0 {
		return nil
	}
	err := enc.WriteToken(jsontext.String(name))
	if err != nil {
		return err
	}
	err = jsonv2.MarshalEncode(enc, value)
	return err
}

// checkRowMembers refuses a field of t that encoding/json writes under a
// member a Row writes after its item's, so a get's row never holds a
// member twice.
func checkRowMembers(t reflect.Type) error {
	encoded, err := core.JSONFieldsOf(t)
	if err != nil {
		err = fmt.Errorf("reading the JSON member names of %s: %w", gowalker.TypeText(t), err)
		return err
	}
	for _, member := range []string{rowRelationsMember, rowTruncatedMember, rowExpandedMember} {
		f, ok := encoded.External(member)
		if ok {
			err = fmt.Errorf("field %s encodes as member %q, which a get's row (Row) carries its related keys and rows in", f.GoName(), member)
			return err
		}
	}
	return nil
}
