package reload

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

func changeKeys(changes []config.Change) []string {
	keys := make([]string, len(changes))
	for i, c := range changes {
		keys[i] = c.Key
	}
	return keys
}

// An applier may own exactly section[*], the keys a sensitive remain field
// collects, beside one that owns the section's fields: the two own no key
// in common. section[*] lies beneath its section, so the section turning
// nil, with its keys owned by three appliers, waits for a restart whole.
func TestApplier_OwnsExactlyASensitiveRemainField(t *testing.T) {
	src := &remainSource{cfg: configtest.RemainConfig{Vault: &configtest.RemainSecrets{Addr: "a", Paths: map[string]string{"prod_db": "s1"}}}}
	set, addr, section := &remainRecorder{}, &remainRecorder{}, &remainRecorder{}
	r := newRemainReloader(t, src, set.applier("set", "vault[*]"), addr.applier("addr", "vault.addr"), section.applier("section", "vault"))

	src.edit(func(c *configtest.RemainConfig) {
		c.Vault.Addr = "b"
		c.Vault.Paths = map[string]string{"prod_db": "s2"}
	})
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Empty(t, res.Snapshot.PendingRestart)
	require.Len(t, set.calls(), 1)
	assert.Equal(t, []string{"vault[*]"}, changeKeys(set.calls()[0].Changes))
	require.Len(t, addr.calls(), 1)
	assert.Equal(t, []string{"vault.addr"}, changeKeys(addr.calls()[0].Changes))
	assert.Empty(t, section.calls(), "both keys have a more specific owner")

	src.edit(func(c *configtest.RemainConfig) { c.Vault = nil })
	res, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"vault", "vault.addr", "vault[*]"}, changeKeys(res.Snapshot.PendingRestart))
	assert.Len(t, set.calls(), 1)
	assert.Len(t, addr.calls(), 1)
	assert.Empty(t, section.calls())
}

type liveSecrets struct {
	Addr  string            `koanf:"addr"`
	Paths map[string]string `koanf:",remain" sensitive:"true" reload:"live"`
}

type liveVaultCfg struct {
	Vault liveSecrets `koanf:"vault"`
}

// Under reload tag checks a live sensitive remain field is one live key,
// section[*], which an applier owning it or its section claims; an
// applier owning only the section's restart fields owns no live key.
func TestApplier_ReloadTagChecksClaimASensitiveRemainFieldWhole(t *testing.T) {
	load := func(context.Context) (*liveVaultCfg, error) {
		vaultCfg := &liveVaultCfg{}
		return vaultCfg, nil
	}
	apply := func(context.Context, ApplyEvent[liveVaultCfg]) (ApplyResult, error) { return ApplyResult{}, nil }
	build := func(owners ...[]string) error {
		opts := []Option{WithTagChecks(), WithLogger(configtest.DiscardLogger())}
		for _, prefixes := range owners {
			opts = append(opts, WithApplier(Applier[liveVaultCfg]{Name: prefixes[0], Prefixes: prefixes, Apply: apply}))
		}
		r, err := NewFunc(t.Context(), load, opts...)
		if err == nil {
			require.NoError(t, r.Stop(t.Context()))
		}
		return err
	}
	err := build()
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "live key vault[*] has no applier")

	assert.NoError(t, build([]string{"vault[*]"}))
	assert.NoError(t, build([]string{"vault"}))

	err = build([]string{"vault[*]"}, []string{"vault.addr"})
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), `applier "vault.addr" owns no live key`)
}

// What an applier defers at section[*] stays owed there when a later
// publication turns the section nil, which is owed at the section's own
// key: two keys, each measured from what was acknowledged, neither lost
// when the other changes.
func TestApplier_DeferredRemainChangeOutlivesItsSectionTurningNil(t *testing.T) {
	src := &remainSource{cfg: configtest.RemainConfig{Vault: &configtest.RemainSecrets{Addr: "a", Paths: map[string]string{"prod_db": "s1"}}}}
	rec := &remainRecorder{result: func(ev ApplyEvent[configtest.RemainConfig]) (ApplyResult, error) {
		result := ApplyResult{RestartKeys: changeKeys(ev.Changes)}
		return result, nil
	}}
	r := newRemainReloader(t, src, rec.applier("vault", "vault"))
	pending := func() []string {
		t.Helper()
		res, err := r.Reload(t.Context())
		require.NoError(t, err)
		keys := changeKeys(res.Snapshot.PendingRestart)
		return keys
	}

	src.edit(func(c *configtest.RemainConfig) { c.Vault.Paths = map[string]string{"prod_db": "s2"} })
	require.Equal(t, []string{"vault[*]"}, pending())

	src.edit(func(c *configtest.RemainConfig) { c.Vault = nil })
	assert.Equal(t, []string{"vault", "vault.addr", "vault[*]"}, pending(), "the section and the remain set, under distinct keys")

	src.edit(func(c *configtest.RemainConfig) {
		c.Vault = &configtest.RemainSecrets{Addr: "a", Paths: map[string]string{"prod_db": "s2"}}
	})
	assert.Equal(t, []string{"vault[*]"}, pending(), "the remain set is still measured from s1")

	src.edit(func(c *configtest.RemainConfig) {
		c.Vault = &configtest.RemainSecrets{Addr: "a", Paths: map[string]string{"prod_db": "s1"}}
	})
	assert.Empty(t, pending(), "back to what was acknowledged")
}
