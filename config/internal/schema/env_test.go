package schema

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnvSchema_ReadReportsUnmatched(t *testing.T) {
	type cfg struct {
		Host string `koanf:"host"`
	}
	s := NewEnv(FieldsOf(reflect.TypeFor[cfg]()), []string{"APP"})
	values, from, unmatched, err := s.Read([]string{"APP_HOST=h", "APP_HOTS=typo", "OTHER_HOST=x", "APP_NOEQUALS"})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"host": "h"}, values)
	assert.Equal(t, map[string]EnvVariable{"host": {Name: "APP_HOST", Prefix: "APP"}}, from)
	assert.Equal(t, []string{"APP_HOTS"}, unmatched)
}
