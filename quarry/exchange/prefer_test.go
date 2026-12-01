//go:build unit

package exchange

import (
	"errors"
	"net/textproto"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// Prefer reads as RFC 7240 §2 writes it: several fields and comma lists,
// a name compared without case, a value and parameters, quoted strings
// whose commas and semicolons are text; what the grammar does not read is
// malformed, never dropped.
func TestPreferences_ReadsTheGrammar(t *testing.T) {
	for _, tt := range []struct {
		name   string
		values []string
		want   []Preference
	}{
		{"none", nil, nil},
		{"a token", []string{"respond-async"}, []Preference{{Name: "respond-async", Raw: "respond-async"}}},
		{"a value, its name lower-cased", []string{"Return=minimal"}, []Preference{{Name: "return", Value: "minimal", Raw: "Return=minimal"}}},
		{"spaces around the value", []string{"wait = 10"}, []Preference{{Name: "wait", Value: "10", Raw: "wait = 10"}}},
		{"a list and fields", []string{"return=minimal, handling=strict", " ,respond-async"}, []Preference{
			{Name: "return", Value: "minimal", Raw: "return=minimal"},
			{Name: "handling", Value: "strict", Raw: "handling=strict"},
			{Name: "respond-async", Raw: "respond-async"},
		}},
		{"a quoted value holding a comma and a semicolon", []string{`foo="a,b;c", bar`}, []Preference{
			{Name: "foo", Value: "a,b;c", Raw: `foo="a,b;c"`},
			{Name: "bar", Raw: "bar"},
		}},
		{"an escaped quote", []string{`foo="a\"b"`}, []Preference{{Name: "foo", Value: `a"b`, Raw: `foo="a\"b"`}}},
		{"parameters", []string{`foo; a=1; B="x y"`}, []Preference{
			{Name: "foo", Params: []PreferenceParam{{Name: "a", Value: "1"}, {Name: "b", Value: "x y"}}, Raw: `foo; a=1; B="x y"`},
		}},
		{"an unterminated quote", []string{`foo="a`}, []Preference{{Raw: `foo="a`, Malformed: true}}},
		{"a name that is no token", []string{`fo o=1`}, []Preference{{Raw: `fo o=1`, Malformed: true}}},
		{"a value that is no token", []string{`foo=a b`}, []Preference{{Raw: `foo=a b`, Malformed: true}}},
		{"text after a quoted value", []string{`foo="a"b`}, []Preference{{Raw: `foo="a"b`, Malformed: true}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := Preferences(tt.values)
			assert.Equal(t, tt.want, got)
		})
	}
}

// A route reads return= only where it writes, honours handling=strict by
// refusing what it does not apply, and reports on every answer that a
// preference may change it, naming what it applied.
func TestPreferences_OfARoute(t *testing.T) {
	for _, tt := range []struct {
		name    string
		prefer  []string
		write   bool
		refused []string
		applied string
	}{
		{"none", nil, true, nil, ""},
		{"minimal on a write", []string{"return=minimal"}, true, nil, "return=minimal"},
		{"representation on a write", []string{"return=representation"}, true, nil, "return=representation"},
		{"return on a read", []string{"handling=strict, return=minimal"}, false, []string{"return=minimal"}, "handling=strict"},
		{"both returns", []string{"return=minimal, return=representation, handling=strict"}, true,
			[]string{"return=minimal", "return=representation"}, "handling=strict"},
		{"an unknown preference, lenient", []string{"respond-async"}, true, nil, ""},
		{"an unknown preference, strict", []string{"handling=strict, respond-async, wait=5"}, true, []string{"respond-async", "wait=5"}, "handling=strict"},
		{"a malformed one, strict", []string{`handling=strict, x="`}, true, []string{`x="`}, "handling=strict"},
		{"strict and lenient, neither", []string{"handling=strict, handling=lenient, respond-async"}, true, nil, ""},
		{"lenient", []string{"handling=lenient, return=minimal"}, true, nil, "return=minimal, handling=lenient"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := Request{Header: textproto.MIMEHeader{"Prefer": tt.prefer}}
			p := readPreferences(req, tt.write)
			err := p.check()
			if tt.refused == nil {
				require.NoError(t, err)
			} else {
				pe, ok := errors.AsType[*core.ParseError](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, string(ECodePreferenceRefused), pe.Code)
				assert.Equal(t, tt.refused, pe.Details["tokens"])
			}
			var h ResponseHeader
			p.apply(&h)
			assert.Equal(t, []string{"Prefer"}, h.Vary)
			assert.Equal(t, tt.applied, h.PreferenceApplied)
		})
	}
}
