package reload

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/redact"
)

func TestTags_ReloadDiffAndApplier(t *testing.T) {
	type Embedded struct {
		Hosts []string `config:"hosts" alias:"old" sep:";" default:"a;b" env:"HOSTS"`
	}
	type cfg struct {
		Embedded  `config:",squash"`
		MaxTokens int `config:"max_tokens" sensitive:"false" default:"10" example:"20"`
	}
	var value = "c;d"
	var applied []string
	fail := true
	loader := config.NewLoader[cfg](config.WithEnvPrefix("APP"), config.WithEnviron(func() []string {
		values := []string{"HOSTS=" + value}
		return values
	}), config.WithProvenance())
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithApplier(Applier[cfg]{Name: "hosts", Prefixes: []string{"hosts"}, Apply: func(_ context.Context, ev ApplyEvent[cfg]) (ApplyResult, error) {
		if fail {
			fail = false
			err := errors.New("retry")
			return ApplyResult{}, err
		}
		applied = append([]string(nil), ev.Desired.Hosts...)
		return ApplyResult{}, nil
	}}))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Stop(context.Background())) })
	value = "e;f"
	result, err := r.Reload(t.Context())
	require.ErrorIs(t, err, ErrApply)
	assert.Equal(t, []string{"e", "f"}, result.Snapshot.Config.Hosts)
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"e", "f"}, applied)
	snap := r.Snapshot()
	assert.Equal(t, config.Source{Kind: config.SourceEnv, Name: "HOSTS"}, snap.Provenance["hosts[0]"].Input)
	var out bytes.Buffer
	require.NoError(t, inspect.PrintExplain(snap.Config, snap.Provenance, inspect.WithWriter(&out)))
	assert.NotContains(t, out.String(), redact.Placeholder)
}
