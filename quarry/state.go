package quarry

import (
	"encoding/binary"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/canonical"
)

// Operations are the verbs the resource serves a client (Operations), in
// the order its schema document lists them.
func (a *resourceAPI) Operations() []Operation {
	r := a.core
	ops := slices.Clone(r.writes.operations)
	return ops
}

// ListBodyLimit is the most bytes ParseListBody reads of a list body
// (core.ParserConfig.ListBodyLimit); a longer one is E2063.
func (a *resourceAPI) ListBodyLimit() int {
	r := a.core
	limit := r.cfg.ListBodyLimit()
	return limit
}

// WriteBodyLimit is the most bytes a create, replace or patch body is read
// to (core.ParserConfig.PatchBodyLimit); a longer one is E2063. A binding
// that reads a body whole before quarry does, to transcode it from another
// encoding, bounds its read by these.
func (a *resourceAPI) WriteBodyLimit() int {
	r := a.core
	limit := r.cfg.PatchBodyLimit()
	return limit
}

// WritableRelations are the names of the many-to-many relations a patch
// changes the memberships of (Writable), sorted.
func (a *resourceAPI) WritableRelations() []string {
	r := a.core
	var names []string
	for key, path := range r.patchSchema.Paths() {
		rel := path.Relation
		if rel == nil || rel.Kind != core.ManyToMany {
			continue
		}
		names = append(names, strings.TrimPrefix(key, "/"))
	}
	slices.Sort(names)
	return names
}

// KeyTexts are key's column texts, one per key column in key order: each
// value's canonical text (core.CanonicalText) once key is normalized as
// ByKey's is, the text ParseKey reads back as the same key. An item URL
// carries them, a path segment each. A key its columns cannot hold is
// ErrKeyInvalid.
func (a *resourceAPI) KeyTexts(key Key) ([]string, error) {
	r := a.core
	kc := r.keyColumns()
	normalized, err := kc.normalize(key)
	if err != nil {
		err = fmt.Errorf("quarry: %s: key texts: %w", r.table, err)
		return nil, err
	}
	texts := make([]string, len(normalized))
	for i, v := range normalized {
		texts[i], err = core.CanonicalText(kc.types[i], v)
		if err != nil {
			err = fmt.Errorf("quarry: %s: key column %s: %w: %w", r.table, kc.names[i], ErrKeyInvalid, err)
			return nil, err
		}
	}
	return texts, nil
}

// ColumnValue is item's value of column: its field's value as a write
// binds it. A column the resource does not hold is an error.
func (r *Resource[T]) ColumnValue(item T, column string) (any, error) {
	v, err := r.core.columnValue(reflect.ValueOf(item), column)
	return v, err
}

// StateOption configures AppendState.
type StateOption func(*stateConfig)

type stateConfig struct {
	omitServer bool
}

// OmitServerFields leaves the columns of fields tagged quarry:"server" out
// of AppendState, for a tag that a change confined to them must not move
// (rowtag.ExcludeServerFields).
func OmitServerFields() StateOption {
	omit := func(c *stateConfig) { c.omitServer = true }
	return omit
}

// AppendState appends item's state to dst: each column a get answers (the
// columns the resource reads whose field encodes as a JSON member), in
// column order, as its name and its stored text, the text two values have
// in common exactly when the column holds them equal (a timestamp's
// instant, a number's value, a document whatever its member order and
// spacing; Replace compares values so). Two rows a database holds alike
// append the same bytes on every provider, so a digest of them names the
// row's state (quarry/exchange/rowtag). Each part is length-prefixed, so
// no two states append the same bytes. OmitServerFields leaves out the
// columns of fields tagged quarry:"server". The encoding may change in any
// release.
func (r *Resource[T]) AppendState(dst []byte, item T, opts ...StateOption) ([]byte, error) {
	var cfg stateConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	state, err := r.core.appendState(dst, reflect.ValueOf(item), cfg)
	return state, err
}

// appendState is AppendState of item, a T.
func (r *resourceCore) appendState(dst []byte, rv reflect.Value, cfg stateConfig) ([]byte, error) {
	codec := r.cfg.GetCodec()
	for _, column := range r.stateColumns(cfg.omitServer) {
		v, err := r.columnValue(rv, column)
		if err != nil {
			return nil, err
		}
		data, err := codec.Encode(v)
		if err != nil {
			err = fmt.Errorf("quarry: %s: column %s: %w", r.table, column, err)
			return nil, err
		}
		text, err := storedText(r.columnTypeInfo(column), data)
		if err != nil {
			err = fmt.Errorf("quarry: %s: column %s: %w", r.table, column, err)
			return nil, err
		}
		dst = appendPart(dst, column)
		dst = appendPart(dst, text)
	}
	return dst, nil
}

// stateColumns are the columns AppendState writes: those the resource
// reads whose field encodes as a JSON member, in column order, without the
// columns of quarry:"server" fields when omitServer is set.
func (r *declaration) stateColumns(omitServer bool) []string {
	visible := make(map[string]bool, len(r.maskable))
	for _, f := range r.maskable {
		if f.member != "" && f.column != "" {
			visible[f.column] = true
		}
	}
	columns := make([]string, 0, len(r.read))
	for _, column := range r.read {
		if !visible[column] {
			continue
		}
		tags := r.columnFields[column].Tags()
		if omitServer && tags.Quarry.Server {
			continue
		}
		columns = append(columns, column)
	}
	return columns
}

// appendPart appends s to dst after its length.
func appendPart(dst []byte, s string) []byte {
	dst = binary.AppendUvarint(dst, uint64(len(s)))
	dst = append(dst, s...)
	return dst
}

// storedText is the text data, a value's JSON, has as a column of type t
// holds it: the canonical text of its column's kind (canonical.KindOf), so
// a timestamp at the same instant or a UUID in either case has one text;
// an integer or float column's number by its value, whatever its
// spelling; and otherwise, or for data its kind cannot read, the JSON
// document's canonical text (canonical.Document: whatever the spacing and
// member order, a number by its value and scale). Each form carries its
// own prefix, so no text of one form is another's. Data that is no JSON is
// an error.
func storedText(t core.TypeInfo, data []byte) (string, error) {
	doc, err := canonical.Text(canonical.Document, data)
	if err != nil {
		return "", err
	}
	docText := "d:" + doc
	kind, typed := canonical.KindOf(t)
	if !typed {
		number, ok := numberValueText(t.Type, data)
		if ok {
			numberText := "n:" + number
			return numberText, nil
		}
		return docText, nil
	}
	if kind == canonical.Document {
		return docText, nil
	}
	var value any = data
	if !kind.IsArray() {
		scalar, ok := jsonScalar(data)
		if !ok {
			return docText, nil
		}
		value = scalar
	}
	text, err := canonical.Text(kind, value)
	if err != nil {
		return docText, nil
	}
	valueText := "v:" + text
	return valueText, nil
}

// numberValueText is the value of data, a JSON number or a string that
// spells one (`json:",string"`), of an integer or float column of type t:
// an integer's exact value (5, 5.0 and 50e-1 alike), a float's as a
// float64 holds it, -0 as 0. False for any other type or data.
func numberValueText(t core.FieldType, data []byte) (string, bool) {
	if t != core.FieldTypeInt && t != core.FieldTypeFloat {
		return "", false
	}
	text, ok := numberText(data)
	if !ok {
		return "", false
	}
	if t == core.FieldTypeFloat {
		f, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return "", false
		}
		if f == 0 {
			f = 0
		}
		floatText := strconv.FormatFloat(f, 'g', -1, 64)
		return floatText, true
	}
	rat, ok := new(big.Rat).SetString(text)
	if !ok {
		return "", false
	}
	ratText := rat.RatString()
	return ratText, true
}
