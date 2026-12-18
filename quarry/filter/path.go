package filter

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/decimals"
	"github.com/ashtonian/pkg/quarry/internal/dialect"
)

// JSONStorage is how a document column holds its JSON. Documents are jsonb
// on PostgreSQL unless declared otherwise; SQLite always holds JSON text.
type JSONStorage string

const (
	StorageJSONB JSONStorage = core.StorageJSONB
	StorageJSON  JSONStorage = core.StorageJSON
	StorageText  JSONStorage = core.StorageText
)

// JSONPath locates a typed member inside a document column: a scalar, or
// an array of scalars (FieldTypeArray with Elem). A FieldSchema with a Path
// filters, sorts and facets on the member; its value expression comes from
// Dialect.PathExpr.
type JSONPath struct {
	// Table, Column and Expr are the document column, read as a
	// FieldSchema reads its column: Column of Table, quoted by the
	// dialect, unless Expr is set.
	Table  string
	Column string
	Expr   string
	// Segments are the member names from the column down.
	Segments []string
	Storage  JSONStorage

	// element makes the path read one array element: alias is a row of the
	// dialect's element table (Dialect.elementRows) and Segments is empty.
	// The builder makes such paths for `$some` / `$none` conditions and
	// facets on scalar arrays; no schema declares one. columnElement marks
	// an array column's element, which SQLite holds as JSON text too: it
	// reads as the column's value (ColumnValue), not as a document member,
	// so a number element has no member bound (decimals.Number).
	element       bool
	columnElement bool
	alias         string
}

// document is the SQL that reads the path's document: its column, or the
// element row's alias.
func (p *JSONPath) document(d dialect.Dialect) string {
	if p.element {
		return p.alias
	}
	document := columnSQL(d, p.Table, p.Column, p.Expr)
	return document
}

// pathMemberChars are the characters a path member is made of.
const pathMemberChars = `[A-Za-z0-9_-]`

var pathSegment = regexp.MustCompile(`^` + pathMemberChars + `{1,` + strconv.Itoa(MaxPathMemberLen) + `}$`)

// pathTypes are the member types a path may declare, and the scalars a
// `storage:"scalar:<type>"` struct may be held as.
var pathTypes = map[core.FieldType]bool{
	core.FieldTypeString: true, core.FieldTypeInt: true, core.FieldTypeFloat: true, core.FieldTypeDecimal: true,
	core.FieldTypeBool: true, core.FieldTypeTimestamp: true, core.FieldTypeUUID: true,
}

// pathTypeNames lists pathTypes for errors.
const pathTypeNames = "string, int, float, decimal, bool, timestamp or uuid"

// validate checks a declared path of type t, elem being an array member's
// element type.
func (p *JSONPath) validate(t, elem core.FieldType, maxDepth int) error {
	if p.Column == "" && p.Expr == "" {
		err := fmt.Errorf("path has no document column")
		return err
	}
	if len(p.Segments) == 0 {
		err := fmt.Errorf("path has no members")
		return err
	}
	if maxDepth > 0 && len(p.Segments) > maxDepth {
		err := fmt.Errorf("path %s is %d members deep, above the maximum %d", strings.Join(p.Segments, "."), len(p.Segments), maxDepth)
		return err
	}
	for _, s := range p.Segments {
		if !pathSegment.MatchString(s) {
			err := fmt.Errorf("path member %q is not an identifier: 1 to %d of %s", s, MaxPathMemberLen, pathMemberChars)
			return err
		}
	}
	switch p.Storage {
	case StorageJSONB, StorageJSON, StorageText:
	default:
		err := fmt.Errorf("unknown JSON storage %q", p.Storage)
		return err
	}
	if t == core.FieldTypeArray {
		if !pathTypes[elem] {
			err := fmt.Errorf("path %s is an array of %s; an array member holds %s elements", strings.Join(p.Segments, "."), elem, pathTypeNames)
			return err
		}
		return nil
	}
	if !pathTypes[t] {
		err := fmt.Errorf("path %s has type %s; paths hold %s members, or arrays of them", strings.Join(p.Segments, "."), t, pathTypeNames)
		return err
	}
	return nil
}

// timestampShape is a UTC RFC 3339 instant with up to nine fractional
// digits — what encoding/json writes for a UTC time.Time.
var timestampShape = regexp.MustCompile(`^([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(\.([0-9]{1,9}))?Z$`)

var uuidShape = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// PathValue is the reference evaluator of a path: the member doc holds at
// f.Path, typed as the filter compares it, or present false when the member
// is absent — missing, JSON null, another JSON kind, or behind a non-object.
// SQL dialects render the same rule; a memory backend evaluates paths with
// it. doc is the column's value: a Document, read as it was decoded, or
// JSON text, json.RawMessage, a decoded document or any Go value that
// encodes to one, read on every call as DecodeDocument reads its text.
//
// Strings come back as string, booleans as bool, timestamps as their
// canonical text and UUIDs lower-cased. An int or float member is a number
// member: a JSON number of at most core.MaxDecimalDigits digits in plain
// notation, which comes back as a json.Number of its canonical decimal text
// (core.DecimalText), the exact value PostgreSQL compares the member as
// (::numeric), and compares exactly, as a decimal (Evaluate); a JSON number
// beyond the bound is absent on every backend. A decimal member is a number
// member, or a string of at most core.MaxDecimalDigits characters in plain
// decimal notation, and comes back as its canonical text.
//
// An array member (FieldTypeArray) comes back as []any of its elements of
// type f.Elem, each read as a member of that type is; elements of another
// kind are left out. It is absent when no element is left: a JSON array
// with no element of the type has no value, as a search engine's `exists`
// reads one.
//
// An element path (a field of FieldSchema.Elements) reads one element of a
// JSON array document, not a column's document, and is an error here:
// ElementRow reads it on one decoded element, where a string element is a
// JSON string rather than JSON text.
func PathValue(doc any, f *FieldSchema) (any, bool, error) {
	if f.Path == nil {
		err := fmt.Errorf("field %s is not a JSON path", f.ExternalName)
		return nil, false, err
	}
	if isElementPath(f) {
		err := fmt.Errorf("field %s is an element path: read it on an element with ElementRow", f.ExternalName)
		return nil, false, err
	}
	d, err := readDocument(doc)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return nil, false, err
	}
	v, present, err := d.pathValue(f.Path.Segments, f.DataType, f.Elem)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return nil, false, err
	}
	return v, present, nil
}

// readDocument is doc, a document column's value in any form PathValue
// takes, as a Document: nil for SQL NULL.
func readDocument(doc any) (*Document, error) {
	var data []byte
	switch d := doc.(type) {
	case nil:
		return nil, nil
	case Document:
		document := &d
		return document, nil
	case *Document:
		return d, nil
	case string:
		read, err := DecodeDocumentString(d)
		if err != nil {
			return nil, err
		}
		document := &read
		return document, nil
	case []byte:
		data = d
	case json.RawMessage:
		data = d
	default:
		b, err := json.Marshal(d)
		if err != nil {
			err = fmt.Errorf("encode document: %w", err)
			return nil, err
		}
		data = b
	}
	read, err := DecodeDocument(data)
	if err != nil {
		return nil, err
	}
	document := &read
	return document, nil
}

// pathValue is the member at segs, of type t (elem an array's element
// type), as PathValue reads it.
func (d *Document) pathValue(segs []string, t, elem core.FieldType) (any, bool, error) {
	i, ok := d.path(segs)
	if !ok {
		return nil, false, nil
	}
	if t == core.FieldTypeArray {
		arrayValue, dArrayValue, err := d.arrayValue(i, elem)
		return arrayValue, dArrayValue, err
	}
	m, present, err := readPathScalar(d.scalarAt(i), t)
	if err != nil || !present {
		return nil, false, err
	}
	member := boxedMember(m, t)
	return member, true, nil
}

// arrayValue is entry i's elements of type elem, as arrayMember reads a
// decoded array's.
func (d *Document) arrayValue(i uint32, elem core.FieldType) (any, bool, error) {
	n, _ := d.entry(i)
	if n.kind != nodeArray {
		return nil, false, nil
	}
	var out []any
	for e := n.at; e < n.at+n.n; e++ {
		m, present, err := readPathScalar(d.scalarAt(e), elem)
		if err != nil {
			return nil, false, err
		}
		if present {
			out = append(out, boxedMember(m, elem))
		}
	}
	ok := len(out) > 0
	return out, ok, nil
}

// decodedPathValue is the member of a document already decoded to generic
// JSON (decodeJSON's form, or encoding/json's without UseNumber) at segs,
// of type t (elem an array's element type).
func decodedPathValue(root any, segs []string, t, elem core.FieldType) (any, bool, error) {
	v, ok := memberAt(root, segs)
	if !ok {
		return nil, false, nil
	}
	if t == core.FieldTypeArray {
		member, matched, err := arrayMember(v, elem)
		return member, matched, err
	}
	member, matched, err := pathMember(v, t)
	return member, matched, err
}

// memberAt is the JSON value at segs below root, a decoded document; ok is
// false when a segment is missing or crosses a non-object.
func memberAt(root any, segs []string) (any, bool) {
	v := root
	for _, seg := range segs {
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		v, ok = obj[seg]
		if !ok {
			return nil, false
		}
	}
	return v, true
}

// arrayMember is a JSON array's elements of type elem, absent when it has
// none. An array whose every element is already its value (pathMember) is
// returned as it is, shared with its document, since a filter reads it on
// every row and copying it would allocate there.
func arrayMember(v any, elem core.FieldType) (any, bool, error) {
	items, ok := v.([]any)
	if !ok {
		return nil, false, nil
	}
	// out stays nil while every element so far is held as it is.
	var out []any
	for i, item := range items {
		e, present, err := pathMember(item, elem)
		if err != nil {
			return nil, false, err
		}
		if out == nil && present && e == item {
			continue
		}
		if out == nil {
			out = make([]any, i, len(items))
			copy(out, items[:i])
		}
		if present {
			out = append(out, e)
		}
	}
	if out == nil {
		matched := len(items) > 0 // v holds items; boxing them again would allocate
		return v, matched, nil
	}
	matched := len(out) > 0
	return out, matched, nil
}

// decodedDocument is doc, a document column's value in any form PathValue
// takes, decoded to generic JSON (decodeJSON): a Document decoded on
// demand, which a reader on a hot path never asks for.
func decodedDocument(doc any) (any, error) {
	d, held := asDocument(doc)
	if held {
		document, err := d.decoded(d.top())
		return document, err
	}
	var text string
	switch d := doc.(type) {
	case nil:
		return nil, nil
	case string:
		text = d
	case []byte:
		text = string(d)
	case json.RawMessage:
		text = string(d)
	default:
		b, err := json.Marshal(d)
		if err != nil {
			err = fmt.Errorf("encode document: %w", err)
			return nil, err
		}
		text = string(b)
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, nil
	}
	document, err := decodeJSON(text)
	return document, err
}

// scalarKind is a JSON scalar's kind as a path reads it.
type scalarKind uint8

const (
	scalarOther scalarKind = iota
	scalarString
	scalarNumber
	scalarBool
)

// jsonScalar is a document member as a path's type reads it: a string's
// text, a number member's canonical decimal text (decimals.Number), a
// boolean. A number beyond a decimal's digits, an object, an array and null
// are scalarOther, no member of any path type.
type jsonScalar struct {
	kind scalarKind
	text string
	b    bool
}

// scalarOf is v, a member of a decoded document, as a jsonScalar.
func scalarOf(v any) jsonScalar {
	var s jsonScalar
	switch x := v.(type) {
	case string:
		s.kind, s.text = scalarString, x
	case bool:
		s.kind, s.b = scalarBool, x
	default:
		if !core.IsNumber(v) {
			break
		}
		text, ok := decimals.Number(v)
		if ok {
			s.kind, s.text = scalarNumber, text
		}
	}
	return s
}

// scalarAt is entry i as a jsonScalar.
func (d *Document) scalarAt(i uint32) jsonScalar {
	var s jsonScalar
	n, ok := d.entry(i)
	if !ok {
		return s
	}
	switch n.kind {
	case nodeString:
		s.kind, s.text = scalarString, d.str(n)
	case nodeTrue, nodeFalse:
		s.kind, s.b = scalarBool, n.kind == nodeTrue
	case nodeNumber:
		if n.flags&numberDecimal != 0 {
			s.kind, s.text = scalarNumber, d.str(n)
		}
	}
	return s
}

// boxedMember is m, a member read as a path of type t reads it
// (readPathScalar), as Row's domain holds it: a number member as its
// canonical decimal text, a json.Number; a boolean; any other as its text.
func boxedMember(m core.Scalar, t core.FieldType) any {
	switch t {
	case core.FieldTypeBool:
		ok := m.Bool()
		return ok
	case core.FieldTypeInt, core.FieldTypeFloat:
		member := json.Number(m.Text())
		return member
	}
	member := m.Text()
	return member
}

// readPathScalar is s read as a path of type t reads it, as the Scalar it
// compares as (core.CompareScalars) in its member type (memberType): a
// number member's canonical decimal text as a decimal, the text of a
// string, a UUID (lower-case) or a timestamp (core.TimestampLayout), a
// boolean. present is false when s holds no value of t.
func readPathScalar(s jsonScalar, t core.FieldType) (m core.Scalar, present bool, err error) {
	switch t {
	case core.FieldTypeString:
		m = core.TextScalar(s.text)
		present = s.kind == scalarString
		return m, present, nil
	case core.FieldTypeInt, core.FieldTypeFloat:
		m = core.DecimalScalar(s.text)
		present = s.kind == scalarNumber
		return m, present, nil
	case core.FieldTypeDecimal:
		switch s.kind {
		case scalarNumber:
			m = core.DecimalScalar(s.text)
			return m, true, nil
		case scalarString:
			text, ok := decimals.StringMember(s.text)
			m = core.DecimalScalar(text)
			return m, ok, nil
		}
		return core.Scalar{}, false, nil
	case core.FieldTypeBool:
		m = core.BoolScalar(s.b)
		present = s.kind == scalarBool
		return m, present, nil
	case core.FieldTypeTimestamp:
		if s.kind != scalarString {
			return core.Scalar{}, false, nil
		}
		text, ok := canonicalTimestamp(s.text)
		m = core.TextScalar(text)
		return m, ok, nil
	case core.FieldTypeUUID:
		if s.kind != scalarString {
			return core.Scalar{}, false, nil
		}
		text := asciiLower(s.text)
		m = core.TextScalar(text)
		present = uuidShape.MatchString(text)
		return m, present, nil
	}
	err = fmt.Errorf("path type %s is not supported", t)
	return core.Scalar{}, false, err
}

// pathMember is document member v read as a path of type t, in the domain
// Row describes, and false when it holds no value of t. A member already in
// its canonical form is returned as the value it is, since a filter reads it
// on every row and boxing it again would allocate there.
func pathMember(v any, t core.FieldType) (any, bool, error) {
	m, present, err := readPathScalar(scalarOf(v), t)
	if err != nil || !present {
		return nil, false, err
	}
	switch t {
	case core.FieldTypeBool:
		ok := m.Bool()
		return ok, true, nil
	case core.FieldTypeInt, core.FieldTypeFloat:
		value := heldAs[json.Number](v, m.Text())
		return value, true, nil
	}
	value := heldAs[string](v, m.Text())
	return value, true, nil
}

// heldAs is v itself when it already holds text as a T, and text as a T
// otherwise.
func heldAs[T ~string](v any, text string) any {
	held, ok := v.(T)
	if ok && string(held) == text {
		return v
	}
	t := T(text)
	return t
}

// memberType is the type a member read as a path of type t reads it
// (pathMember) compares and keys in: a number member as a decimal, exactly,
// as PostgreSQL compares it (::numeric); any other in t.
func memberType(t core.FieldType) core.TypeInfo {
	if t == core.FieldTypeInt || t == core.FieldTypeFloat {
		t = core.FieldTypeDecimal
	}
	info := core.TypeInfo{Type: t}
	return info
}

// canonicalTimestamp pads s, a UTC RFC 3339 member's text, to nine
// fractional digits — core.TimestampLayout — so instants compare as text;
// another shape is absent. Text with nine fractional digits already is
// returned as it is.
func canonicalTimestamp(s string) (string, bool) {
	const canonicalWidth = len("2006-01-02T15:04:05.000000000Z")
	if len(s) == canonicalWidth && timestampShape.MatchString(s) {
		return s, true
	}
	m := timestampShape.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	text := m[1] + "." + (m[3] + "000000000")[:9] + "Z"
	return text, true
}

// asciiLower folds ASCII letters only, as SQLite's lower() does.
func asciiLower(s string) string {
	if !strings.ContainsFunc(s, isASCIIUpper) {
		return s
	}
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	lower := string(b)
	return lower
}

func isASCIIUpper(r rune) bool {
	ok := 'A' <= r && r <= 'Z'
	return ok
}
