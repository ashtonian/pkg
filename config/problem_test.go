package config_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/reload"
)

func TestDiagnose(t *testing.T) {
	assert.Nil(t, config.Diagnose(nil))
	tests := []struct {
		err  error
		kind string
	}{
		{config.ErrValidation, config.KindValidation},
		{config.ErrFileRead, config.KindFileRead},
		{config.ErrFileParse, config.KindFileParse},
		{config.ErrSource, config.KindSource},
		{config.ErrSecretProvider, config.KindSecretProvider},
		{config.ErrPostLoad, config.KindPostLoad},
		{config.ErrSchema, config.KindSchema},
		{config.ErrKey, config.KindKey},
		{config.ErrOption, config.KindOption},
		{reload.ErrApply, config.KindApply},
		{reload.ErrInProgress, config.KindUnknown},
		{errors.New("other"), config.KindUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.kind, func(t *testing.T) {
			err := fmt.Errorf("%w: %w", reload.ErrFailed, fmt.Errorf("loading: %w", tt.err))
			p := config.Diagnose(err)
			require.NotNil(t, p)
			assert.Equal(t, tt.kind, p.Kind)
			assert.Equal(t, err.Error(), p.Message)
		})
	}
}
