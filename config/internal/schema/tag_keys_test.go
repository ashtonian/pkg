package schema

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ashtonian/pkg/gowalker"
)

// The keys config reads are far enough from other libraries' keys that
// none is taken for a misspelling.
func TestTagKeys_Misspellings(t *testing.T) {
	tests := []struct {
		written string
		meant   string
	}{
		{"defualt", "default"},
		{"vaildate", "validate"},
		{"cofnig", "config"},
		{"sensitve", "sensitive"},
		{"env_ref", "envref"},
		{"DESC", "desc"},
		{"secert", "secret"},
		{"exmaple", "example"},
		{"sep", ""},
		{"json", ""},
		{"yaml", ""},
		{"mapstructure", ""},
		{"help", ""},
		{"short", ""},
		{"enum", ""},
		{"doc", ""},
		{"form", ""},
	}
	for _, tt := range tests {
		t.Run(tt.written, func(t *testing.T) {
			meant, ok := gowalker.MisspeltTagKey(tt.written, tagKeys)
			assert.Equal(t, tt.meant, meant)
			assert.Equal(t, tt.meant != "", ok)
		})
	}
}
