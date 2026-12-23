package reload

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
)

// The categories are distinct sentinels, and the two reload refusals are not
// reload failures: a single-flight skip must not read as a failure.
func TestErrors_AreDistinctSentinels(t *testing.T) {
	all := []error{
		config.ErrValidation, config.ErrFileRead, config.ErrFileParse, config.ErrSecretProvider, config.ErrPostLoad,
		config.ErrSource, ErrFailed, ErrInProgress, ErrStopped, ErrRunning,
	}
	for i, a := range all {
		for j, b := range all {
			if i != j && errors.Is(a, b) {
				t.Errorf("%v matches %v", a, b)
			}
		}
	}
}

func TestReload_InProgressIsDistinctFromFailure(t *testing.T) {
	require.NotErrorIs(t, ErrInProgress, ErrFailed)
	require.NotErrorIs(t, ErrFailed, ErrInProgress)
}

func TestErrFailed_IsSentinel(t *testing.T) {
	assert.NotEmpty(t, ErrFailed.Error())
	wrapped := fmt.Errorf("%w: something failed", ErrFailed)
	require.ErrorIs(t, wrapped, ErrFailed)
}
