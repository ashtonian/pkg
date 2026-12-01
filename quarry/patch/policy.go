package patch

import (
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
)

// PolicySubject described the actor making a request, for a policy's
// validators.
//
// Deprecated: quarry reads no subject. A PatchValidator closes over the
// application's own identity of the caller instead (ValidateWith, or
// quarry.WithPatchValidators for one request's).
type PolicySubject struct {
	ID          string
	TenantID    string
	TenantPath  string
	Roles       []string
	Groups      []string
	Permissions []string
	Attributes  map[string]any
}

// PatchPolicyConstraints restricts the paths a patch may write and the
// values it may write there. Build one with NewPatchPolicyConstraints, which
// checks every pattern and compiles every value pattern, so a bad pattern is
// a startup error and never a request's. It is immutable and safe for
// concurrent use.
type PatchPolicyConstraints struct {
	forbidden []pathPattern
	// constraints are the value rules by key; patterns are their keys,
	// most specific first.
	constraints map[string]*valueRule
	patterns    []pathPattern
	validators  []PatchValidator
}

// ValueConstraint restricts the values written at a path. AllowedValues and
// DeniedValues compare as the path's scalar type orders it
// (core.CompareCanonical) — numbers by value, a UUID in any spelling, a
// timestamp at its instant, an interval by value as PostgreSQL compares
// it, so denying P1M denies P30D and PT720H, and allowing P1M allows them —
// and as JSON at a document path or one no schema types (core.JSONEqual,
// numbers by value). DeniedValues also denies a timestamp PostgreSQL holds
// as a listed one, in the same microsecond (core.MicrosecondTimestamp),
// since a TIMESTAMPTZ column would hold the write as the denied value.
// Pattern is a regular expression a string must match; Min and Max bound a
// number.
type ValueConstraint struct {
	AllowedValues []any
	DeniedValues  []any
	Pattern       string
	Min           *float64
	Max           *float64
}

// valueRule is a ValueConstraint with its pattern compiled.
type valueRule struct {
	ValueConstraint
	pattern *regexp.Regexp
}

// PatchValidator judges one operation of a patch: a non-nil error refuses
// the patch with E2077 naming the operation, the error its cause. A
// validator that depends on who is asking closes over the application's
// own identity of the caller, so it is built for the request
// (quarry.WithPatchValidators) or, when it holds for every request, given
// to the policy (ValidateWith).
type PatchValidator func(op *PatchOperation) error

// PolicyOption configures NewPatchPolicyConstraints.
type PolicyOption func(*policyConfig)

type policyConfig struct {
	forbidden   []string
	constraints []keyedConstraint
	validators  []PatchValidator
}

type keyedConstraint struct {
	pattern    string
	constraint ValueConstraint
}

// ForbidPaths forbids writing the paths the patterns match. A pattern is a
// JSON Pointer whose tokens are each a literal, * (exactly one token) or **
// (zero or more): "/tenant_id", "/internal/**".
func ForbidPaths(patterns ...string) PolicyOption {
	forbidPaths := func(c *policyConfig) { c.forbidden = append(c.forbidden, patterns...) }
	return forbidPaths
}

// ConstrainValues restricts the values written at the paths pattern matches.
// A path is judged by its own key, else by the most specific pattern that
// matches it.
func ConstrainValues(pattern string, constraint ValueConstraint) PolicyOption {
	constrainValues := func(c *policyConfig) {
		c.constraints = append(c.constraints, keyedConstraint{pattern, constraint})
	}
	return constrainValues
}

// ValidateWith adds validators each operation must pass, in order, after
// the policy's paths and values.
func ValidateWith(validators ...PatchValidator) PolicyOption {
	validateWith := func(c *policyConfig) { c.validators = append(c.validators, validators...) }
	return validateWith
}

// NewPatchPolicyConstraints builds a policy, refusing a pattern whose token
// holds * among other characters ("/internal_*", which would otherwise match
// nothing), a value constraint given twice for one key, a value pattern that
// does not compile, and a nil validator.
func NewPatchPolicyConstraints(opts ...PolicyOption) (*PatchPolicyConstraints, error) {
	var cfg policyConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	pc := &PatchPolicyConstraints{constraints: make(map[string]*valueRule, len(cfg.constraints))}
	var errs []error
	for _, text := range cfg.forbidden {
		pattern, err := parsePattern(text)
		if err != nil {
			errs = append(errs, fmt.Errorf("forbidden path: %w", err))
			continue
		}
		pc.forbidden = append(pc.forbidden, pattern)
	}
	for _, kc := range cfg.constraints {
		pattern, err := parsePattern(kc.pattern)
		if err != nil {
			errs = append(errs, fmt.Errorf("value constraint: %w", err))
			continue
		}
		_, duplicate := pc.constraints[kc.pattern]
		if duplicate {
			errs = append(errs, fmt.Errorf("value constraint %q is given twice", kc.pattern))
			continue
		}
		rule := &valueRule{ValueConstraint: kc.constraint}
		if kc.constraint.Pattern != "" {
			rule.pattern, err = regexp.Compile(kc.constraint.Pattern)
			if err != nil {
				errs = append(errs, fmt.Errorf("value constraint %q: pattern %q: %w", kc.pattern, kc.constraint.Pattern, err))
				continue
			}
		}
		pc.constraints[kc.pattern] = rule
		pc.patterns = append(pc.patterns, pattern)
	}
	slices.SortFunc(pc.patterns, compareSpecificity)
	for i, v := range cfg.validators {
		if v == nil {
			errs = append(errs, fmt.Errorf("validator %d is nil", i))
		}
	}
	pc.validators = slices.Clone(cfg.validators)
	err := errors.Join(errs...)
	if err != nil {
		err = fmt.Errorf("patch policy: %w", err)
		return nil, err
	}
	return pc, nil
}

// ApplyPolicy judges a ParsedPatch against policy pc and validators, the
// request's own: each operation in order, by what it writes and reads, not
// by its envelope (a whole value writes every path below its own, a merge
// object the members it names, a remove null and a move its source),
// against pc's forbidden paths, its value constraints and its validators,
// then validators. A nil pc holds the patch to validators alone. On
// success pc is recorded on patch (AuditInfo). A patch no parser produced
// is ErrUnparsed, and a nil validator a server error, before any operation
// is judged.
func ApplyPolicy(patch *ParsedPatch, pc *PatchPolicyConstraints, validators ...PatchValidator) error {
	checkParsedErr := checkParsed(patch)
	if checkParsedErr != nil {
		return checkParsedErr
	}
	for i, v := range validators {
		if v == nil {
			err := fmt.Errorf("patch policy: request validator %d is nil", i)
			return err
		}
	}
	if pc == nil && len(validators) == 0 {
		return nil
	}
	j := policyJudge{pc: pc, schema: patch.schema}
	for i, op := range patch.Operations {
		err := j.holdOperation(op, i)
		if err != nil {
			return err
		}
		for _, v := range validators {
			err = runValidator(v, op, i)
			if err != nil {
				return err
			}
		}
	}
	patch.policy = pc
	return nil
}

// ApplyPatchPolicyConstraints is ApplyPolicy of pc alone.
//
// Deprecated: use ApplyPolicy, which takes a request's validators; quarry
// reads no subject.
func ApplyPatchPolicyConstraints(patch *ParsedPatch, pc *PatchPolicyConstraints, _ *PolicySubject) error {
	err := ApplyPolicy(patch, pc)
	return err
}

// runValidator is validator v's verdict on op, operation i of its patch.
func runValidator(v PatchValidator, op *PatchOperation, i int) error {
	err := v(op)
	if err == nil {
		return nil
	}
	refused := core.NewError(ECodePatchValueInvalid, fmt.Sprintf("policy validator failed for path '%s' at index %d: %v", op.Path, i, err),
		core.WithPath(op.Path), core.WithIndex(i), core.WithCause(err))
	return refused
}

// policyJudge applies one policy to one patch, reading the schema the patch
// was parsed against for which paths are arrays. A nil pc judges nothing.
type policyJudge struct {
	pc     *PatchPolicyConstraints
	schema *PatchSchema
}

// holdOperation holds op, operation index of its patch, to the policy:
// its forbidden paths, its value constraints, then its validators.
func (j policyJudge) holdOperation(op *PatchOperation, index int) error {
	if j.pc == nil {
		return nil
	}
	err := j.checkForbidden(op, index)
	if err != nil {
		return err
	}
	for _, w := range op.writes() {
		err = j.checkElementWrite(op, w, index)
		if err != nil {
			return err
		}
		err = j.checkValues(w, index)
		if err != nil {
			return err
		}
	}
	for _, v := range j.pc.validators {
		err = runValidator(v, op, index)
		if err != nil {
			return err
		}
	}
	return nil
}

// checkForbidden refuses an operation that writes or reads a forbidden path:
// one a pattern matches, or one below a path it writes or reads whole.
func (j policyJudge) checkForbidden(op *PatchOperation, index int) error {
	for _, w := range op.writes() {
		err := j.forbiddenWrite(op, w, index)
		if err != nil {
			return err
		}
	}
	for _, path := range op.reads() {
		err := j.forbidden(op, path, true, index)
		if err != nil {
			return err
		}
	}
	return nil
}

func (j policyJudge) forbiddenWrite(op *PatchOperation, w write, index int) error {
	err := j.forbidden(op, w.path, w.kind != writeMerge, index)
	if err != nil {
		return err
	}
	if w.kind == writeMerge {
		for _, member := range w.members() {
			err = j.forbiddenWrite(op, member, index)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// forbidden refuses path when a pattern matches it or, for a path written or
// read whole, a path below it.
func (j policyJudge) forbidden(op *PatchOperation, path string, whole bool, index int) error {
	tokens := pointerTokens(path)
	for _, p := range j.pc.forbidden {
		exact := p.matches(tokens)
		if !exact && !(whole && p.matchesBelow(tokens)) {
			continue
		}
		pattern := p.text
		var msg string
		switch {
		case path == op.From && exact:
			msg = fmt.Sprintf("%s source path '%s' is forbidden by policy at index %d", op.Op, path, index)
		case path == op.From:
			msg = fmt.Sprintf("%s source path '%s' covers '%s', which policy forbids, at index %d", op.Op, path, pattern, index)
		case exact:
			msg = fmt.Sprintf("path '%s' is forbidden by policy at index %d", path, index)
		default:
			msg = fmt.Sprintf("path '%s' covers '%s', which policy forbids, at index %d", path, pattern, index)
		}
		err := core.NewError(ECodePatchPolicyForbidden, msg, core.WithPath(path), core.WithIndex(index))
		return err
	}
	return nil
}

// checkValues holds what w writes to the value constraints: the one each
// written path selects judges the value there. Below a whole write an absent
// member reads as null; below a merge it is untouched.
func (j policyJudge) checkValues(w write, index int) error {
	switch w.kind {
	case writeCopy:
		// The value is read from the document when the patch applies, so no
		// constraint at or below the destination can judge it here: anything
		// could be staged in an unconstrained field and moved over this one.
		selectConstraint := j.selectConstraint(w.path)
		if selectConstraint != nil || j.constrainedBelow(w.path) {
			err := core.NewError(ECodePatchPolicyValue, fmt.Sprintf("path '%s' has value constraints; only add/replace are allowed (index %d)", w.path, index),
				core.WithPath(w.path), core.WithIndex(index))
			return err
		}
		return nil
	case writeMerge:
		selectConstraint := j.selectConstraint(w.path)
		if selectConstraint != nil {
			err := core.NewError(ECodePatchPolicyValue, fmt.Sprintf("path '%s' has value constraints, which a merge into it cannot be checked against; replace it whole (index %d)", w.path, index),
				core.WithPath(w.path), core.WithIndex(index))
			return err
		}
		for _, member := range w.members() {
			err := j.checkValues(member, index)
			if err != nil {
				return err
			}
		}
		return nil
	case writeElements:
		items, _ := w.value.([]any)
		err := j.judgeElements(w.path, items, w.schema, index)
		if err != nil {
			return err
		}
		// A new element's own path is the append token.
		for _, item := range items {
			err = j.checkWhole(w.path+"/-", item, nil, index)
			if err != nil {
				return err
			}
		}
		return nil
	}
	err := j.checkWhole(w.path, w.value, w.schema, index)
	return err
}

// checkWhole judges value written whole at path, and every path below it.
func (j policyJudge) checkWhole(path string, value any, schema *PathSchema, index int) error {
	err := j.judge(path, value, schema, index)
	if err != nil {
		return err
	}
	if len(j.pc.patterns) == 0 {
		return nil
	}
	checked := map[string]bool{}
	for _, member := range presentPaths(path, value) {
		checked[member.path] = true
		err = j.judge(member.path, member.value, nil, index)
		if err != nil {
			return err
		}
	}
	base := pointerTokens(path)
	for _, pattern := range j.pc.patterns {
		for _, absent := range absentPaths(pattern, base, value) {
			if checked[absent] {
				continue
			}
			checked[absent] = true
			err = j.judge(absent, nil, nil, index)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// judge holds value, written whole at path, to the constraint path selects.
// On an array path the constraint judges each element, as the path's
// validators do, whichever operation writes them: this is the one place
// that rule is read, so a whole array, a member of a document and an
// appended element are held to it alike. schema is path's schema when the
// caller has it; otherwise it is looked up.
func (j policyJudge) judge(path string, value any, schema *PathSchema, index int) error {
	vc := j.selectConstraint(path)
	if vc == nil {
		return nil
	}
	if schema == nil {
		schema = j.pathSchema(path)
	}
	if isArray(schema) {
		items, _ := core.AnySlice(value)
		err := j.judgeElements(path, items, schema, index)
		return err
	}
	err := vc.check(path, value, orderOf(schema), index)
	return err
}

// judgeElements holds items, elements written into the array at path, to the
// constraint path selects.
func (j policyJudge) judgeElements(path string, items []any, schema *PathSchema, index int) error {
	vc := j.selectConstraint(path)
	if vc == nil {
		return nil
	}
	order := orderOf(schema)
	for _, item := range items {
		err := vc.check(path, item, order, index)
		if err != nil {
			return err
		}
	}
	return nil
}

// checkElementWrite holds a write below an array path to the constraint on
// that array, which judges its elements whole: an element added or replaced
// (`/tags/-`, `/tags/0`) is judged as the element it is, and a removed one
// writes nothing. A write the parser cannot judge as an element — a move or
// copy into one, whose value is read as the patch applies, or a write inside
// an element — is refused, as a merge into a constrained path is.
func (j policyJudge) checkElementWrite(op *PatchOperation, w write, index int) error {
	tokens := pointerTokens(w.path)
	for n := len(tokens) - 1; n > 0; n-- {
		array := joinPointer(tokens[:n])
		schema := j.pathSchema(array)
		matched := !isArray(schema) || j.selectConstraint(array) == nil
		if matched {
			continue
		}
		if n < len(tokens)-1 || w.kind == writeCopy || w.kind == writeMerge {
			refused := core.NewError(ECodePatchPolicyValue, fmt.Sprintf("path '%s' is inside an element of '%s', whose value constraint judges each element whole; write the element with add or replace (index %d)", w.path, array, index),
				core.WithPath(w.path), core.WithIndex(index))
			return refused
		}
		if w.kind == writeClear && (op.Op == PatchOpRemove || op.Op == PatchOpMove) {
			continue // the element is removed, not written
		}
		err := j.judgeElements(array, []any{w.value}, schema, index)
		if err != nil {
			return err
		}
	}
	return nil
}

// pathSchema is the schema the patch's schema resolves path to, or nil.
func (j policyJudge) pathSchema(path string) *PathSchema {
	if j.schema == nil {
		return nil
	}
	ps, _ := j.schema.pathSet().resolve(path)
	return ps
}

func isArray(schema *PathSchema) bool {
	ok := schema != nil && schema.DataType == core.FieldTypeArray
	return ok
}

// selectConstraint is the constraint that judges path: its exact key, else
// the most specific pattern that matches it.
func (j policyJudge) selectConstraint(path string) *valueRule {
	rule, ok := j.pc.constraints[path]
	if ok {
		return rule
	}
	tokens := pointerTokens(path)
	for _, pattern := range j.pc.patterns {
		if pattern.matches(tokens) {
			selectConstraint := j.pc.constraints[pattern.text]
			return selectConstraint
		}
	}
	return nil
}

// constrainedBelow reports a value constraint that can match a path below path.
func (j policyJudge) constrainedBelow(path string) bool {
	tokens := pointerTokens(path)
	for _, pattern := range j.pc.patterns {
		if pattern.matchesBelow(tokens) {
			return true
		}
	}
	return false
}

// valueOrder is how a value constraint compares the values written at a
// path: as the scalar type the path holds — its schema's, an array path's
// element type — in that type's one order (core.CompareCanonical), so a
// UUID in any spelling, a timestamp in any zone and the intervals P1M and
// P30D are each one value, as the database compares them; and as JSON
// (core.JSONEqual, numbers by value) at a document path or one no schema
// types.
type valueOrder struct {
	info  core.TypeInfo
	typed bool
}

// orderOf is the order a constraint compares values written at a path of
// schema by.
func orderOf(schema *PathSchema) valueOrder {
	if schema == nil {
		return valueOrder{}
	}
	info := core.TypeInfo{Type: schema.DataType, NumberKind: core.NumericKind(schema.GoType)}
	if schema.DataType == core.FieldTypeArray {
		if schema.GoType == nil {
			return valueOrder{}
		}
		array := core.TypeOf(schema.GoType)
		info = core.TypeInfo{Type: array.Elem, NumberKind: array.NumberKind}
	}
	if !core.IsKeyType(info.Type) {
		return valueOrder{}
	}
	order := valueOrder{info: info, typed: true}
	return order
}

// equal reports whether a written value equals a constraint's listed
// value. A listed value the path's type cannot hold equals no value
// written there.
func (o valueOrder) equal(value, listed any) bool {
	if !o.typed {
		equal := core.JSONEqual(value, listed)
		return equal
	}
	c, err := core.CompareCanonical(o.info, value, listed)
	equal := err == nil && c == 0
	return equal
}

// denies reports whether a written value is a denied listed value: equal
// to it, or, at a timestamp path, held as it is at the microsecond, as a
// PostgreSQL column holds both.
func (o valueOrder) denies(value, listed any) bool {
	if o.equal(value, listed) {
		return true
	}
	if !o.typed || o.info.Type != core.FieldTypeTimestamp {
		return false
	}
	x, err := microsecond(o.info, value)
	if err != nil {
		return false
	}
	y, err := microsecond(o.info, listed)
	denies := err == nil && x == y
	return denies
}

// microsecond is a timestamp's canonical text at the microsecond, as
// PostgreSQL holds it.
func microsecond(info core.TypeInfo, v any) (string, error) {
	text, err := core.CanonicalText(info, v)
	if err != nil {
		return "", err
	}
	microsecondTimestamp, err := core.MicrosecondTimestamp(text)
	return microsecondTimestamp, err
}

// decimal reports a decimal path, whose values are canonical text.
func (o valueOrder) decimal() bool {
	decimal := o.typed && o.info.Type == core.FieldTypeDecimal
	return decimal
}

// compareBound orders a written value against a bound exactly: as the
// path's number type, a decimal path's text by value; as a number at a
// path of no number type. ok is false when value is no number.
func (o valueOrder) compareBound(value any, bound float64) (int, bool) {
	if o.numeric() {
		c, err := core.CompareCanonical(o.info, value, bound)
		ok := err == nil
		return c, ok
	}
	compareNumbers, numbers := core.CompareNumbers(value, bound)
	return compareNumbers, numbers
}

// numeric reports a path of a number type.
func (o valueOrder) numeric() bool {
	if !o.typed {
		return false
	}
	switch o.info.Type {
	case core.FieldTypeInt, core.FieldTypeFloat, core.FieldTypeDecimal:
		return true
	}
	return false
}

// check judges one value written at path. Null is judged by AllowedValues and
// DeniedValues; a pattern judges strings and the bounds numbers, and any
// other value at a path they constrain is refused rather than passed.
func (vc *valueRule) check(path string, value any, order valueOrder, index int) error {
	refuse := func(format string, args ...any) error {
		err := core.NewError(ECodePatchPolicyValue, fmt.Sprintf(format, args...), core.WithPath(path), core.WithIndex(index))
		return err
	}
	if len(vc.AllowedValues) > 0 && !valueInList(value, vc.AllowedValues, order.equal) {
		err := refuse("value for path '%s' is not in allowed values at index %d", path, index)
		return err
	}
	if len(vc.DeniedValues) > 0 && valueInList(value, vc.DeniedValues, order.denies) {
		err := refuse("value for path '%s' is denied by policy at index %d", path, index)
		return err
	}
	if value == nil {
		return nil
	}
	if vc.pattern != nil {
		s, ok := value.(string)
		if !ok {
			err := refuse("value for path '%s' is not a string, which pattern '%s' requires, at index %d", path, vc.Pattern, index)
			return err
		}
		if !vc.pattern.MatchString(s) {
			err := refuse("value for path '%s' does not match pattern '%s' at index %d", path, vc.Pattern, index)
			return err
		}
	}
	if vc.Min == nil && vc.Max == nil {
		return nil
	}
	if !core.IsNumber(value) && !order.decimal() {
		err := refuse("value for path '%s' is not a number, which its bounds require, at index %d", path, index)
		return err
	}
	if vc.Min != nil {
		c, ok := order.compareBound(value, *vc.Min)
		if !ok || c < 0 {
			err := refuse("value for path '%s' is below minimum %v at index %d", path, *vc.Min, index)
			return err
		}
	}
	if vc.Max != nil {
		c, ok := order.compareBound(value, *vc.Max)
		if !ok || c > 0 {
			err := refuse("value for path '%s' exceeds maximum %v at index %d", path, *vc.Max, index)
			return err
		}
	}
	return nil
}

// valueInList reports whether value matches a member of list, by the
// path's order (valueOrder.equal, or valueOrder.denies for a deny list):
// numbers by exact value, not Go type — a normalized int64 matches a
// policy's float64 or int literal, and a decimal path's value a listed
// number or decimal string of equal value — and a typed path's values as
// its type, so a listed UUID or timestamp matches in any spelling.
func valueInList(value any, list []any, matches func(value, listed any) bool) bool {
	for _, listed := range list {
		if matches(value, listed) {
			return true
		}
	}
	return false
}

// PatchPolicyFromWritableFields builds a policy forbidding every path of
// allPaths the writable set leaves out.
func PatchPolicyFromWritableFields(allPaths []string, writable map[string]bool) (*PatchPolicyConstraints, error) {
	var forbidden []string
	for _, p := range allPaths {
		if !writable[p] {
			forbidden = append(forbidden, p)
		}
	}
	patchPolicyFromWritableFields, err := NewPatchPolicyConstraints(ForbidPaths(forbidden...))
	return patchPolicyFromWritableFields, err
}
