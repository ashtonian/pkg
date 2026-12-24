package validate

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"github.com/go-playground/validator/v10"

	"github.com/ashtonian/pkg/config/internal/input"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// fieldErrorSummary builds a compact summary of validation field errors
// for inclusion in the error message (e.g., "name(required), db.port(min=1)"),
// naming each field by its key in cfg, the validated config.
func fieldErrorSummary(cfg reflect.Value, ve validator.ValidationErrors) string {
	parts := make([]string, 0, len(ve))
	root, _ := schema.Root(schema.DerefType(cfg.Type()))
	for _, fe := range ve {
		tag := fe.Tag()
		key := validationKey(cfg, root, fe.StructNamespace(), fe.Namespace())
		p, exact := ValidatorKey(cfg, fe.StructNamespace())
		showParam := false
		if root != nil {
			c, n, err := root.WalkTo(schema.Cursor{}, p)
			if err == nil && exact {
				showParam = !c.Sensitive() && !schema.MayHoldSensitive(n.Type, map[reflect.Type]bool{})
			}
		}
		feParam := fe.Param()
		if feParam != "" && showParam {
			param, ok := keyedParam(cfg, root, fe)
			if ok {
				tag += "=" + param
			}
		}
		parts = append(parts, key+"("+tag+")")
	}
	errorSummary := strings.Join(parts, ", ")
	return errorSummary
}

// Cross-field rules name other fields of the struct holding the field, by Go
// name, in their params: each rule's field-naming params, by position.
//
//nolint:gochecknoglobals // immutable tables
var (
	fieldParamRules = map[string]bool{ // the param is one field
		"eqfield": true, "nefield": true, "gtfield": true, "gtefield": true, "ltfield": true, "ltefield": true,
		"eqcsfield": true, "necsfield": true, "gtcsfield": true, "gtecsfield": true, "ltcsfield": true, "ltecsfield": true,
		"fieldcontains": true, "fieldexcludes": true,
	}
	fieldValueParamRules = map[string]bool{ // field value pairs
		"required_if": true, "required_unless": true, "excluded_if": true, "excluded_unless": true, "skip_unless": true,
	}
	fieldListParamRules = map[string]bool{ // a list of fields
		"required_with": true, "required_with_all": true, "required_without": true, "required_without_all": true,
		"excluded_with": true, "excluded_with_all": true, "excluded_without": true, "excluded_without_all": true,
	}
	ruleParams = regexp.MustCompile(`'[^']*'|\S+`) // the validator's own split
)

// keyedParam is fe's param as a summary shows it: with every field it names
// replaced by that field's key, so gtefield=MinWait reads gtefield=min_wait.
// The second result is false when the param must be withheld: a rule
// comparing against a value of a sensitive field would reveal it. A field
// the param names that cannot be found keeps its Go name.
func keyedParam(cfg reflect.Value, root *schema.Node, fe validator.FieldError) (string, bool) {
	tokens, fields := RuleFieldParams(fe)
	if fields == nil {
		param := fe.Param()
		return param, true
	}
	for _, f := range fields {
		p, exact := ValidatorKey(cfg, f.Namespace)
		if !exact || len(p) == 0 {
			continue
		}
		tag := fe.Tag()
		if fieldValueParamRules[tag] && root != nil {
			c, n, err := root.WalkTo(schema.Cursor{}, p)
			if err != nil || c.Sensitive() || schema.MayHoldSensitive(n.Type, map[reflect.Type]bool{}) {
				return "", false
			}
		}
		tokens[f.token] = p.String()
	}
	joined := strings.Join(tokens, " ")
	return joined, true
}

// paramField is a field a cross-field rule's param names: the position of
// its token among the param's, and its validator namespace.
type paramField struct {
	token     int
	Namespace string
}

// RuleFieldParams is fe's param split as the validator splits it, and each
// field it names when fe's rule compares fields; fields is nil for any other
// rule. A param names fields of the struct holding fe's field, by Go name,
// a dotted one reaching into a struct beneath it; an unnamed root's own
// fields have no namespace above them.
func RuleFieldParams(fe validator.FieldError) (tokens []string, fields []paramField) {
	rule, param := fe.Tag(), fe.Param()
	if !fieldParamRules[rule] && !fieldValueParamRules[rule] && !fieldListParamRules[rule] {
		tokens = []string{param}
		return tokens, nil
	}
	var parent string
	holder, ok := parentNamespace(fe.StructNamespace())
	if ok {
		parent = holder + "."
	}
	tokens = []string{param}
	if !fieldParamRules[rule] {
		tokens = ruleParams.FindAllString(param, -1)
	}
	for i, token := range tokens {
		if fieldValueParamRules[rule] && i%2 == 1 {
			continue // a value, not a field
		}
		fields = append(fields, paramField{token: i, Namespace: parent + token})
	}
	return tokens, fields
}

// parentNamespace is the validator namespace of the struct holding the field
// at ns, Config.DB for Config.DB.Port, or Config for Config.Hosts[1].
func parentNamespace(ns string) (string, bool) {
	depth := 0
	for i := len(ns) - 1; i >= 0; i-- {
		switch ns[i] {
		case ']':
			depth++
		case '[':
			depth--
		case '.':
			if depth == 0 {
				s := ns[:i]
				return s, true
			}
		}
	}
	return "", false
}

// validationKey names the field of cfg at the validator's struct namespace
// structNS by its key, cut short above the keys of a sensitive container
// (see [schema.DiagnosticPath]). ns is the validator's own name for the field,
// named by when structNS reaches no key of cfg.
func validationKey(cfg reflect.Value, root *schema.Node, structNS, ns string) string {
	p, exact := ValidatorKey(cfg, structNS)
	safe := schema.DiagnosticPath(root, p)
	if len(safe) < len(p) {
		key := safe.OrRoot()
		return key
	}
	switch {
	case exact:
		key := p.OrRoot()
		return key
	case len(p) > 0:
		key := p.String() + " (exact location unavailable)"
		return key
	}
	// Not a namespace of cfg: the validator's own, past the root's part.
	rest, ok := belowValidatorRoot(cfg.Type(), ns)
	if ok {
		return rest
	}
	return ns
}

// ValidatorKey translates a validator struct namespace — the root type's
// name (see [belowValidatorRoot]), then Go field names, map keys and indexes
// in brackets: Config.DB.Pools[0].Max — against the validated config v. A
// squashed struct's field name contributes no key segment, and neither does
// a remain field's: each of its entries is a key of the struct holding it,
// so Config.Plugins.Extra[x] is plugins.x. The validator prints a map key with
// %v, a String method included, so the key is found by that text and named
// by its own (see schema.KeyCodec): levels["1"], not levels["info"]. exact is false
// when the namespace cannot be placed exactly, two keys printing alike
// included, and so is a remain field's entry another field reads.
func ValidatorKey(v reflect.Value, structNS string) (keypath.Path, bool) {
	rest, ok := belowValidatorRoot(v.Type(), structNS)
	if !ok {
		return nil, false
	}
	var p keypath.Path
	beneathInterface := false
	var collector *schema.Node // the struct whose remain field holds the next entry
	for rest != "" {
		var throughInterface bool
		v, throughInterface = schema.DerefNoting(v)
		beneathInterface = beneathInterface || throughInterface
		switch {
		case v.Kind() == reflect.Struct:
			name := rest[:input.FieldEnd(rest)]
			f, ok := v.Type().FieldByName(name)
			if !ok {
				return p, false
			}
			// A promoted field is reached through the structs embedding it;
			// a squashed one contributes no key.
			holder := v.Type()
			for _, i := range f.Index {
				v = schema.DerefValue(v)
				kind := v.Kind()
				if kind != reflect.Struct {
					return p, false
				}
				hop := v.Type().Field(i)
				key, skip := schema.FieldKey(hop)
				switch {
				case skip && schema.ConfigTag(hop).Has("remain"):
					n, err := schema.MetadataOf(holder)
					if err != nil || n.Remain == nil {
						return p, false
					}
					collector = n
				case skip:
					return p, false
				case key != "":
					p = p.Field(key)
				}
				v = v.Field(i)
			}
			rest = rest[len(name):]
		case v.Kind() == reflect.Map:
			keys := make([]string, 0, v.Len())
			byText := map[string]reflect.Value{}
			for _, k := range v.MapKeys() {
				text := fmt.Sprintf("%v", k.Interface())
				keys = append(keys, text)
				byText[text] = k
			}
			key, size, ok := input.MatchBracket(rest, keys)
			if !ok {
				return p, false
			}
			k := byText[key]
			name := schema.EntryName(k)
			switch {
			case collector == nil:
				p = p.Entry(name, beneathInterface)
			case collector.Collects(keypath.MemberSegment(name)):
				p, collector = p.Member(name), nil
			default:
				return p, false
			}
			v, rest = v.MapIndex(k), rest[size:]
		case v.Kind() == reflect.Slice || v.Kind() == reflect.Array:
			i, size, ok := input.ParseBracketIndex(rest)
			matched := !ok || i >= v.Len()
			if matched {
				return p, false
			}
			p, v, rest = p.Index(i), v.Index(i), rest[size:]
		default:
			return p, false
		}
		rest = strings.TrimPrefix(rest, ".")
	}
	// A remain field's map is no key of its own: its struct's key is not it.
	matched := collector == nil
	return p, matched
}

// belowValidatorRoot is ns, a validator namespace of a value of type t, past
// the root's part. go-playground starts a namespace with the name of the
// struct type it validates and a dot — a generic type's name holds its type
// arguments, dots included — and with nothing for an unnamed struct type.
func belowValidatorRoot(t reflect.Type, ns string) (string, bool) {
	name := schema.DerefType(t).Name()
	if name == "" {
		ok := ns != ""
		return ns, ok
	}
	cutPrefix, prefix := strings.CutPrefix(ns, name+".")
	return cutPrefix, prefix
}
