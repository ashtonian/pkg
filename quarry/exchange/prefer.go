package exchange

import (
	"fmt"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// preference is one preference of a Prefer header field (RFC 7240 §2):
// its token, its value, and its parameters, in the order the field gave
// them. Name is lower-case, as tokens compare without regard to case; a
// value is unquoted. Raw is the preference's text as the field spelled it,
// which a refusal names.
type preference struct {
	Name   string
	Value  string
	Params []preferenceParam
	Raw    string
	// Malformed is a preference whose text the grammar does not read: an
	// unterminated quoted string, or a name that is no token.
	Malformed bool
}

// preferenceParam is a preference's parameter, its name lower-case and its
// value unquoted.
type preferenceParam struct {
	Name  string
	Value string
}

// parsePreferences reads every preference of values, the request's Prefer
// field values, as RFC 7240 §2 writes them: several fields, comma lists,
// a value after "=", parameters after ";", and quoted strings, inside
// which a comma or a semicolon is text. Empty list elements are skipped.
func parsePreferences(values []string) []preference {
	var prefs []preference
	for _, value := range values {
		for _, element := range splitOutsideQuotes(value, ',') {
			raw := strings.TrimSpace(element)
			if raw == "" {
				continue
			}
			pref := parsePreference(raw)
			prefs = append(prefs, pref)
		}
	}
	return prefs
}

// splitOutsideQuotes splits s, an HTTP field's value, at each sep outside a
// quoted string.
func splitOutsideQuotes(s string, sep byte) []string {
	var parts []string
	start := 0
	quoted, escaped := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case quoted && c == '\\':
			escaped = true
		case c == '"':
			quoted = !quoted
		case !quoted && c == sep:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	parts = append(parts, s[start:])
	return parts
}

// parsePreference reads one list element of a Prefer field.
func parsePreference(raw string) preference {
	pref := preference{Raw: raw}
	parts := splitOutsideQuotes(raw, ';')
	name, value, ok := nameValue(parts[0])
	if !ok {
		pref.Malformed = true
		return pref
	}
	pref.Name, pref.Value = name, value
	for _, part := range parts[1:] {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		paramName, paramValue, read := nameValue(trimmed)
		if !read {
			pref.Malformed = true
			return pref
		}
		pref.Params = append(pref.Params, preferenceParam{Name: paramName, Value: paramValue})
	}
	return pref
}

// nameValue reads `token [BWS "=" BWS word]`, the name lower-cased and the
// word unquoted; false when the name is no token or the word does not
// read.
func nameValue(text string) (string, string, bool) {
	name, value, hasValue := strings.Cut(text, "=")
	name = strings.TrimSpace(name)
	if !isToken(name) {
		return "", "", false
	}
	lower := strings.ToLower(name)
	if !hasValue {
		return lower, "", true
	}
	word, ok := unquoteWord(strings.TrimSpace(value))
	if !ok {
		return "", "", false
	}
	return lower, word, true
}

// unquoteWord is word, a token or a quoted-string (RFC 9110 §5.6.4),
// without its quotes and escapes; false for text that is neither.
func unquoteWord(word string) (string, bool) {
	if !strings.HasPrefix(word, `"`) {
		ok := word == "" || isToken(word)
		return word, ok
	}
	var b strings.Builder
	escaped := false
	for i := 1; i < len(word); i++ {
		c := word[i]
		switch {
		case escaped:
			b.WriteByte(c)
			escaped = false
		case c == '\\':
			escaped = true
		case c == '"':
			closed := i == len(word)-1
			text := b.String()
			return text, closed
		default:
			b.WriteByte(c)
		}
	}
	return "", false
}

// isToken reports whether s is an RFC 9110 token: one or more tchar.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isTokenChar(s[i]) {
			return false
		}
	}
	return true
}

func isTokenChar(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	ok := strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
	return ok
}

// The preferences and values quarry recognises.
const (
	preferReturn         = "return"
	preferHandling       = "handling"
	returnMinimal        = "minimal"
	returnRepresentation = "representation"
	handlingStrict       = "strict"
	handlingLenient      = "lenient"
)

// preferences is what a request's Prefer fields ask of a route.
type preferences struct {
	// minimal asks a write for no body (return=minimal); representation
	// for the rows (return=representation, the default).
	minimal, representation bool
	// handling is the handling the request asked for, "" for none or for
	// both, which RFC 7240 §4.4 reads as neither.
	handling string
	// refused are the preferences quarry does not recognise or the route
	// cannot apply, as the request spelled them.
	refused []string
	// sent reports whether the request carried any preference.
	sent bool
}

// readPreferences reads req's Prefer fields for a route, which applies
// return= when write.
func readPreferences(req Request, write bool) preferences {
	var p preferences
	var strict, lenient bool
	for _, pref := range parsePreferences(req.header("Prefer")) {
		p.sent = true
		switch {
		case pref.Malformed:
			p.refused = append(p.refused, pref.Raw)
		case pref.Name == preferReturn && pref.Value == returnMinimal && write:
			p.minimal = true
		case pref.Name == preferReturn && pref.Value == returnRepresentation && write:
			p.representation = true
		case pref.Name == preferHandling && pref.Value == handlingStrict:
			strict = true
		case pref.Name == preferHandling && pref.Value == handlingLenient:
			lenient = true
		default:
			p.refused = append(p.refused, pref.Raw)
		}
	}
	if p.minimal && p.representation {
		// Two answers asked for: neither is applied, and the route answers
		// as it does without one.
		p.minimal, p.representation = false, false
		p.refused = append(p.refused, "return=minimal", "return=representation")
	}
	switch {
	case strict && !lenient:
		p.handling = handlingStrict
	case lenient && !strict:
		p.handling = handlingLenient
	}
	return p
}

// check refuses, under handling=strict, a request whose preferences hold
// one quarry does not recognise or the route cannot apply: E2102 naming
// them. Without it they are ignored (RFC 7240 §2).
func (p preferences) check() error {
	if p.handling != handlingStrict || len(p.refused) == 0 {
		return nil
	}
	err := core.NewError(ECodePreferenceRefused, fmt.Sprintf("handling=strict, and the route does not apply %s", strings.Join(p.refused, ", ")),
		core.WithDetail("tokens", p.refused))
	return err
}

// apply sets on h what every response of a route sends for preferences:
// Vary: Prefer, since a preference may change any route's answer
// (handling=strict refuses), and Preference-Applied naming the preferences
// the response honoured when the request carried any (RFC 7240 §3).
func (p preferences) apply(h *ResponseHeader) {
	h.Vary = varyPrefer
	if !p.sent {
		return
	}
	var applied []string
	switch {
	case p.minimal:
		applied = append(applied, preferReturn+"="+returnMinimal)
	case p.representation:
		applied = append(applied, preferReturn+"="+returnRepresentation)
	}
	if p.handling != "" {
		applied = append(applied, preferHandling+"="+p.handling)
	}
	if len(applied) > 0 {
		h.PreferenceApplied = strings.Join(applied, ", ")
	}
}

// varyPrefer is the Vary of an answer a preference may change: shared by
// every such answer, since an answer's Vary is read and never written.
var varyPrefer = []string{"Prefer"} //nolint:gochecknoglobals // read-only, shared by answers
