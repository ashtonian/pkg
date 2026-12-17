package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// GetParams is one get request: what quarry's Resource.ParseGet reads from a
// query string, the includes, field mask and expansions of one row. Zero
// members are left out, so the server applies its defaults.
type GetParams struct {
	// Include names the relations whose related keys the row returns
	// (Row.Relations).
	Include []string
	// Fields names the members the row returns, the response field mask,
	// as ListParams.Fields names them for each item.
	Fields []string
	// Expand names the relations whose rows the answer returns beside the
	// row (Row.Expanded), as ListParams.Expand does for a page.
	Expand []string
	// ExpandFields is the field mask of each expanded relation's rows, by
	// relation, as ListParams.ExpandFields is.
	ExpandFields map[string][]string
}

// Values encodes p as query parameters, each member as ListParams.Values
// encodes it.
func (p GetParams) Values() url.Values {
	q := url.Values{}
	p.setOn(q)
	return q
}

// setOn sets p's members on q: what shapes each row a get or a list returns.
func (p GetParams) setOn(q url.Values) {
	setNonEmpty(q, paramInclude, strings.Join(p.Include, ","))
	setNonEmpty(q, paramFields, strings.Join(p.Fields, ","))
	setNonEmpty(q, paramExpand, strings.Join(p.Expand, ","))
	for relation, fields := range p.ExpandFields {
		setNonEmpty(q, expandFieldsParam(relation), strings.Join(fields, ","))
	}
}

// Row is a get's answer, as quarry's routes write it: the row's members,
// and beside them what the request's include and expand asked for of it,
// as a Page carries them for its items. T is the item, as a Page's is: the
// resource's row type, a narrower one for a field mask, or json.RawMessage
// to keep the row's members as sent.
type Row[T any] struct {
	// Item holds the row's members alone, not _relations, _truncated or
	// _expanded.
	Item T
	// Relations are the keys of the related rows of each relation the
	// request included or expanded, by relation, each key by its text.
	Relations map[string][]string
	// Truncated names the relations whose keys were cut at the server's
	// per-owner cap.
	Truncated []string
	// Expanded are the rows of each relation the request expanded, by
	// relation, then by the key text Relations names them by, each holding
	// the members of the relation's mask (GetParams.ExpandFields).
	// ExpandedRowsOf decodes them.
	Expanded map[string]map[string]json.RawMessage
	// ETag is the answer's ETag field, which its body does not carry: the
	// row's entity-tag, as a Go client reads it, "" from routes that tag no
	// rows. Sent back in If-Match, it writes the row only in the state it
	// was read in.
	ETag string
}

// The members a row's object carries beside its item's.
const (
	memberRelations = "_relations"
	memberTruncated = "_truncated"
	memberExpanded  = "_expanded"
)

// rowMembers are the members a row's object carries beside its item's.
type rowMembers struct {
	Relations map[string][]string                   `json:"_relations,omitempty"`
	Truncated []string                              `json:"_truncated,omitempty"`
	Expanded  map[string]map[string]json.RawMessage `json:"_expanded,omitempty"`
}

// UnmarshalJSON decodes data, one JSON object, into the row's own members
// and Item, which receives the object without them, its members in the
// order sent, a number an any receives as the digits sent (Unmarshal). It
// leaves ETag as it was, and a JSON null leaves r as it is.
func (r *Row[T]) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if string(trimmed) == "null" {
		return nil
	}
	object, own, err := splitRow(trimmed)
	if err != nil {
		return err
	}
	var item T
	err = Unmarshal(object, &item)
	if err != nil {
		return err
	}
	r.Item = item
	r.Relations = own.Relations
	r.Truncated = own.Truncated
	r.Expanded = own.Expanded
	return nil
}

// splitRow separates a row's object into the object of its item's members,
// in the order sent, and the row's own members.
func splitRow(data []byte) (json.RawMessage, rowMembers, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	open, err := dec.Token()
	if err != nil {
		return nil, rowMembers{}, err
	}
	if open != json.Delim('{') {
		err = fmt.Errorf("client: a row is a JSON object, not %.32q", data)
		return nil, rowMembers{}, err
	}
	object := []byte{'{'}
	var own rowMembers
	for dec.More() {
		var token json.Token
		token, err = dec.Token()
		if err != nil {
			return nil, rowMembers{}, err
		}
		name, _ := token.(string)
		var value json.RawMessage
		err = dec.Decode(&value)
		if err != nil {
			return nil, rowMembers{}, err
		}
		switch name {
		case memberRelations:
			err = json.Unmarshal(value, &own.Relations)
		case memberTruncated:
			err = json.Unmarshal(value, &own.Truncated)
		case memberExpanded:
			err = json.Unmarshal(value, &own.Expanded)
		default:
			object, err = appendMember(object, name, value)
		}
		if err != nil {
			err = fmt.Errorf("client: a row's %q: %w", name, err)
			return nil, rowMembers{}, err
		}
	}
	object = append(object, '}')
	return object, own, nil
}

// appendMember appends the member name with value to object, an object's
// JSON open after its last member.
func appendMember(object []byte, name string, value json.RawMessage) ([]byte, error) {
	key, err := json.Marshal(name)
	if err != nil {
		return nil, err
	}
	if len(object) > 1 {
		object = append(object, ',')
	}
	object = append(object, key...)
	object = append(object, ':')
	object = append(object, value...)
	return object, nil
}

// MarshalJSON writes Item's object followed by the row's own members, each
// only when not empty, as the server writes a get's answer. An Item that
// is no JSON object fails.
func (r Row[T]) MarshalJSON() ([]byte, error) {
	item, err := json.Marshal(r.Item)
	if err != nil {
		return nil, err
	}
	object := bytes.TrimSpace(item)
	isObject := len(object) >= 2 && object[0] == '{' && object[len(object)-1] == '}'
	if !isObject {
		err = fmt.Errorf("client: a row's item is %.32q, not a JSON object", object)
		return nil, err
	}
	own := rowMembers{Relations: r.Relations, Truncated: r.Truncated, Expanded: r.Expanded}
	members, err := json.Marshal(own)
	if err != nil {
		return nil, err
	}
	if string(members) == "{}" {
		return object, nil
	}
	inner := bytes.TrimSpace(object[1 : len(object)-1])
	out := make([]byte, 0, len(inner)+len(members)+2)
	out = append(out, '{')
	out = append(out, inner...)
	if len(inner) > 0 {
		out = append(out, ',')
	}
	out = append(out, members[1:]...)
	return out, nil
}
