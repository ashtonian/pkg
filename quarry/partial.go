package quarry

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"slices"

	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/jsonmask"
)

// Partial is an item of a page read under a field mask (ListPartial). Item
// holds the row as its selected columns hold it, and the item carries the
// fields the mask names: Has reports them, and it encodes as Item narrowed
// to their JSON members (MarshalJSONTo), the bytes quarryhttp.MaskPage
// writes for the same item. A field the mask leaves out is absent, never a zero value
// the row does not hold: its column is not selected, so Item holds the
// field's zero value, which the item does not carry. Item also holds the
// key and the sort's columns, which the page reads its cursors and
// includes from whatever the mask names; the item carries them only when
// the mask names them. A field with no column (a relation's keys) is
// carried when the mask names it, for the service to fill. A Partial read
// without a mask carries every field.
type Partial[T any] struct {
	Item T
	mask *fieldMask
}

// fieldMask is a list's field mask, which every item of its page shares.
type fieldMask struct {
	// fields are the mask's names, as the request gave them.
	fields []string
	names  map[string]bool
	// members encodes an item as the JSON members the fields encode as
	// (ListRequest.FieldMembers).
	members *jsonmask.Mask
}

// newFieldMask is the mask of fields, which encode as members.
func newFieldMask(fields, members []string) *fieldMask {
	m := &fieldMask{fields: fields, names: make(map[string]bool, len(fields)), members: jsonmask.New(members)}
	for _, name := range fields {
		m.names[name] = true
	}
	return m
}

// Has reports whether the item carries field, a name of the field mask's
// vocabulary (the field-name tag's): one the mask names, or any field when
// the page was read without a mask.
func (p Partial[T]) Has(field string) bool {
	ok := p.mask == nil || p.mask.names[field]
	return ok
}

// Fields are the fields the item carries, as the field mask named them;
// nil for an item read without a mask, which carries every field.
func (p Partial[T]) Fields() []string {
	if p.mask == nil {
		return nil
	}
	fields := slices.Clone(p.mask.fields)
	return fields
}

// MarshalJSONTo writes Item to enc as enc's options encode it, through its
// own methods and its members' encoders, keeping the members of that
// object the fields the item carries encode as, in the order and with the
// bytes the encoder wrote them. An item read without a mask is Item's
// encoding whole, written straight to enc. Under a mask, an Item that does
// not encode as a JSON object is an error. encoding/json's Marshal and
// Encoder call it for each item of a page, which they reach by address,
// so an unmasked page costs what the List page's encoding does; an item
// they reach by value encodes through MarshalJSON.
func (p *Partial[T]) MarshalJSONTo(enc *jsontext.Encoder) error {
	if p.mask == nil {
		err := jsonv2.MarshalEncode(enc, &p.Item)
		return err
	}
	masked, err := p.mask.members.Append(nil, &p.Item, enc.Options())
	if err != nil {
		return err
	}
	err = enc.WriteValue(masked)
	return err
}

// MarshalJSON is the item as encoding/json encodes it (MarshalJSONTo),
// for an item reached by value and an encoder that calls only
// json.Marshaler.
func (p Partial[T]) MarshalJSON() ([]byte, error) {
	data, err := jsonv2.Marshal(&p, json.DefaultOptionsV1())
	return data, err
}

// maskColumns are the columns a page under the mask fields reads, in the
// order the resource reads them: each field's column, the key's and the
// keyset's, whose values the page's cursors and includes read from its
// items. Nil when that is every column the resource reads.
func (r *resourceCore) maskColumns(fields []string, keyset filter.CursorPlan) []string {
	needed := make(map[string]bool, len(fields)+len(r.pk)+len(keyset.Keys))
	for _, name := range fields {
		column := r.maskable[name].column
		if column != "" {
			needed[column] = true
		}
	}
	for _, column := range r.pk {
		needed[column] = true
	}
	for _, k := range keyset.Keys {
		needed[k.Column] = true
	}
	columns := make([]string, 0, len(needed))
	for _, column := range r.read {
		if needed[column] {
			columns = append(columns, column)
		}
	}
	if len(columns) == len(r.read) {
		return nil
	}
	return columns
}

// partialPage is page with each item carrying the fields of mask, every
// field when mask is nil.
func partialPage[T any](page *filter.Page[T], mask *fieldMask) *filter.Page[Partial[T]] {
	items := partialItems(page.Items, mask)
	partial := &filter.Page[Partial[T]]{
		Items:     items,
		PageInfo:  page.PageInfo,
		Relations: page.Relations,
		Truncated: page.Truncated,
		Expanded:  page.Expanded,
		Facets:    page.Facets,
	}
	return partial
}

// partialItems are items, each carrying the fields of mask, every field
// when mask is nil.
func partialItems[T any](items []T, mask *fieldMask) []Partial[T] {
	partial := make([]Partial[T], len(items))
	for i, item := range items {
		partial[i] = Partial[T]{Item: item, mask: mask}
	}
	return partial
}
