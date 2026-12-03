//go:build unit

package core_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ashtonian/pkg/quarry/core"
)

func TestFoldText(t *testing.T) {
	tests := []struct {
		name, text, want string
	}{
		{name: "ASCII", text: "Cordless DRILL", want: "cordless drill"},
		{name: "Latin-1", text: "ÉCLAIR Ångström", want: "éclair ångström"},
		{name: "dotted capital I, one code point", text: "İstanbul", want: "istanbul"},
		{name: "capital sigma, never final", text: "ΟΔΟΣ", want: "οδοσ"},
		{name: "final sigma stays itself", text: "οδός", want: "οδός"},
		{name: "capital sharp s", text: "STRAẞE", want: "straße"},
		{name: "Kelvin sign", text: "K", want: "k"},
		{name: "LIKE metacharacters", text: `50%_\`, want: `50%_\`},
		{name: "bytes that are not UTF-8 kept", text: "A\xffB\xc3", want: "a\xffb\xc3"},
		{name: "empty", text: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, core.FoldText(tt.text))
		})
	}
}
