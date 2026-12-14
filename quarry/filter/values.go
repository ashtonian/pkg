package filter

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ashtonian/pkg/quarry/core"
)

// fromWire reads a request's operand for field under op in the field's wire
// form (FieldSchema.Wire): a comparison's value, or each member of a set.
// Policy constraints and resolved memberships carry Go values and skip it.
func fromWire(field *FieldSchema, op FilterOperator, value any) (any, error) {
	if field.Wire == "" {
		return value, nil
	}
	switch op {
	case OpEq, OpNe, OpGt, OpGte, OpLt, OpLte:
		member, err := wireMember(field, value)
		return member, err
	case OpIn, OpNin:
		items, ok := core.AnySlice(value)
		if !ok {
			return value, nil // normalizeValue refuses a set that is no array
		}
		out := make([]any, len(items))
		for i, item := range items {
			v, err := wireMember(field, item)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	}
	return value, nil
}

func wireMember(field *FieldSchema, value any) (any, error) {
	v, err := core.FromWire(field.Wire, field.DataType, value)
	if err != nil {
		err = valueMismatch(field, err)
		return nil, err
	}
	return v, nil
}

// normalizeValue validates value for field under op and returns the
// canonical form the AST carries: exact int64/uint64 for
// integers, finite float64 for floats, canonical text for decimals, UUIDs
// and timestamps (relative tokens resolved), generic documents for JSON fields,
// typed geo values for geo operators. SQL builders and in-memory evaluators
// consume this value as-is — nothing downstream re-interprets raw decoder
// output. Every string in it, a document's member names included, is valid
// UTF-8 without U+0000 (core.CheckValueText).
func (p *FilterParser) normalizeValue(field *FieldSchema, op FilterOperator, value any) (any, error) {
	v, err := p.normalizeOperand(field, op, value)
	if err != nil {
		return nil, err
	}
	err = core.CheckValueText(v)
	if err != nil {
		err = valueMismatch(field, err)
		return nil, err
	}
	return v, nil
}

func (p *FilterParser) normalizeOperand(field *FieldSchema, op FilterOperator, value any) (any, error) {
	switch {
	case op == OpHasKey:
		operand, err := p.normalizeText(field, value, textKey)
		return operand, err
	case core.IsDocument(field.DataType):
		operand, err := p.normalizeDocument(field, value)
		return operand, err
	case field.DataType == core.FieldTypeArray:
		operand, err := p.normalizeElements(field, value)
		return operand, err
	case op == OpContains:
		operand, err := p.normalizeText(field, value, textSubstring)
		return operand, err
	case op == OpLike || op == OpILike:
		operand, err := p.normalizeText(field, value, textPattern)
		return operand, err
	case op == OpIn || op == OpNin:
		arr, ok := core.AnySlice(value)
		if !ok {
			err := fieldError(ECodeInvalidArray, field.ExternalName, fmt.Sprintf("$%s requires an array value", op))
			return nil, err
		}
		if len(arr) > p.config.MaxArraySize {
			err := core.NewError(ECodeArrayTooLarge, fmt.Sprintf("array size %d exceeds maximum %d", len(arr), p.config.MaxArraySize),
				core.WithField(field.ExternalName))
			return nil, err
		}
		out := make([]any, len(arr))
		for i, item := range arr {
			v, err := p.normalizeMember(field, item)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	case isGeoOp(op):
		operand, err := parseGeoValue(field, op, value)
		return operand, err
	}
	operand, err := p.normalizeMember(field, value)
	return operand, err
}

// textOperand is what a text operand is matched as.
type textOperand int

const (
	// textKey is a `$has_key` member name.
	textKey textOperand = iota
	// textSubstring is a string's `$contains` substring.
	textSubstring
	// textPattern is a `$like` / `$ilike` pattern.
	textPattern
)

// normalizeText returns a `$has_key` name, a `$contains` substring or a
// `$like` / `$ilike` pattern, the last two held to MaxPatternLength. Enum
// and custom validators do not apply: the value is a fragment, not a field
// value.
func (p *FilterParser) normalizeText(field *FieldSchema, value any, kind textOperand) (any, error) {
	stored, _, err := core.StoredValue(value)
	var v any
	if err == nil {
		v, err = core.NormalizeScalar(core.FieldTypeString, reflect.Invalid, stored)
	}
	s, _ := v.(string) // FieldTypeString normalizes to a string
	if err == nil && kind != textKey {
		err = checkPatternLength(s, p.config)
	}
	if err == nil && kind == textPattern {
		err = checkLike(s)
	}
	if err != nil {
		err = valueMismatch(field, err)
		return nil, err
	}
	return v, nil
}

// checkPatternLength refuses text longer than config's MaxPatternLength
// characters (core.ParserConfig says why).
func checkPatternLength(text string, config *core.ParserConfig) error {
	limit := config.Effective().MaxPatternLength
	length := utf8.RuneCountInString(text)
	if length <= limit {
		return nil
	}
	err := fmt.Errorf("text of %d characters exceeds maximum %d", length, limit)
	return err
}

// normalizeDocument returns a JSON field's `$eq` / `$ne` / `$contains`
// value as a generic document, bounded like the filter itself: nesting by
// MaxDepth, values by MaxArraySize. Null is not a document comparison —
// `$null` tests for a missing value.
func (p *FilterParser) normalizeDocument(field *FieldSchema, value any) (any, error) {
	if value == nil {
		err := fieldError(ECodeValueTypeMismatch, field.ExternalName, "null is not a comparable document; use $null")
		return nil, err
	}
	err := portableNumbers(value)
	if err != nil {
		err = valueMismatch(field, err)
		return nil, err
	}
	doc, err := core.NormalizeJSON(value)
	if err != nil {
		err = valueMismatch(field, err)
		return nil, err
	}
	err = portableNumbers(doc)
	if err != nil {
		err = valueMismatch(field, err)
		return nil, err
	}
	depth, nodes := jsonShape(doc)
	if depth > p.config.MaxDepth {
		err = fieldError(ECodeDepthExceeded, field.ExternalName, fmt.Sprintf("document depth %d exceeds maximum %d", depth, p.config.MaxDepth))
		return nil, err
	}
	if nodes > p.config.MaxArraySize {
		err = fieldError(ECodeArrayTooLarge, field.ExternalName, fmt.Sprintf("document has %d values, maximum %d", nodes, p.config.MaxArraySize))
		return nil, err
	}
	return doc, nil
}

// normalizeElements returns an array field's `$contains` value as the
// elements every match must hold, each normalized to the element type. A
// lone scalar means a one-element set.
func (p *FilterParser) normalizeElements(field *FieldSchema, value any) (any, error) {
	arr, ok := core.AnySlice(value)
	if !ok {
		arr = []any{value}
	}
	if len(arr) > p.config.MaxArraySize {
		err := core.NewError(ECodeArrayTooLarge, fmt.Sprintf("array size %d exceeds maximum %d", len(arr), p.config.MaxArraySize),
			core.WithField(field.ExternalName))
		return nil, err
	}
	// Enum values constrain elements; Validate judges a whole field value.
	elem := &FieldSchema{ExternalName: field.ExternalName, DataType: field.Elem, NumberKind: field.NumberKind, EnumValues: field.EnumValues}
	out := make([]any, len(arr))
	for i, item := range arr {
		v, err := p.normalizeMember(elem, item)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	// SQLite stores arrays as JSON text and compares their elements as JSON
	// numbers, so elements share the document domain.
	err := portableNumbers(out)
	if err != nil {
		err = valueMismatch(field, err)
		return nil, err
	}
	return out, nil
}

// portableNumbers rejects JSON numbers backends would compare differently
// an integer above math.MaxInt64 (SQLite reads it as a
// rounded REAL) or a decimal literal a float64 does not hold exactly (see
// core.PortableDecimal). Rejecting the predicate keeps one answer on every
// backend instead of silently rounding it on some.
func portableNumbers(v any) error {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			err := portableNumbers(e)
			if err != nil {
				err = fmt.Errorf("%s: %w", k, err)
				return err
			}
		}
	case []any:
		for i, e := range x {
			err := portableNumbers(e)
			if err != nil {
				err = fmt.Errorf("[%d]: %w", i, err)
				return err
			}
		}
	case uint64:
		if x > math.MaxInt64 {
			err := fmt.Errorf("%d is outside the portable JSON integer range (int64)", x)
			return err
		}
	case json.Number:
		s := string(x)
		if !strings.ContainsAny(s, ".eE") {
			_, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				err = fmt.Errorf("%s is outside the portable JSON integer range (int64)", s)
				return err
			}
			return nil
		}
		if !core.PortableDecimal(s) {
			err := fmt.Errorf("%s has more precision than a float64 holds; send its shortest float64 form", s)
			return err
		}
	}
	return nil
}

// normalizeMember runs one scalar through type normalization, the enum
// allowlist and the field's custom validator, in that order.
func (p *FilterParser) normalizeMember(field *FieldSchema, value any) (any, error) {
	v, err := p.normalizeScalar(field, value)
	if err != nil {
		code := ECodeValueTypeMismatch
		if field.DataType == core.FieldTypeUUID {
			code = ECodeInvalidUUID
		}
		err = fieldError(code, field.ExternalName, err.Error(), core.WithCause(err))
		return nil, err
	}
	if len(field.EnumValues) > 0 {
		err = validateEnum(field.EnumValues, v)
		if err != nil {
			err = fieldError(ECodeInvalidEnumValue, field.ExternalName, err.Error())
			return nil, err
		}
	}
	if field.Validate != nil {
		err = field.Validate(v)
		if err != nil {
			err = valueMismatch(field, err)
			return nil, err
		}
	}
	return v, nil
}

// normalizeScalar converts one value to the canonical Go type for
// field.DataType via core.NormalizeScalar, after reading it as the
// database holds it (core.StoredValue): a policy's or a caller's Go value
// may be a driver.Valuer, which stands for the value it writes, and a
// decoded request value is its own. Timestamps additionally accept
// relative tokens (`now-7d`), resolved against the parser clock; a
// token-shaped value that cannot resolve is an error, never a literal passed
// through to SQL.
func (p *FilterParser) normalizeScalar(field *FieldSchema, value any) (any, error) {
	value, _, err := core.StoredValue(value)
	if err != nil {
		return nil, err
	}
	if field.DataType == core.FieldTypeTimestamp {
		s, ok := value.(string)
		if ok {
			resolved, isToken, err := ResolveRelativeTime(s, p.now())
			if err != nil {
				return nil, err
			}
			if isToken {
				scalar := core.FormatTimestamp(resolved)
				return scalar, nil
			}
			_, err = time.Parse(time.RFC3339Nano, s)
			if err != nil {
				err = fmt.Errorf("invalid timestamp %q, expected RFC 3339 or a relative token such as now-7d", s)
				return nil, err
			}
		}
	}
	scalar, normalizeScalarErr := core.NormalizeScalar(field.DataType, field.NumberKind, value)
	return scalar, normalizeScalarErr
}

func validateEnum(allowed []string, value any) error {
	s, ok := value.(string)
	if !ok {
		return nil
	}
	if core.EnumAllows(allowed, s) {
		return nil
	}
	err := fmt.Errorf("value '%s' not in allowed values %v", s, allowed)
	return err
}
