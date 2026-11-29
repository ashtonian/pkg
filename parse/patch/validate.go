package patch

import (
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/parse/core"
)

// errNoSchema refuses a parse with no schema to validate against.
var errNoSchema = errors.New("patch: no schema to parse against")

// Validator judges a path's normalized value; nil passes. A declared
// constraint's failure is a *ConstraintError.
type Validator func(value any) error

// ConstraintError identifies a declared constraint and its schema limit: the
// cause of each E2077 an enum, bound or element count refuses. Enum limits
// are the comma-separated allowlist; bounds keep the schema's text.
type ConstraintError struct {
	// Constraint is the tag that declares it: core.ConstraintEnum, …
	Constraint string
	Limit      string
	detail     string
}

// NewConstraintError is a constraint's failure with detail, the
// value-specific diagnostic, as its text.
func NewConstraintError(constraint, limit, detail string) *ConstraintError {
	return &ConstraintError{Constraint: constraint, Limit: limit, detail: detail}
}

func (e *ConstraintError) Error() string {
	if e.detail != "" {
		return e.detail
	}
	return e.Constraint + " constraint: " + e.Limit
}

// The Details keys of E2119, a relation operation naming more values than
// its path's limit (PatchSchema.MaxRelationValues).
const (
	DetailValueCount = "count"
	DetailValueLimit = "limit"
)

// DetailFailureCount is the Details key, on the first error of an
// operation refused for more than maxOperationFailures reasons, of how many
// there were: the parsers report the first maxOperationFailures.
const DetailFailureCount = "failures"

// maxOperationFailures bounds the failures reported for one operation. An
// array can fail once per element, and a body under the size limit holds
// thousands of them, each a retained error joined into the text a handler
// logs.
const maxOperationFailures = 10

// stepFailure is why a valueChecker refuses an operation, before the parser
// that asked frames it with the operation's path and, for JSON Patch, its
// index: ECodeOpNotAllowed, or another code with its cause and details.
type stepFailure struct {
	code    core.Code
	cause   error
	details []core.ErrorOption // core.WithDetail entries
}

// options are the options framing f: at, which places the operation, then
// f's cause and details.
func (f stepFailure) options(at ...core.ErrorOption) []core.ErrorOption {
	return slices.Concat(at, []core.ErrorOption{core.WithCause(f.cause)}, f.details)
}

// valueChecker is what checks values against a schema's paths: the codec
// values decode with and the schema's relation value limit.
type valueChecker struct {
	codec             core.Codec
	maxRelationValues int
}

func newValueChecker(schema *PatchSchema, codec core.Codec) valueChecker {
	return valueChecker{codec: codec, maxRelationValues: schema.MaxRelationValues}
}

// check is the check both wire formats run on one operation's value: the
// operation is allowed on the path, a clear is nullable, the value
// normalizes (a relation's keys once each, within the limit) with every
// string in it valid UTF-8 without U+0000 (core.CheckValueText), its
// validators pass, and an array set whole holds the path's element counts. value is
// what the operation writes, at a path depth tokens deep. It returns the normalized value, or the failures: the first of the
// first three checks, else every validator's and the count's, in order.
//
// merge marks an RFC 7396 member: an object merges into the document rather
// than replacing it, and a null reports that the field is not nullable
// before that its remove is not allowed.
func (c valueChecker) check(ps *PathSchema, op PatchOp, value any, depth int, merge bool) (any, []stepFailure) {
	notAllowed := []stepFailure{{code: ECodeOpNotAllowed}}
	if merge {
		if err := checkNullability(ps, op, value, depth); err != nil {
			return nil, invalidValue(err)
		}
		if !ps.AllowsOp(op) {
			return nil, notAllowed
		}
	} else {
		if !ps.AllowsOp(op) {
			return nil, notAllowed
		}
		if err := checkNullability(ps, op, value, depth); err != nil {
			return nil, invalidValue(err)
		}
	}
	return c.checkValue(ps, op, value, depth, merge)
}

// appendedElement is the check an array_append of the native array ps
// holds its value to, whatever operations ps allows: value normalizes as
// the array's element and ps's validators pass. An append clears nothing
// and sets no element count, so this is check past the permission.
func (c valueChecker) appendedElement(ps *PathSchema, value any) (any, []stepFailure) {
	return c.checkValue(ps, PatchOpArrayAppend, value, 1, false)
}

// invalidValue is the failure of a value err refuses: E2077.
func invalidValue(err error) []stepFailure {
	failures := []stepFailure{{code: ECodePatchValueInvalid, cause: err}}
	return failures
}

// checkValue is check once the operation is allowed and its clear nullable.
func (c valueChecker) checkValue(ps *PathSchema, op PatchOp, value any, depth int, merge bool) (any, []stepFailure) {
	var failures []stepFailure
	relation := ps.Relation != nil
	if relation {
		var refused *stepFailure
		if value, refused = relationValue(op, value); refused != nil {
			return nil, []stepFailure{*refused}
		}
	}
	switch {
	case op == PatchOpRemove && !relation:
		failures = validate(ps, nil)
	case opTakesValue(op) || relation && op == PatchOpRemove:
		// A relation's remove names members, normalized like the other
		// membership verbs'.
		var (
			normalized any
			err        error
		)
		if merge {
			normalized, err = normalizeMergeValue(ps, op, value, c.codec)
		} else {
			normalized, err = normalizeOpValue(ps, op, value, depth, c.codec)
		}
		if err == nil {
			err = core.CheckValueText(normalized)
		}
		if err != nil {
			return nil, invalidValue(err)
		}
		if relation {
			var tooMany *stepFailure
			if normalized, tooMany = c.relationValues(normalized); tooMany != nil {
				return nil, []stepFailure{*tooMany}
			}
		}
		checked := normalized
		if op == PatchOpTest {
			// A test keeps the document it compares; validators judge the
			// value as a replace normalizes it.
			if checked, err = normalizeOpValue(ps, PatchOpReplace, value, depth, c.codec); err != nil {
				return nil, invalidValue(err)
			}
		}
		value = normalized
		failures = validate(ps, checked)
	}
	if err := checkItems(ps, op, value, depth); err != nil {
		failures = append(failures, splitFailures(err)...)
	}
	if len(failures) > 0 {
		return nil, boundFailures(failures)
	}
	return value, nil
}

// boundFailures keeps an operation's first maxOperationFailures failures,
// the first carrying how many there were (DetailFailureCount).
func boundFailures(failures []stepFailure) []stepFailure {
	if len(failures) <= maxOperationFailures {
		return failures
	}
	kept := slices.Clone(failures[:maxOperationFailures])
	kept[0].details = append(slices.Clone(kept[0].details), core.WithDetail(DetailFailureCount, len(failures)))
	return kept
}

// relationValue decides a relation operation's value as it parses, so that
// nothing the parser accepts is refused later for its shape: the value is a
// list of keys, none null. A replace with null is the clear, the same
// operation as [] (RFC 7396 reads null as removing the member, and the
// member is the membership); an add or remove names at least one key.
func relationValue(op PatchOp, value any) (any, *stepFailure) {
	refuse := func(format string, args ...any) *stepFailure {
		return &stepFailure{code: ECodeRelationValueInvalid, cause: fmt.Errorf(format, args...)}
	}
	if value == nil {
		if op == PatchOpReplace {
			return []any{}, nil
		}
		return nil, refuse("%s names the keys it changes; it needs at least one", op)
	}
	items, ok := core.AnySlice(value)
	if !ok {
		return value, nil // not a list: normalization refuses it (E2077)
	}
	if len(items) == 0 && op != PatchOpReplace {
		return nil, refuse("%s names the keys it changes; it needs at least one", op)
	}
	for i, item := range items {
		if normalizeNilPointer(item) == nil {
			return nil, refuse("element %d is null; a key is never null", i)
		}
	}
	return value, nil
}

// relationValues are a relation operation's keys once each, in the order
// first named, refused with E2119 beyond the limit: every key is a pair
// written per owner, so the count bounds the statements' rows.
func (c valueChecker) relationValues(value any) (any, *stepFailure) {
	items, ok := value.([]any)
	if !ok {
		return value, nil
	}
	seen := make(map[any]struct{}, len(items))
	unique := make([]any, 0, len(items))
	for _, v := range items {
		id := v
		key, ok := v.(core.Key)
		if ok {
			// A normalized key of several columns repeats when its text does.
			id = core.KeyText(key)
		}
		if id != nil && reflect.TypeOf(id).Comparable() {
			_, repeated := seen[id]
			if repeated {
				continue
			}
			seen[id] = struct{}{}
		}
		unique = append(unique, v)
	}
	if c.maxRelationValues > 0 && len(unique) > c.maxRelationValues {
		return nil, &stepFailure{
			code:    ECodeRelationPatchTooLarge,
			cause:   fmt.Errorf("%d values exceed the maximum %d", len(unique), c.maxRelationValues),
			details: []core.ErrorOption{core.WithDetail(DetailValueCount, len(unique)), core.WithDetail(DetailValueLimit, c.maxRelationValues)},
		}
	}
	return unique, nil
}

// validate runs the path's validators on value.
func validate(ps *PathSchema, value any) []stepFailure {
	var failures []stepFailure
	for _, validator := range ps.Validators {
		if err := validator(value); err != nil {
			failures = append(failures, splitFailures(err)...)
		}
	}
	return failures
}

// splitFailures keeps each invalid value its own failure, even when a
// validator checked several array elements or several declared constraints
// and joined them.
func splitFailures(cause error) []stepFailure {
	if joined, ok := cause.(interface{ Unwrap() []error }); ok {
		var failures []stepFailure
		for _, child := range joined.Unwrap() {
			failures = append(failures, splitFailures(child)...)
		}
		return failures
	}
	return []stepFailure{{code: ECodePatchValueInvalid, cause: cause}}
}
