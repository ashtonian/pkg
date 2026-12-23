package config

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiagnose(t *testing.T) {
	assert.Nil(t, Diagnose(nil))
	tests := []struct {
		err  error
		kind string
	}{
		{ErrValidation, KindValidation},
		{ErrFileRead, KindFileRead},
		{ErrFileParse, KindFileParse},
		{ErrSource, KindSource},
		{ErrSecretProvider, KindSecretProvider},
		{ErrPostLoad, KindPostLoad},
		{ErrSchema, KindSchema},
		{ErrKey, KindKey},
		{ErrOption, KindOption},
		{ErrReloadInProgress, KindUnknown},
		{errors.New("other"), KindUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.kind, func(t *testing.T) {
			err := fmt.Errorf("%w: %w", ErrReload, fmt.Errorf("loading: %w", tt.err))
			p := Diagnose(err)
			require.NotNil(t, p)
			assert.Equal(t, tt.kind, p.Kind)
			assert.Equal(t, err.Error(), p.Message)
		})
	}
}
