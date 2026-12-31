package reload

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// A reload that fails on a sensitive field reports the same withheld error,
// so neither the reload error callback nor the log sees the value.
func TestReload_DecodeErrorWithholdsSensitiveValues(t *testing.T) {
	type cfg struct {
		Token time.Time `config:"token" sensitive:"true"`
	}
	t.Setenv("DECODE_TOKEN", "2026-10-13T00:00:00Z")
	var reported []error
	loader := config.NewLoader[cfg](config.WithEnvPrefix("DECODE"), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithOnError(func(_ context.Context, _ string, err error) { reported = append(reported, err) }))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(t.Context()) })

	t.Setenv("DECODE_TOKEN", configtest.LeakedSecret)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrFailed)
	assert.NotContains(t, err.Error(), configtest.LeakedSecret)
	require.Len(t, reported, 1)
	assert.NotContains(t, reported[0].Error(), configtest.LeakedSecret)
	require.NotErrorIs(t, err, ErrInProgress)
}
