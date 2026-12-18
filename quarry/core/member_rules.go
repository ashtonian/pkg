package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// The struct tags that declare a typed document member's default and the
// writes it is defaulted and required on (MemberRules), beside the
// constraint tags (ConstraintEnum, …).
const (
	TagDefault   = "default"
	TagDefaultOn = "default_on"
	TagRequired  = "required"
)

// WriteOperations is a set of the writes that set a typed document, or an
// object within one, whole, which a member's default and required tags
// are scoped to, one bit each.
type WriteOperations uint8

const (
	// WriteCreate is a create: a create body, a batch create,
	// ServerCreateMap and an upsert's insert.
	WriteCreate WriteOperations = 1 << iota
	// WriteReplace is a replace: a replace body, ServerReplace and an
	// upsert's update.
	WriteReplace
	// WritePatch is a patch where it writes an object whole: a merge into
	// a document the column does not hold, and a JSON Patch add or replace
	// of an object or of an element.
	WritePatch
)

// AllWriteOperations is every write: a default without default_on applies
// on all of them.
const AllWriteOperations = WriteCreate | WriteReplace | WritePatch

// writeOperationNames names each operation as the tags spell it, in the
// order Names lists them.
func writeOperationNames() []struct {
	op   WriteOperations
	name string
} {
	names := []struct {
		op   WriteOperations
		name string
	}{{WriteCreate, "create"}, {WriteReplace, "replace"}, {WritePatch, "patch"}}
	return names
}

// Has reports whether s holds every operation of op.
func (s WriteOperations) Has(op WriteOperations) bool {
	has := op != 0 && s&op == op
	return has
}

// Names are the operations s holds as the tags spell them: create, replace
// and patch, in that order.
func (s WriteOperations) Names() []string {
	var names []string
	for _, named := range writeOperationNames() {
		if s.Has(named.op) {
			names = append(names, named.name)
		}
	}
	return names
}

// String is s as a tag lists it: its Names, comma-separated.
func (s WriteOperations) String() string {
	text := strings.Join(s.Names(), ",")
	return text
}

// ParseWriteOperations reads a comma-separated list of operations, as the
// default_on and required tags take it: create, replace and patch, each at
// most once. An empty list, an empty entry and an unknown name are errors.
func ParseWriteOperations(text string) (WriteOperations, error) {
	var ops WriteOperations
	for part := range strings.SplitSeq(text, ",") {
		name := strings.TrimSpace(part)
		op, err := writeOperationNamed(name)
		if err != nil {
			return 0, err
		}
		if ops.Has(op) {
			err = fmt.Errorf("operation %q is listed twice", name)
			return 0, err
		}
		ops |= op
	}
	return ops, nil
}

// writeOperationNamed is the operation name spells.
func writeOperationNamed(name string) (WriteOperations, error) {
	if name == "" {
		err := errors.New("an operation is empty; list create, replace or patch")
		return 0, err
	}
	for _, named := range writeOperationNames() {
		if named.name == name {
			return named.op, nil
		}
	}
	err := fmt.Errorf("unknown operation %q; the operations are create, replace and patch", name)
	return 0, err
}

// MemberRules are what a typed document member's default, default_on and
// required tags declare (JSONFieldsOf reads them).
type MemberRules struct {
	// Default is the member's default as the document holds it, JSON text:
	// a string member's tag text as written, quoted, and any other's tag
	// text, which is JSON. Empty when the member has no default.
	Default string
	// DefaultOn are the operations the default applies on: every one
	// unless default_on lists some, none without a default.
	DefaultOn WriteOperations
	// Required are the operations whose whole writes must give the member a
	// value.
	Required WriteOperations
}

// readMemberRules reads the default, default_on and required tags of sf, a
// document member. default_on without default, an operation both defaulted
// and required, and a non-string member's default that is not JSON are
// errors; whether the default decodes into the member is the writer's to
// decide.
func readMemberRules(sf reflect.StructField) (MemberRules, error) {
	var rules MemberRules
	requiredText, required := sf.Tag.Lookup(TagRequired)
	if required {
		ops, err := ParseWriteOperations(requiredText)
		if err != nil {
			err = fmt.Errorf("%s:%q: %w", TagRequired, requiredText, err)
			return MemberRules{}, err
		}
		rules.Required = ops
	}
	defaultText, defaulted := sf.Tag.Lookup(TagDefault)
	onText, scoped := sf.Tag.Lookup(TagDefaultOn)
	if scoped && !defaulted {
		err := fmt.Errorf("%s:%q lists the operations of a default, but there is no %s tag", TagDefaultOn, onText, TagDefault)
		return MemberRules{}, err
	}
	if !defaulted {
		return rules, nil
	}
	rules.DefaultOn = AllWriteOperations
	if scoped {
		ops, err := ParseWriteOperations(onText)
		if err != nil {
			err = fmt.Errorf("%s:%q: %w", TagDefaultOn, onText, err)
			return MemberRules{}, err
		}
		rules.DefaultOn = ops
	}
	both := rules.DefaultOn & rules.Required
	if both != 0 {
		err := fmt.Errorf("the member is both required and defaulted on %s: a required member is always sent, so its default never applies", both)
		return MemberRules{}, err
	}
	document, err := defaultDocument(sf.Type, defaultText)
	if err != nil {
		err = fmt.Errorf("%s:%q: %w", TagDefault, defaultText, err)
		return MemberRules{}, err
	}
	rules.Default = document
	return rules, nil
}

// readRowRules reads the rule tags of sf, a row's field whose quarry tag
// grants caps: its required tag, read as a member's (readMemberRules), which
// may name only the writes whose bodies carry the field
// (Capabilities.writableOperations). A default or default_on tag is an
// error naming the option that defaults a column, so it is never ignored.
func readRowRules(sf reflect.StructField, caps Capabilities) (MemberRules, error) {
	for _, key := range []string{TagDefault, TagDefaultOn} {
		text, tagged := sf.Tag.Lookup(key)
		if tagged {
			err := fmt.Errorf("%s:%q defaults a typed document's member; a column's default is the resource's quarry.Default or quarry.GeneratedDefault option", key, text)
			return MemberRules{}, err
		}
	}
	rules, err := readMemberRules(sf)
	if err != nil {
		return MemberRules{}, err
	}
	unwritable := rules.Required &^ caps.writableOperations()
	if unwritable != 0 {
		err = fmt.Errorf("%s:%q names %s, which %s", TagRequired, sf.Tag.Get(TagRequired), unwritable, unwrittenBy(caps))
		return MemberRules{}, err
	}
	return rules, nil
}

// unwrittenBy says why a write that a field of capabilities caps does not
// take cannot require it.
func unwrittenBy(caps Capabilities) string {
	if caps.Create {
		reason := `does not write a create field: tag it quarry:"patch" to write it on every write`
		return reason
	}
	reason := `does not write the field: a client writes a field tagged quarry:"patch" on every write, and one tagged quarry:"create" on create`
	return reason
}

// defaultDocument is text, the default tag of a member of type t, as JSON:
// quoted for a member whose kind is string, behind any pointers, and as
// written, which must be JSON, for any other.
func defaultDocument(t reflect.Type, text string) (string, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	kind := t.Kind()
	if kind == reflect.String {
		quoted, err := json.Marshal(text)
		if err != nil {
			return "", err
		}
		document := string(quoted)
		return document, nil
	}
	if !json.Valid([]byte(text)) {
		err := fmt.Errorf("a %s member's default is JSON, as its document holds it; only a string member takes its text as written", kind)
		return "", err
	}
	return text, nil
}
