package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	vault "github.com/hashicorp/vault/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/examples/cookbook/internal/runtest"
	"github.com/ashtonian/pkg/config/examples/cookbook/internal/servicetest"
)

// vaultServer is a test's own secret on a real Vault, and the root token's
// client that writes it.
type vaultServer struct {
	admin     *vault.Client
	address   string
	path      string
	policy    string
	tokenFile string
}

// newVaultServer names a secret on the Vault COOKBOOK_VAULT_ADDR names, which
// has a KV v2 engine at secret/, and a policy that may read only that secret.
func newVaultServer(t *testing.T) *vaultServer {
	t.Helper()
	address := servicetest.Variable(t, "COOKBOOK_VAULT_ADDR")
	rootToken := servicetest.Variable(t, "COOKBOOK_VAULT_TOKEN")
	settings := vault.DefaultConfig()
	settings.Address = address
	settings.Timeout = 10 * time.Second
	admin, err := vault.NewClient(settings)
	require.NoError(t, err)
	admin.SetToken(rootToken)

	name := "cookbook-" + strings.ToLower(rand.Text())
	s := &vaultServer{admin: admin, address: address, path: name, policy: name, tokenFile: filepath.Join(t.TempDir(), "token")}
	rules := fmt.Sprintf("path %q { capabilities = [\"read\"] }", "secret/data/"+s.path)
	require.NoError(t, admin.Sys().PutPolicyWithContext(t.Context(), s.policy, rules))
	t.Cleanup(func() {
		// The test's context is already cancelled when cleanups run.
		ctx := context.Background()
		assert.NoError(t, admin.KVv2("secret").DeleteMetadata(ctx, s.path))
		assert.NoError(t, admin.Sys().DeletePolicyWithContext(ctx, s.policy))
	})
	return s
}

// put writes a new version of the secret.
func (s *vaultServer) put(t *testing.T, password string) {
	t.Helper()
	_, err := s.admin.KVv2("secret").Put(t.Context(), s.path, map[string]any{"db.password": password, "signing_key": "k1"})
	require.NoError(t, err)
}

// logIn writes a new token to the sink file, as the Agent does when it logs
// in, and returns it.
func (s *vaultServer) logIn(t *testing.T) string {
	t.Helper()
	login, err := s.admin.Auth().Token().CreateWithContext(t.Context(), &vault.TokenCreateRequest{Policies: []string{s.policy}, TTL: "10m"})
	require.NoError(t, err)
	token := login.Auth.ClientToken
	require.NoError(t, os.WriteFile(s.tokenFile, []byte(token+"\n"), 0o600))
	return token
}

// What the fake imitates, on a real Vault: a new version, a deleted one and a
// revoked token.
func TestVaultServer(t *testing.T) {
	server := newVaultServer(t)
	server.put(t, "SECRET_ONE")
	token := server.logIn(t)
	var boot BootConfig
	boot.Vault.Address, boot.Vault.TokenFile, boot.Vault.Timeout = server.address, server.tokenFile, 10*time.Second
	boot.Vault.Mount, boot.Vault.Path = "secret", server.path
	r := newRecipe(t, &boot)
	assert.Equal(t, "SECRET_ONE", r.Config().DB.Password)

	server.put(t, "SECRET_TWO")
	_, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "SECRET_TWO", r.Config().DB.Password)

	require.NoError(t, server.admin.KVv2("secret").Delete(t.Context(), server.path))
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrSource)
	require.ErrorContains(t, err, "is deleted")
	assert.Equal(t, "SECRET_TWO", r.Config().DB.Password, "a soft-deleted secret keeps the last config")

	server.put(t, "SECRET_THREE")
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "SECRET_THREE", r.Config().DB.Password)

	require.NoError(t, server.admin.Auth().Token().RevokeTreeWithContext(t.Context(), token))
	server.put(t, "SECRET_FOUR")
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrSource, "a revoked token is refused")
	assert.NotContains(t, err.Error(), token)
	assert.Equal(t, "SECRET_THREE", r.Config().DB.Password)

	server.logIn(t)
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "SECRET_FOUR", r.Config().DB.Password, "the next load uses the token the Agent wrote")
}

func TestRun(t *testing.T) {
	server := newVaultServer(t)
	server.put(t, "SECRET_ONE")
	server.logIn(t)
	t.Setenv("BOOT_VAULT_ADDRESS", server.address)
	t.Setenv("BOOT_VAULT_TOKEN_FILE", server.tokenFile)
	t.Setenv("BOOT_VAULT_PATH", server.path)
	t.Setenv("APP_DB_HOST", "db.internal")
	logged := runtest.Until(t, "config reloader started", run)
	assert.Contains(t, logged, `"msg":"running","db_host":"db.internal"`)
	assert.NotContains(t, logged, "SECRET_ONE")
}
