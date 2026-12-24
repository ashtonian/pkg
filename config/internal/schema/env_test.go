package schema

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A variable under the prefix is a key's, unmatched or empty; one under
// neither the prefix nor an env tag is none of them.
func TestEnvSchema_ReadSortsVariables(t *testing.T) {
	type cfg struct {
		Host string `config:"host"`
		Port int    `config:"port" env:"PORT"`
	}
	s := NewEnv(FieldsOf(reflect.TypeFor[cfg]()), []string{"APP"})
	in, err := s.Read([]string{"APP_HOST=h", "APP_HOTS=typo", "OTHER_HOST=x", "APP_NOEQUALS", "APP_PORT=", "PORT=", "APP_PROT=", "OTHER_PORT="})
	require.NoError(t, err)
	assert.Equal(t, EnvInput{
		Values:    map[string]any{"host": "h"},
		From:      map[string]EnvVariable{"host": {Name: "APP_HOST", Prefix: "APP"}},
		Unmatched: []string{"APP_HOTS"},
		Empty:     []string{"APP_PORT", "PORT", "APP_PROT"},
	}, in)
}
