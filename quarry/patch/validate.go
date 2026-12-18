package patch

import (
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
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

// newConstraintError is a constraint's failure with detail, the
// value-specific diagnostic, as its text.
func newConstraintError(constraint, limit, detail string) *ConstraintError {
	constraintError := &ConstraintError{Constraint: constraint, Limit: limit, detail: detail}
	return constraintError
}

func (e *ConstraintError) Error() string {
	if e.detail != "" {
		return e.detail
	}
	msg := e.Constraint + " constraint: " + e.Limit
	return msg
}

// The Details keys of E2119, a relation operation naming more values than
// its path's limit (PatchSchema.MaxRelationValues).
const (
	DetailValueCount = core.DetailCount
	DetailValueLimit = core.DetailLimit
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
	// below is the pointer, below the operation's path, of the member of
	// its value whose constraint the failure is of; empty for the value
	// itself.
	below string
}

// options are the options framing f: at, which places the operation, then
// f's cause and details.
func (f stepFailure) options(at ...core.ErrorOption) []core.ErrorOption {
	options := slices.Concat(at, []core.ErrorOption{core.WithCause(f.cause)}, f.details)
	return options
}

// valueChecker is what checks values against a schema's paths: the
// schema's relation value limit and the configuration's document depth
// (core.ParserConfig.MaxDocumentDepth), and, for an operation below a field,
// the member of the field's typed document it names (typedMemberAt).
type valueChecker struct {
	maxRelationValues int
	maxDocumentDepth  int
	member            *typedMember
}

// newValueChecker is the checker of schema's values under config, which
// Effective has filled in.
func newValueChecker(schema *PatchSchema, config *core.ParserConfig) valueChecker {
	checker := valueChecker{
		maxRelationValues: schema.MaxRelationValues,
		maxDocumentDepth:  config.MaxDocumentDepth,
	}
	return checker
}

// check is the check both wire formats run on one operation's value: the
// operation is allowed on the path, a clear is nullable, the value
// normalizes (a relation's keys once each, within the limit) with every
// string in it valid UTF-8 without U+0000 (core.CheckValueText), its
// validators pass, the members of a typed document it writes hold their
// constraint tags (memberViolations), and an array set whole holds the
// path's element counts. value is what the operation writes, at a path
// depth tokens deep. It returns the normalized value and the failures: the
// first of the first three checks, else every validator's, the members'
// and the count's, in order. The members a merge, or a whole write of a
// typed document or of a member of one (valueChecker.member), would leave
// as their document's type never writes them or without a value they need
// (memberError) come before those. The value beside failures that are all
// findings (stepFailure.finding) is the one the operation would write: an
// add's or a replace's of such a member as the member's type writes it.
//
// merge marks an RFC 7396 member: an object merges into the document rather
// than replacing it, and a null reports that the field is not nullable
// before that its remove is not allowed. operation is the write the value
// serves: a create's null clears nothing stored, so it needs no remove.
//
// Clearing a field's stored value needs remove by every spelling: a
// remove, a merge member's null, and a replace or an add of null at the
// field itself. A patch clears no field it requires (clearsRequired).
func (c valueChecker) check(ps *PathSchema, op PatchOp, value any, depth int, merge bool, operation writeOperation) (any, []stepFailure) {
	notAllowed := []stepFailure{{code: ECodeOpNotAllowed}}
	required := []stepFailure{{code: ECodeOpNotAllowed, cause: errRequiredOnPatch}}
	if merge {
		err := checkNullability(ps, op, value, depth)
		if err != nil {
			stepFailures := invalidValue(err)
			return nil, stepFailures
		}
		if !ps.AllowsOp(op) {
			return nil, notAllowed
		}
		if operation == operationPatch && clearsRequired(ps, op, value, depth) {
			return nil, required
		}
	} else {
		if !ps.AllowsOp(op) {
			return nil, notAllowed
		}
		err := checkNullability(ps, op, value, depth)
		if err != nil {
			stepFailures := invalidValue(err)
			return nil, stepFailures
		}
		clears := operation != operationCreate && clearsStored(ps, op, value, depth)
		if clears && !ps.AllowsOp(PatchOpRemove) {
			clearing := []stepFailure{{code: ECodeOpNotAllowed, cause: errClearNeedsRemove}}
			return nil, clearing
		}
		if operation == operationPatch && clearsRequired(ps, op, value, depth) {
			return nil, required
		}
	}
	checkValue, cCheckValue := c.checkValue(ps, op, value, depth, merge, operation)
	return checkValue, cCheckValue
}

// errClearNeedsRemove is why a replace or an add of null at a field is
// refused where the field's operations allow no remove.
var errClearNeedsRemove = errors.New("a null clears the field, which its operations allow no remove of")

// errRequiredOnPatch is why a patch may not clear a field its required tag
// names patch on.
var errRequiredOnPatch = errors.New("the field is required on patch, so a patch can neither remove it nor set it to null")

// clearsRequired reports whether op, depth path tokens deep with value,
// clears ps, a field a patch requires (PathSchema.Required): a remove of a
// column's field, or a null a replace or an add writes at the field
// itself, a merge's included. A relation's remove names memberships to
// end, which leaves the field.
func clearsRequired(ps *PathSchema, op PatchOp, value any, depth int) bool {
	if depth != 1 || !ps.Required.Has(core.WritePatch) {
		return false
	}
	if op == PatchOpRemove {
		column := ps.Relation == nil
		return column
	}
	clears := clearsField(op, value)
	return clears
}

// appendedElement is the check an array_append of the native array ps
// holds its value to, whatever operations ps allows: value normalizes as
// the array's element and ps's validators pass. An append clears nothing
// and sets no element count, so this is check past the permission.
func (c valueChecker) appendedElement(ps *PathSchema, value any) (any, []stepFailure) {
	checkValue, cCheckValue := c.checkValue(ps, PatchOpArrayAppend, value, 1, false, operationPatch)
	return checkValue, cCheckValue
}

// invalidValue is the failure of a value err refuses: E2077.
func invalidValue(err error) []stepFailure {
	failures := []stepFailure{{code: ECodePatchValueInvalid, cause: err}}
	return failures
}

// checkValue is check once the operation is allowed and its clear nullable.
func (c valueChecker) checkValue(ps *PathSchema, op PatchOp, value any, depth int, merge bool, operation writeOperation) (any, []stepFailure) {
	var failures []stepFailure
	relation := ps.Relation != nil
	if relation {
		var refused *stepFailure
		value, refused = relationValue(op, value)
		if refused != nil {
			stepFailures := []stepFailure{*refused}
			return nil, stepFailures
		}
	}
	switch {
	case op == PatchOpRemove && !relation:
		if c.member != nil {
			removal := c.member.removal()
			if removal != nil {
				failures = invalidValue(removal)
			}
		}
		failures = append(failures, validate(ps, nil)...)
	case opTakesValue(op) || relation && op == PatchOpRemove:
		// A relation's remove names members, normalized like the other
		// membership verbs'.
		var (
			normalized any
			members    []*memberError
			err        error
		)
		if merge {
			normalized, members, err = normalizeMergeValue(ps, op, value)
		} else {
			value, members, err = c.writtenMember(op, value)
			if err == nil {
				var resolved []*memberError
				normalized, resolved, err = normalizeOpValue(ps, op, value, depth, operation)
				members = append(members, resolved...)
			}
		}
		for _, member := range members {
			failures = append(failures, invalidValue(member)...)
		}
		if err == nil {
			err = core.CheckValueText(normalized)
		}
		if err != nil {
			failures = append(failures, invalidValue(err)...)
			return nil, failures
		}
		if relation {
			var tooMany *stepFailure
			normalized, tooMany = c.relationValues(normalized)
			if tooMany != nil {
				stepFailures := []stepFailure{*tooMany}
				return nil, stepFailures
			}
		} else {
			tooDeep := c.documentDepth(ps, op, normalized, depth)
			if tooDeep != nil {
				failures = append(failures, *tooDeep)
				return nil, failures
			}
		}
		checked := normalized
		if op == PatchOpTest {
			// A test keeps the document it compares; validators judge the
			// value as a replace normalizes it, which writes nothing.
			checked, err = normalizeValue(ps, PatchOpReplace, value, depth)
			if err != nil {
				stepFailures := invalidValue(err)
				return nil, stepFailures
			}
		}
		value = normalized
		failures = append(failures, validate(ps, checked)...)
		if op != PatchOpTest {
			failures = append(failures, c.memberViolations(ps, normalized, depth)...)
		}
	}
	err := checkItems(ps, op, value, depth)
	if err != nil {
		failures = append(failures, splitFailures(err)...)
	}
	return value, failures
}

// writtenMember is value as an add or a replace of c.member writes it
// (typedMember.written), with the members that leaves as its document's
// type never writes them or without a value they need; value itself for
// any other operation.
func (c valueChecker) writtenMember(op PatchOp, value any) (any, []*memberError, error) {
	writes := op == PatchOpAdd || op == PatchOpReplace
	if c.member == nil || !writes {
		return value, nil, nil
	}
	written, members, err := c.member.written(op, value)
	return written, members, err
}

// memberViolations are the member constraints value, the normalized value
// of an operation at a path depth tokens deep, breaks: of the typed
// document it writes whole or merges into at its field, or of the member
// of one it writes (typedMember.violations).
func (c valueChecker) memberViolations(ps *PathSchema, value any, depth int) []stepFailure {
	if depth == 1 {
		violations := memberViolations(ps, value)
		return violations
	}
	if c.member == nil {
		return nil
	}
	violations, err := c.member.violations(value)
	if err != nil {
		failures := invalidValue(err)
		return failures
	}
	return violations
}

// memberViolations are the member constraints value breaks, what a write
// sets the field ps to whole, or the object it merges into it, which holds
// the members the merge writes: each member it holds against its
// constraint tags, at any depth (documentRules.violations).
func memberViolations(ps *PathSchema, value any) []stepFailure {
	if ps.GoType == nil || ps.Relation != nil || value == nil {
		return nil
	}
	rules, err := rulesOf(ps.GoType)
	if err != nil {
		failures := invalidValue(err)
		return failures
	}
	if rules == nil || !rules.constrained {
		return nil
	}
	document, err := checkedDocument(value)
	if err != nil {
		failures := invalidValue(err)
		return failures
	}
	var failures []stepFailure
	rules.violations(document, nil, &failures)
	return failures
}

// documentDepth refuses, with E2074, a value whose path holds a document or
// an array where it would nest that field's document deeper than
// maxDocumentDepth, arrays and objects alike: SQLite's JSON functions read
// no document past their own depth, so a deeper one stored would fail every
// statement that reads the column through them. The value starts as many
// levels below its field as its path, a depth tokens deep, names members,
// and an appended element one level further down. A path of any other type
// holds a value its type keeps from nesting.
func (c valueChecker) documentDepth(ps *PathSchema, op PatchOp, value any, depth int) *stepFailure {
	nests := depth > 1 || documentType(ps.DataType) || ps.DataType == core.FieldTypeArray
	if !nests {
		return nil
	}
	below := depth - 1
	if op == PatchOpArrayAppend {
		below = depth
	}
	within, err := documentWithin(value, c.maxDocumentDepth-below)
	if err != nil {
		failure := &stepFailure{code: ECodePatchValueInvalid, cause: err}
		return failure
	}
	if within {
		return nil
	}
	cause := fmt.Errorf("%w: the field's document would nest deeper than %d levels", errDocumentTooDeep, c.maxDocumentDepth)
	failure := &stepFailure{code: ECodePathTooDeep, cause: cause}
	return failure
}

// errDocumentTooDeep is the cause of a value refused by MaxDocumentDepth.
var errDocumentTooDeep = errors.New("document nested past MaxDocumentDepth")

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
		refuse := &stepFailure{code: ECodeRelationValueInvalid, cause: fmt.Errorf(format, args...)}
		return refuse
	}
	if value == nil {
		if op == PatchOpReplace {
			return []any{}, nil
		}
		failure := refuse("%s names the keys it changes; it needs at least one", op)
		return nil, failure
	}
	items, ok := core.AnySlice(value)
	if !ok {
		return value, nil // not a list: normalization refuses it (E2077)
	}
	if len(items) == 0 && op != PatchOpReplace {
		failure := refuse("%s names the keys it changes; it needs at least one", op)
		return nil, failure
	}
	for i, item := range items {
		nilPointer := normalizeNilPointer(item)
		if nilPointer == nil {
			failure := refuse("element %d is null; a key is never null", i)
			return nil, failure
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
		matched := id != nil && reflect.TypeOf(id).Comparable()
		if matched {
			_, repeated := seen[id]
			if repeated {
				continue
			}
			seen[id] = struct{}{}
		}
		unique = append(unique, v)
	}
	if c.maxRelationValues > 0 && len(unique) > c.maxRelationValues {
		failure := &stepFailure{
			code:    ECodeRelationPatchTooLarge,
			cause:   fmt.Errorf("%d values exceed the maximum %d", len(unique), c.maxRelationValues),
			details: []core.ErrorOption{core.WithDetail(DetailValueCount, len(unique)), core.WithDetail(DetailValueLimit, c.maxRelationValues)},
		}
		return nil, failure
	}
	return unique, nil
}

// validate runs the path's validators on value.
func validate(ps *PathSchema, value any) []stepFailure {
	var failures []stepFailure
	for _, validator := range ps.Validators {
		err := validator(value)
		if err != nil {
			failures = append(failures, splitFailures(err)...)
		}
	}
	return failures
}

// splitFailures keeps each invalid value its own failure, even when a
// validator checked several array elements or several declared constraints
// and joined them.
func splitFailures(cause error) []stepFailure {
	joined, ok := cause.(interface{ Unwrap() []error })
	if ok {
		var failures []stepFailure
		for _, child := range joined.Unwrap() {
			failures = append(failures, splitFailures(child)...)
		}
		return failures
	}
	failures := []stepFailure{{code: ECodePatchValueInvalid, cause: cause}}
	return failures
}
