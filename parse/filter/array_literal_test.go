//go:build unit

package filter

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Each literal is the text PostgreSQL 17 and 18 write for the array of the
// texts (array_out), which reads back as that array.
func TestPgArray(t *testing.T) {
	tests := []struct {
		name  string
		texts []string
		want  string
	}{
		{"bare words", []string{"a", "b"}, `{a,b}`},
		{"no elements", nil, `{}`},
		{"the empty string", []string{""}, `{""}`},
		{"NULL in any case", []string{"NULL", "null", "Null"}, `{"NULL","null","Null"}`},
		{"a word holding NULL", []string{"NULLS", "nullable", "a NULL"}, `{NULLS,nullable,"a NULL"}`},
		{"a quote", []string{`say "hi"`, `"`}, `{"say \"hi\"","\""}`},
		{"a backslash", []string{`back\slash`, `\`}, `{"back\\slash","\\"}`},
		{"braces", []string{"{a}", "}", "{"}, `{"{a}","}","{"}`},
		{"the delimiter", []string{"a,b", ","}, `{"a,b",","}`},
		{"white space", []string{"a b", " ", "\t", "\n", "\r", "\v", "\f"}, "{\"a b\",\" \",\"\t\",\"\n\",\"\r\",\"\v\",\"\f\"}"},
		{"other punctuation and letters", []string{"it's", "a-b", "x:y", "a;b", "(c)", "[d]", "Ωmega", "日本"}, `{it's,a-b,x:y,a;b,(c),[d],Ωmega,日本}`},
		{"a JSON document", []string{`{"color":"red"}`}, `{"{\"color\":\"red\"}"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, pgArray(tt.texts))
		})
	}
}
