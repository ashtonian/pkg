package inspect

import (
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// UsageBounds describes one conjunction of translated bounds. Target is
// value, duration (integer nanoseconds), length (Unicode characters), items or
// properties. ZeroAllowed means
// this clause also admits the field's zero value, including nil for pointers
// and nullable containers. Other Bounds clauses still apply.
type UsageBounds struct {
	Target           string      `json:"target"`
	Minimum          json.Number `json:"minimum,omitempty"`
	Maximum          json.Number `json:"maximum,omitempty"`
	ExclusiveMinimum bool        `json:"exclusive_minimum,omitempty"`
	ExclusiveMaximum bool        `json:"exclusive_maximum,omitempty"`
	ZeroAllowed      bool        `json:"zero_allowed,omitempty"`
}

func requiredBeforeOmission(tag string) bool {
	for rule := range strings.SplitSeq(tag, ",") {
		switch rule {
		case "required":
			return true
		case "omitempty", "dive", "keys", "endkeys":
			return false
		}
	}
	return false
}

func usageBoundsText(bounds []UsageBounds) string {
	var clauses []string
	for _, b := range bounds {
		var parts []string
		if b.Minimum != "" {
			op := ">="
			if b.ExclusiveMinimum {
				op = ">"
			}
			parts = append(parts, b.Target+" "+op+" "+usageBoundText(b.Target, b.Minimum))
		}
		if b.Maximum != "" {
			op := "<="
			if b.ExclusiveMaximum {
				op = "<"
			}
			parts = append(parts, b.Target+" "+op+" "+usageBoundText(b.Target, b.Maximum))
		}
		text := strings.Join(parts, ", ")
		if b.ZeroAllowed {
			text = "zero or (" + text + ")"
		}
		clauses = append(clauses, text)
	}
	boundsText := strings.Join(clauses, "; ")
	return boundsText
}

func usageBoundText(target string, bound json.Number) string {
	if target == "duration" {
		nanos, err := bound.Int64()
		if err == nil {
			boundText := time.Duration(nanos).String()
			return boundText
		}
	}
	boundText := bound.String()
	return boundText
}

func omissionSchema(t reflect.Type) (map[string]any, bool) {
	if t == decode.FileModeType {
		zero := map[string]any{"const": uint64(0)} // the number its bounds compare with, not its text
		return zero, true
	}
	w := &valueTree{raw: true, structural: true, visiting: map[schema.Visit]bool{}}
	n := w.value(reflect.Zero(t), schema.Site{})
	if w.err != nil {
		return nil, false
	}
	entries := map[string]any{"const": n.plain()}
	return entries, true
}

func usageConstraints(f schema.Field) ([]string, []UsageBounds, error) {
	n, err := schema.MetadataOf(f.Type)
	if err != nil {
		return nil, nil, err
	}
	var s map[string]any
	switch n.Kind {
	case schema.NodeMap, schema.NodeBranch:
		s = map[string]any{"type": "object"}
	case schema.NodeList:
		s = map[string]any{"type": "array"}
	default:
		s = leafSchema(schema.DerefType(f.Type))
	}
	s = orNull(s, f.Type)
	visible := !f.Sensitive && !schema.MayHoldSensitive(f.Type, map[reflect.Type]bool{})
	rules(s, n, f.Tag.Get("validate"), visible, f.Type)
	var allowed []string
	if visible {
		values, _ := constraintEnums(s)
		for _, v := range values {
			if v == nil {
				allowed = append(allowed, "null")
			} else {
				allowed = append(allowed, fmt.Sprint(v))
			}
		}
	}
	zero, ok := omissionSchema(f.Type)
	var bounds []UsageBounds
	collectBounds(s, zero["const"], ok, false, &bounds)
	return allowed, bounds, nil
}

// constraintEnums finds a finite set, then intersects it with the other
// translated constraints. An unbounded alternative cannot become an enum.
func constraintEnums(s map[string]any) ([]any, bool) {
	var values []any
	finite := false
	e, enumOK := s["enum"].([]any)
	if enumOK {
		values = slices.Clone(e)
		finite = true
	}
	value, constOK := s["const"]
	if constOK {
		values = []any{value}
		finite = true
	}
	branches, ok := s["anyOf"].([]any)
	if ok {
		var union []any
		bounded := true
		for _, b := range branches {
			candidates, ok := constraintEnums(b.(map[string]any))
			if !ok {
				bounded = false
				break
			}
			for _, v := range candidates {
				if !slices.ContainsFunc(union, func(existing any) bool {
					matched := constraintEqual(existing, v)
					return matched
				}) {
					union = append(union, v)
				}
			}
		}
		if bounded && !finite {
			values, finite = union, true
		}
	}
	clauses, allOfOK := s["allOf"].([]any)
	if allOfOK {
		for _, c := range clauses {
			candidates, constraintEnumsOK := constraintEnums(c.(map[string]any))
			if constraintEnumsOK && !finite {
				values, finite = candidates, true
			}
		}
	}
	if finite {
		values = slices.DeleteFunc(values, func(v any) bool {
			del := !matchesConstraint(s, v)
			return del
		})
	}
	return values, finite
}

func constraintEqual(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	x, xok := constraintNumber(a)
	y, yok := constraintNumber(b)
	ok := xok && yok && x.Cmp(y) == 0
	return ok
}

func constraintNumber(v any) (*big.Rat, bool) {
	switch v.(type) {
	case int, int64, uint64, float64, json.Number:
		setString, newSetString := new(big.Rat).SetString(fmt.Sprint(v))
		return setString, newSetString
	}
	return nil, false
}

func setBound(s map[string]any, key string, value any, minimum bool) {
	before, had := constraintNumber(s[key])
	after, ok := constraintNumber(value)
	if !ok {
		return
	}
	matched := !had || minimum && after.Cmp(before) > 0 || !minimum && after.Cmp(before) < 0
	if matched {
		s[key] = value
	}
}

func matchesConstraint(s map[string]any, v any) bool {
	bounds, durationBoundsOK := s["x-config-duration-bounds"].(map[string]any)
	if durationBoundsOK {
		text, ok := v.(string)
		if !ok {
			return false
		}
		duration, err := time.ParseDuration(text)
		if err != nil || !matchesConstraint(bounds, int64(duration)) {
			return false
		}
	}
	constConstant, constOK := s["const"]
	if constOK && !constraintEqual(constConstant, v) {
		return false
	}
	enum, enumOK := s["enum"].([]any)
	if enumOK && !slices.ContainsFunc(enum, func(e any) bool {
		ok := constraintEqual(e, v)
		return ok
	}) {
		return false
	}
	not, matched := s["not"].(map[string]any)
	if matched && matchesConstraint(not, v) {
		return false
	}
	branches, anyOfOK := s["anyOf"].([]any)
	if anyOfOK && !slices.ContainsFunc(branches, func(b any) bool {
		ok := matchesConstraint(b.(map[string]any), v)
		return ok
	}) {
		return false
	}
	clauses, allOfOK := s["allOf"].([]any)
	if allOfOK && slices.ContainsFunc(clauses, func(c any) bool {
		ok := !matchesConstraint(c.(map[string]any), v)
		return ok
	}) {
		return false
	}
	var size *big.Rat
	minKey, maxKey := "minimum", "maximum"
	switch s["type"] {
	case "null":
		ok := v == nil
		return ok
	case "string":
		text, ok := v.(string)
		if !ok {
			return false
		}
		size = new(big.Rat).SetInt64(int64(utf8.RuneCountInString(text)))
		minKey, maxKey = "minLength", "maxLength"
	case "array":
		list, ok := v.([]any)
		if !ok {
			return false
		}
		size = new(big.Rat).SetInt64(int64(len(list)))
		minKey, maxKey = "minItems", "maxItems"
	case "object":
		object, ok := v.(map[string]any)
		if !ok {
			return false
		}
		size = new(big.Rat).SetInt64(int64(len(object)))
		minKey, maxKey = "minProperties", "maxProperties"
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "integer", "number":
		var ok bool
		size, ok = constraintNumber(v)
		if !ok {
			return false
		}
	default:
		return true
	}
	n, ok := constraintNumber(s[minKey])
	matched = ok && size.Cmp(n) < 0
	if matched {
		return false
	}
	n, ok = constraintNumber(s[maxKey])
	matched = ok && size.Cmp(n) > 0
	if matched {
		return false
	}
	if minKey == "minimum" {
		n, ok = constraintNumber(s["exclusiveMinimum"])
		matched = ok && size.Cmp(n) <= 0
		if matched {
			return false
		}
		n, ok = constraintNumber(s["exclusiveMaximum"])
		matched = ok && size.Cmp(n) >= 0
		if matched {
			return false
		}
	}
	return true
}

func collectBounds(s map[string]any, zero any, hasZero, optional bool, out *[]UsageBounds) {
	not, ok := s["not"].(map[string]any)
	if ok && matchesConstraint(not, zero) {
		hasZero = false
	}
	bounds, ok := s["x-config-duration-bounds"].(map[string]any)
	if ok {
		start := len(*out)
		collectBounds(bounds, int64(0), hasZero, optional, out)
		for i := start; i < len(*out); i++ {
			(*out)[i].Target = "duration"
		}
	}
	if s["type"] == "integer" || s["type"] == "number" {
		v, constOK := s["const"]
		if constOK {
			n := json.Number(fmt.Sprint(v))
			*out = append(*out, UsageBounds{Target: "value", Minimum: n, Maximum: n, ZeroAllowed: optional})
		}
	}
	for _, axis := range []struct{ target, minimum, maximum string }{
		{"value", "minimum", "maximum"}, {"length", "minLength", "maxLength"}, {"items", "minItems", "maxItems"}, {"properties", "minProperties", "maxProperties"},
	} {
		b := UsageBounds{Target: axis.target, ZeroAllowed: optional}
		v, matched := s[axis.minimum]
		if matched {
			b.Minimum = json.Number(fmt.Sprint(v))
		}
		v, ok = s[axis.maximum]
		if ok {
			b.Maximum = json.Number(fmt.Sprint(v))
		}
		if axis.target == "value" {
			v, ok = s["exclusiveMinimum"]
			if ok && tighterBound(v, b.Minimum, true) {
				b.Minimum = json.Number(fmt.Sprint(v))
				b.ExclusiveMinimum = true
			}
			v, ok = s["exclusiveMaximum"]
			if ok && tighterBound(v, b.Maximum, false) {
				b.Maximum = json.Number(fmt.Sprint(v))
				b.ExclusiveMaximum = true
			}
		}
		if b.Minimum != "" || b.Maximum != "" {
			*out = append(*out, b)
		}
	}
	clauses, ok := s["allOf"].([]any)
	if ok {
		for _, c := range clauses {
			collectBounds(c.(map[string]any), zero, hasZero, optional, out)
		}
	}
	branches, ok := s["anyOf"].([]any)
	if ok {
		allowsZero := hasZero && slices.ContainsFunc(branches, func(b any) bool {
			matched := matchesConstraint(b.(map[string]any), zero)
			return matched
		})
		for _, b := range branches {
			collectBounds(b.(map[string]any), zero, hasZero, optional || allowsZero, out)
		}
	}
}

func tighterBound(value any, current json.Number, minimum bool) bool {
	if current == "" {
		return true
	}
	a, ok := constraintNumber(value)
	b, had := constraintNumber(current)
	if !ok || !had {
		return false
	}
	matched := minimum && a.Cmp(b) >= 0 || !minimum && a.Cmp(b) <= 0
	return matched
}
