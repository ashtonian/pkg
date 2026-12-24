package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An example its field cannot hold, or one on a section, is refused before
// anything loads, without quoting it.
func TestExample_Refused(t *testing.T) {
	type badType struct {
		Port int `config:"port" example:"not-a-port"`
	}
	_, err := Load[badType](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "example that does not decode into int")
	assert.NotContains(t, err.Error(), "not-a-port")

	type section struct {
		DB struct {
			Host string `config:"host"`
		} `config:"db" example:"x"`
	}
	_, err = Load[section](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "is a section")
}
