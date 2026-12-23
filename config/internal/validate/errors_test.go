package validate

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParentNamespace(t *testing.T) {
	tests := []struct {
		ns, want string
		ok       bool
	}{
		{"Config.DB.Port", "Config.DB", true},
		{"Config.Hosts[1]", "Config", true},
		{"Config.Named[a.b].Port", "Config.Named[a.b]", true},
		{"Config", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.ns, func(t *testing.T) {
			got, ok := parentNamespace(tt.ns)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}
