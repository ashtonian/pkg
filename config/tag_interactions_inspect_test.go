package config_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/redact"
)

func TestTags_ReloadDiffAndApplier(t *testing.T) {
	type Embedded struct {
		Hosts []string `koanf:"hosts" alias:"old" sep:";" default:"a;b" env:"HOSTS"`
	}
	type cfg struct {
		Embedded  `koanf:",squash"`
		MaxTokens int `koanf:"max_tokens" sensitive:"false" default:"10" example:"20"`
	}
	var value = "c;d"
	var applied []string
	fail := true
	r, err := config.NewReloader[cfg](t.Context(), []config.Option{config.WithEnvPrefix("APP"), config.WithEnviron(func() []string {
		values := []string{"HOSTS=" + value}
		return values
	})}, config.WithProvenance(), config.WithApplier(config.Applier[cfg]{Name: "hosts", Prefixes: []string{"hosts"}, Apply: func(_ context.Context, ev config.ApplyEvent[cfg]) (config.ApplyResult, error) {
		if fail {
			fail = false
			err := errors.New("retry")
			return config.ApplyResult{}, err
		}
		applied = append([]string(nil), ev.Desired.Hosts...)
		return config.ApplyResult{}, nil
	}}))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Stop(context.Background())) })
	value = "e;f"
	result, err := r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrApply)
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
