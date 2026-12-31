package gowalker

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Tag is one struct-tag value in the "name,option,option" form used by
// encoding/json, db column tags, koanf and most tag-driven libraries.
// Options holds everything after the first comma, unparsed.
type Tag struct {
	Name    string
	Options string
}

// ParseTag splits value at its first comma. Whitespace is preserved.
func ParseTag(value string) Tag {
	name, options, _ := strings.Cut(value, ",")
	tag := Tag{Name: name, Options: options}
	return tag
}

// LookupTag parses key's value from tag. ok is false when the key is absent,
// so db:"" and a missing db tag stay distinguishable.
func LookupTag(tag reflect.StructTag, key string) (Tag, bool) {
	value, ok := tag.Lookup(key)
	if !ok {
		return Tag{}, false
	}
	t := ParseTag(value)
	return t, true
}

// TagKeys returns the keys of tag in order. It returns a *TagError when tag
// is not a sequence of key:"value" pairs as [reflect.StructTag] reads them,
// or repeats a key: Lookup stops at the first malformed pair and reports
// every later key absent, and returns only the first of a repeated key, so
// either mistake would turn an annotation off without an error. Compiling a
// type checks every tag the engine reads this way.
func TagKeys(tag reflect.StructTag) ([]string, error) {
	var keys []string
	text, offset := string(tag), 0
	for {
		// The grammar is reflect.StructTag.Lookup's.
		i := 0
		for i < len(text) && text[i] == ' ' {
			i++
		}
		text, offset = text[i:], offset+i
		if text == "" {
			return keys, nil
		}
		i = 0
		for i < len(text) && text[i] > ' ' && text[i] != ':' && text[i] != '"' && text[i] != 0x7f {
			i++
		}
		if i == 0 || i+1 >= len(text) || text[i] != ':' || text[i+1] != '"' {
			err := &TagError{Tag: tag, Offset: offset}
			return keys, err
		}
		key, start := text[:i], offset
		text, offset = text[i+1:], offset+i+1
		i = 1
		for i < len(text) && text[i] != '"' {
			if text[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(text) {
			err := &TagError{Tag: tag, Offset: offset}
			return keys, err
		}
		_, err := strconv.Unquote(text[:i+1])
		if err != nil {
			err = &TagError{Tag: tag, Offset: offset}
			return keys, err
		}
		if slices.Contains(keys, key) {
			err = &TagError{Tag: tag, Offset: start, Key: key}
			return keys, err
		}
		keys = append(keys, key)
		text, offset = text[i+1:], offset+i+1
	}
}

// TagError reports a struct tag [TagKeys] refuses. Offset is the byte where
// reading stopped, or where the repeated Key starts; Key is empty for a
// malformed tag. Its text leaves Tag out, since a tag value can hold a secret,
// such as a default; a caller that shows the tag reads Tag.
type TagError struct {
	Tag    reflect.StructTag
	Offset int
	Key    string
}

func (e *TagError) Error() string {
	if e.Key != "" {
		msg := fmt.Sprintf("struct tag repeats the key %q at byte %d", e.Key, e.Offset)
		return msg
	}
	msg := fmt.Sprintf("struct tag is malformed at byte %d: want key:\"value\" pairs separated by spaces", e.Offset)
	return msg
}

// Has reports whether option is one of t's comma-separated options. The
// comparison is exact: "omitempty" does not match " omitempty".
func (t Tag) Has(option string) bool {
	for rest := t.Options; rest != ""; {
		var current string
		current, rest, _ = strings.Cut(rest, ",")
		if current == option {
			return true
		}
	}
	return false
}

// tagNaming is the field rule WithTaggedFields builds. It is part of the
// engine's settings, rather than a FieldResolver closure, because promotion
// must respect the engine's leaf rules: an embedded time.Time stays one field.
// WithJSONFields promotes as encoding/json does instead, leaves included.
type tagNaming struct {
	key        string
	untagged   func(string) string
	valid      func(string) error
	promote    bool
	nested     bool
	dashComma  bool
	keepHidden bool
	// json fixes encoding/json's grammar and conventions (WithJSONFields).
	json bool
}

// presetName is the option that sets n, for the text of an error.
func (n *tagNaming) presetName() string {
	if n.json {
		return "WithJSONFields"
	}
	return "WithTaggedFields"
}

// errJSONConvention refuses a TagOption that would change a convention
// WithJSONFields fixes.
var errJSONConvention = errors.New("WithJSONFields already names untagged fields, promotes embedded structs and reads \"-,\" as encoding/json does")

var (
	errNilUntaggedName = errors.New("UntaggedName: the function is nil")
	errNilValidName    = errors.New("ValidName: the function is nil")
)

// TagOption adjusts the naming convention of [WithTaggedFields] or [WithJSONFields].
type TagOption func(*tagNaming) error

// UntaggedName names exported fields that carry no explicit tag name — an
// absent tag or one such as json:",omitempty" — name(goName), instead of
// excluding them. Use strings.ToLower for koanf-style keys. An empty result
// excludes the field. [WithJSONFields] refuses it: untagged fields keep their
// Go names there.
func UntaggedName(name func(goName string) string) TagOption {
	untaggedName := func(n *tagNaming) error {
		if n.json {
			return errJSONConvention
		}
		if name == nil {
			return errNilUntaggedName
		}
		n.untagged = name
		return nil
	}
	return untaggedName
}

// PromoteEmbedded exposes the fields of an embedded struct, or pointer to one,
// that has no explicit tag name, as encoding/json does. A promoted name that
// collides with another fails compilation unless [ResolveByDepth] settles it.
// An embedded field with an explicit tag name, or of a leaf type, is not
// promoted: it is one field, named by its tag or by [UntaggedName], and is
// excluded without either. time.Time is a leaf only under a leaf rule such
// as [WithAtomicImplementers]. [WithJSONFields] refuses it as already applied.
func PromoteEmbedded() TagOption {
	promoteEmbedded := func(n *tagNaming) error {
		if n.json {
			return errJSONConvention
		}
		n.promote = true
		return nil
	}
	return promoteEmbedded
}

// DashCommaName excludes a field only when its tag value is exactly "-", and
// reads "-," followed by options as the name "-" with those options, as
// encoding/json does: json:"-," and json:"-,omitempty" name a field "-".
// By default any tag whose name is "-" excludes the field. [WithJSONFields]
// refuses it as already applied.
func DashCommaName() TagOption {
	dashCommaName := func(n *tagNaming) error {
		if n.json {
			return errJSONConvention
		}
		n.dashComma = true
		return nil
	}
	return dashCommaName
}

// KeepHidden keeps an exported field the tag hides with "-" as an unnamed
// leaf ([FieldRule.Unnamed]) instead of skipping it: no name, path or walk
// reaches it, and [Shape.Declarations] and [Schema.AccessField] do, for a
// library that reads such fields under another tag, as a column list reads
// the columns of json:"-" fields. With [WithJSONFields] it keeps an embedded
// map or jsontext.Value too, which has no name of its own. A private field
// stays excluded.
func KeepHidden() TagOption {
	keepHidden := func(n *tagNaming) error { n.keepHidden = true; return nil }
	return keepHidden
}

// ValidName checks each name a tag gives a selected field; an error fails
// compilation with ErrSchema, wrapped after the Go field's name, as in
// "field ID: <the error>". Use it to refuse names another reader of the tag
// would refuse, or that the library cannot use, such as a name holding a
// path separator. Names from [UntaggedName] are not checked.
func ValidName(valid func(name string) error) TagOption {
	validName := func(n *tagNaming) error {
		if valid == nil {
			return errNilValidName
		}
		n.valid = valid
		return nil
	}
	return validName
}

// NestedFields lets paths and walks descend into selected struct, map and
// collection fields, so ResolveText("server.port") works with tag names.
// Without it, under [WithTaggedFields] and [WithJSONFields] alike, each
// selected field is a leaf: read or replaced whole, with its own fields
// neither listed by [Shape.Fields], matched by [Shape.Match], walked nor
// reached by a path, which returns ErrPath.
func NestedFields() TagOption {
	nestedFields := func(n *tagNaming) error { n.nested = true; return nil }
	return nestedFields
}

// WithTaggedFields names fields by a "name,options" tag such as db:"id" or
// json:"id". By default it selects exported fields whose tag names them
// explicitly; missing and empty names, "-" and private fields are excluded,
// whitespace in names is preserved, comma options are ignored, each selected
// field is a leaf ([NestedFields]) and embedded fields are not promoted.
// Options relax those defaults. Duplicate names fail compilation. The name
// is the text before the first comma; for the members encoding/json writes,
// use [WithJSONFields], which reads names by encoding/json's grammar.
//
// This replaces any field resolver; the last WithTaggedFields, WithJSONFields
// or [WithFieldResolver] option applies. Use WithFieldResolver for aliases,
// option-driven inlining or validation. To read annotations without renaming
// fields, use [Field.Tag] with the default engine instead.
func WithTaggedFields(key string, options ...TagOption) Option {
	fields := taggedFields(tagNaming{key: key}, options)
	return fields
}

// WithJSONFields names fields as encoding/json names the members it writes,
// reading the tag key instead of "json" when key is another: an API's own
// tags, say, that follow encoding/json's rules under their own key. Where Go
// releases differ, the rules are those of the Go that builds the program.
//
//   - A tag's name ends at the first comma. When a backslash, quote or
//     backtick ends it instead, the tag names nothing and the field keeps
//     its Go name: json:"a\"b" and json:"'a b'" name nothing. Built with Go
//     1.27, the name's leading identifier is the name (a letter or
//     underscore, then letters, numbers and underscores), and only a tag
//     without one names nothing: json:"a\"b" names "a". Invalid UTF-8
//     becomes U+FFFD.
//   - An exported field without a tag name keeps its Go name.
//   - An embedded struct, or pointer to one, without a tag name contributes
//     its fields, an unexported struct type included.
//   - A struct or pointer to one tagged json:",embed" contributes its
//     fields the same way. An embedded map or jsontext.Value contributes
//     names only at run time, which the shape does not report. A tag name
//     takes precedence over embed. The older encoding/json selected by
//     GOEXPERIMENT=nojsonv2 ignores the option.
//   - Only a tag of exactly "-" excludes a field; "-," names it "-".
//   - A name two fields claim goes to the shallower, then to the one a tag
//     names, as with [ResolveByDepth], which this option implies. A tie that
//     remains fails compilation, naming both fields; add [DropTies] to drop
//     every tied field as encoding/json does.
//
// Each named field is a leaf, as under WithTaggedFields: a nested struct's
// own fields are not listed by [Shape.Fields], matched by [Shape.Match] or
// walked, and a path into it returns ErrPath. Add [NestedFields] to descend
// into nested objects, as a decoder or a document validator does.
//
// An unexported embedded struct a tag names is a field, as encoding/json
// writes it as a member, unless its type, or a pointer to it, has a method
// encoding/json would call on it (MarshalJSON, UnmarshalJSON, AppendText,
// MarshalText, UnmarshalText, MarshalJSONTo, UnmarshalJSONFrom, or IsZero
// under omitzero): encoding/json cannot call a method through an unexported
// field, and drops it, as this option does. Reflection cannot read or write its value whole, so
// reading it, or walking a value into it, returns [ErrAccess]; with
// [NestedFields], paths to its exported fields read and write as through any
// struct. Its declaration's GoField is unexported, for a consumer that reads
// values to refuse it up front.
//
// A type with its own MarshalJSON or MarshalText method, including one
// promoted from an embedded field, is written by that method; this option
// still describes its fields. Add [WithAtomicImplementers] with json.Marshaler
// and encoding.TextMarshaler to treat such types as leaves. Leaf rules
// decide where paths and walks stop, never which members exist: an embedded
// struct of a leaf type still contributes its fields, and one a tag names is
// still a member, as encoding/json, which writes an embedded struct by its
// fields wherever the outer struct does not inherit its methods, names them.
// Paths, writes and walks reach a field so promoted through the leaf.
//
// [ValidName], [NestedFields] and [KeepHidden] apply. UntaggedName,
// PromoteEmbedded and DashCommaName are refused: they would change what this
// option fixes.
func WithJSONFields(key string, options ...TagOption) Option {
	fields := taggedFields(tagNaming{key: key, json: true, untagged: goName, promote: true, dashComma: true}, options)
	return fields
}

func goName(name string) string { return name }

// taggedFields applies options once, when the Option is made, so the Option
// holds no reference to the caller's slice and can be reused concurrently.
func taggedFields(naming tagNaming, options []TagOption) Option {
	configured, err := configureTags(naming, options)
	fields := func(s *settings) error {
		if err != nil {
			return err
		}
		// configured is never modified, so every engine can share it.
		s.resolver, s.tagged = nil, configured
		return nil
	}
	return fields
}

func configureTags(naming tagNaming, options []TagOption) (*tagNaming, error) {
	if naming.key == "" {
		err := fmt.Errorf("%s: the tag key is empty", naming.presetName())
		return nil, err
	}
	for _, c := range naming.key {
		if c <= ' ' || c == ':' || c == '"' || c == 0x7f {
			err := fmt.Errorf("%s: the tag key %q holds a space, control character, colon or quote", naming.presetName(), naming.key)
			return nil, err
		}
	}
	for _, option := range options {
		if option == nil {
			err := fmt.Errorf("%s: a nil TagOption", naming.presetName())
			return nil, err
		}
		err := option(&naming)
		if err != nil {
			return nil, err
		}
	}
	tags := &naming
	return tags, nil
}

func (n *tagNaming) rule(sf reflect.StructField, atomic func(reflect.Type) bool) (FieldRule, error) {
	raw, _ := sf.Tag.Lookup(n.key)
	name, explicit := n.tagName(raw)
	if raw == "-" || name == "-" && !n.dashComma {
		rule := FieldRule{Unnamed: n.keepHidden, Skip: !n.keepHidden || !sf.IsExported()}
		return rule, nil
	}
	if n.json {
		// encoding/json names members by its own rules alone, so a leaf
		// rule, which decides where paths stop, changes none of them.
		atomic = noLeaves
		if !explicit && sf.IsExported() && jsonTagOption(raw, "embed") {
			rule, ok := jsonEmbedRule(sf.Type)
			if ok && rule.Skip && n.keepHidden {
				kept := FieldRule{Unnamed: true}
				return kept, nil
			}
			if ok {
				return rule, nil
			}
		}
	}
	if !explicit && n.promote && sf.Anonymous && promotable(sf.Type, atomic) {
		inline := FieldRule{Inline: true, InlineLeaf: n.json}
		return inline, nil
	}
	privateEmbed := n.json && explicit && !sf.IsExported() && sf.Anonymous && promotable(sf.Type, atomic)
	if privateEmbed && jsonDropsPrivateEmbed(sf, raw) {
		dropped := FieldRule{Skip: true}
		return dropped, nil
	}
	if explicit && n.valid != nil && (sf.IsExported() || privateEmbed) {
		err := n.valid(name)
		if err != nil {
			// The callback sees only the name; say which field carried it.
			err = fmt.Errorf("field %s: %w", sf.Name, err)
			return FieldRule{}, err
		}
	}
	caseStrict := n.json && jsonCaseStrict(raw)
	if privateEmbed {
		rule := FieldRule{Name: name, Atomic: !n.nested, Explicit: true, PrivateEmbed: true, CaseStrict: caseStrict}
		return rule, nil
	}
	if !explicit && n.untagged != nil && sf.IsExported() {
		name = n.untagged(sf.Name)
	}
	rule := FieldRule{Name: name, Skip: name == "" || !sf.IsExported(), Atomic: !n.nested, Explicit: explicit, CaseStrict: caseStrict}
	return rule, nil
}

// jsonCaseStrict reports a json tag's case:strict option, with which
// encoding/json matches the field only by its exact name.
func jsonCaseStrict(tag string) bool {
	ok := jsonTagOption(tag, "case:strict")
	return ok
}

// jsonTagOption reports a json tag giving option. Options follow the name's
// comma; format, whose value may hold commas, is the last.
func jsonTagOption(tag, option string) bool {
	_, options, _ := strings.Cut(tag, ",")
	for given := range strings.SplitSeq(options, ",") {
		if strings.HasPrefix(given, "format:") {
			return false
		}
		if given == option {
			return true
		}
	}
	return false
}

// tagName is the name a tag value gives a field, and whether it gives one.
func (n *tagNaming) tagName(tag string) (string, bool) {
	if n.json {
		tagName, name := jsonTagName(tag)
		return tagName, name
	}
	name := ParseTag(tag).Name
	ok := name != ""
	return name, ok
}

// jsonTagName reads a tag's name as the encoding/json of the Go that builds
// the package does (parseFieldOptions in encoding/json/v2, which the v1 API
// uses): the text before the first reserved character (comma, backslash,
// quote, backtick). A comma or the tag's end makes that text the name. Any
// other reserved character names nothing from Go 1.28, and on Go 1.27 cuts
// the name to its leading identifier: a letter or underscore, then letters,
// numbers of any Unicode kind and underscores. ok is false when the tag
// names nothing, and the field keeps its Go name.
func jsonTagName(tag string) (name string, ok bool) {
	if tag == "" || strings.HasPrefix(tag, ",") {
		return "", false
	}
	n := len(tag) - len(strings.TrimLeftFunc(tag, func(r rune) bool {
		matched := !strings.ContainsRune(",\\'\"`", r)
		return matched
	}))
	name = tag[:n]
	if !strings.HasPrefix(tag[n:], ",") && len(name) != len(tag) {
		if !jsonNamesLeadingIdentifier {
			return "", false
		}
		r, _ := utf8.DecodeRuneInString(tag)
		if r != '_' && !unicode.IsLetter(r) {
			return "", false
		}
		m := len(tag) - len(strings.TrimLeftFunc(tag, func(r rune) bool {
			matched := r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
			return matched
		}))
		name = tag[:m]
	}
	if !utf8.ValidString(name) {
		name = string([]rune(name))
	}
	return name, true
}

func noLeaves(reflect.Type) bool { return false }

func promotable(t reflect.Type, atomic func(reflect.Type) bool) bool {
	if atomic(t) {
		return false
	}
	kind := t.Kind()
	if kind == reflect.Pointer {
		t = t.Elem()
		if atomic(t) {
			return false
		}
	}
	ok := t.Kind() == reflect.Struct
	return ok
}

// MisspeltTagKey returns the key of known that the tag key written most
// likely misspells, for a library to refuse a key it would otherwise ignore
// without a word: first one equal to written ignoring case, '-' and '_',
// else the first one character inserted, deleted, replaced or swapped with
// its neighbour away from it under that folding. ok is false when written is
// one of known, or near none of them. [TagKeys] lists the keys a tag holds.
func MisspeltTagKey(written string, known []string) (meant string, ok bool) {
	if slices.Contains(known, written) {
		return "", false
	}
	folded := foldTagKey(written)
	for _, key := range known {
		tagKey := foldTagKey(key)
		if tagKey == folded {
			return key, true
		}
	}
	for _, key := range known {
		tagKey := foldTagKey(key)
		if oneEdit(folded, tagKey) {
			return key, true
		}
	}
	return "", false
}

// TagMisspelling is a tag key on a declared field that is not one of a
// library's keys but most likely misspells one ([MisspeltTagKey]).
type TagMisspelling struct {
	// Declaration is the field whose tag holds the key.
	Declaration
	// Written is the key the tag holds, and Meant the known key it most
	// likely means.
	Written, Meant string
}

// MisspeltTagKeys holds the tag keys of every field [Shape.Declarations]
// lists to known, the keys a library reads, and returns each that
// [MisspeltTagKey] finds misspells one, in declaration and then tag order,
// with its declaration; nil when there is none. It checks every declaration,
// skipped and private ones included, and words no error: which states to
// hold to known, and which keys to leave alone because another library reads
// them, stay the caller's, who filters the result by State, DeclaringType or
// Written and words the refusal. It copies only the declarations it returns.
func (s *Shape) MisspeltTagKeys(known []string) []TagMisspelling {
	var found []TagMisspelling
	for i := range s.declarations {
		d := &s.declarations[i]
		for _, key := range d.keys {
			meant, ok := MisspeltTagKey(key, known)
			if ok {
				found = append(found, TagMisspelling{Declaration: d.public(), Written: key, Meant: meant})
			}
		}
	}
	return found
}

var tagKeySeparators = strings.NewReplacer("-", "", "_", "") //nolint:gochecknoglobals // immutable, and safe for concurrent use

func foldTagKey(key string) string {
	tagKey := strings.ToLower(tagKeySeparators.Replace(key))
	return tagKey
}

// oneEdit reports whether a and b differ by exactly one inserted, deleted or
// replaced byte, or by two neighbouring bytes swapped.
func oneEdit(a, b string) bool {
	switch len(a) - len(b) {
	case 1:
		ok := deletesTo(a, b)
		return ok
	case -1:
		ok := deletesTo(b, a)
		return ok
	case 0:
		i := 0
		for i < len(a) && a[i] == b[i] {
			i++
		}
		switch {
		case i == len(a):
			return false
		case a[i+1:] == b[i+1:]:
			return true
		}
		ok := i+1 < len(a) && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
		return ok
	}
	return false
}

// deletesTo reports whether deleting one byte of long, which is one byte
// longer than short, gives short.
func deletesTo(long, short string) bool {
	i := 0
	for i < len(short) && long[i] == short[i] {
		i++
	}
	ok := long[i+1:] == short[i:]
	return ok
}
