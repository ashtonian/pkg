package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
)

// fakeVault serves one KV v2 secret as Vault's read endpoint does, to the
// one token it accepts.
type fakeVault struct {
	mu    sync.Mutex
	token string
	data  map[string]any
}

func (f *fakeVault) set(data map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data = data
}

// rotate makes token the only one accepted, as Vault does once the Agent
// has logged in again and the old token has expired.
func (f *fakeVault) rotate(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.token = token
}

func (f *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	token := r.Header.Get("X-Vault-Token")
	if r.URL.Path != "/v1/secret/data/app" || token != f.token {
		http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{"data": f.data, "metadata": map[string]any{"version": 1}},
	})
}

func TestVaultSecret(t *testing.T) {
	store := &fakeVault{token: "t0ken", data: map[string]any{"db.password": "SECRET_ONE", "signing_key": "k1"}}
	server := httptest.NewServer(store)
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("t0ken\n"), 0o600))
	var boot BootConfig
	boot.Vault.Address, boot.Vault.TokenFile, boot.Vault.Path, boot.Vault.Timeout = server.URL, tokenFile, "secret/data/app", time.Second
	secret, err := vaultSecret(&boot)
	require.NoError(t, err)

	r, err := newReloader(t.Context(), secret, time.Hour, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(t.Context()) })
	assert.Equal(t, "SECRET_ONE", r.Config().DB.Password)
	assert.Equal(t, "k1", r.Config().SigningKey)

	store.set(map[string]any{"db.password": "SECRET_TWO", "signing_key": "k1"})
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "SECRET_TWO", r.Config().DB.Password)

	store.set(map[string]any{"db.password": "SECRET_TWO", "signing_kye": "k2"})
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrValidation, "a key naming no field fails the load")
	assert.Contains(t, err.Error(), "signing_kye")
	assert.NotContains(t, err.Error(), "SECRET_TWO")
	assert.Equal(t, "k1", r.Config().SigningKey)
}

// The token is read from the Agent's sink file on every load: once Vault
// accepts only a new token, loads fail and keep the last config until the
// Agent writes it, and the next load uses it.
func TestVaultSecret_ReadsTheAgentsTokenOnEveryLoad(t *testing.T) {
	store := &fakeVault{token: "t0ken", data: map[string]any{"db.password": "SECRET_ONE", "signing_key": "k1"}}
	server := httptest.NewServer(store)
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("t0ken\n"), 0o600))
	var boot BootConfig
	boot.Vault.Address, boot.Vault.TokenFile, boot.Vault.Path, boot.Vault.Timeout = server.URL, tokenFile, "secret/data/app", time.Second
	secret, err := vaultSecret(&boot)
	require.NoError(t, err)
	r, err := newReloader(t.Context(), secret, time.Hour, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(t.Context()) })

	store.rotate("t1ken")
	store.set(map[string]any{"db.password": "SECRET_TWO", "signing_key": "k1"})
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrSource, "the old token is refused")
	assert.NotContains(t, err.Error(), "t0ken")
	assert.Equal(t, "SECRET_ONE", r.Config().DB.Password)

	require.NoError(t, os.WriteFile(tokenFile, []byte("t1ken\n"), 0o600))
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "SECRET_TWO", r.Config().DB.Password)
}

// Every variable BootConfig reads is in the README's Run table.
func TestREADMENamesEveryBootVariable(t *testing.T) {
	readme, err := os.ReadFile("../README.md")
	require.NoError(t, err)
	usage, err := inspect.Usage[BootConfig]("BOOT")
	require.NoError(t, err)
	require.NotEmpty(t, usage)
	for _, u := range usage {
		assert.Contains(t, string(readme), "`"+u.Env+"`", "the README's table names no %s", u.Env)
	}
}
