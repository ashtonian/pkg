// Command vault layers a HashiCorp Vault KV v2 secret over its config file
// and environment through Vault's Go client, and reads it again on a poll so
// a rotated value reaches the process. Each key of the secret is a key of the
// config — db.password sets db.password — and one naming no key fails the
// load, so a typo in Vault never goes unnoticed; so does a deleted secret, and
// the last config stays live. The token is the one a Vault Agent sidecar
// writes to its sink file, read on every load.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	vault "github.com/hashicorp/vault/api"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/reload"
	"github.com/ashtonian/pkg/slogx"
)

type DBConfig struct {
	Host     string `config:"host" default:"localhost"`
	Password string `config:"password" validate:"required"`
}

type AppConfig struct {
	DB         DBConfig `config:"db"`
	SigningKey string   `config:"signing_key" validate:"required"`
}

// BootConfig is what the process needs before it can reach Vault, from the
// BOOT_VAULT_* variables. TokenFile is the sink file of a Vault Agent's
// auto-auth, which the Agent keeps renewed and replaces after it logs in
// again.
type BootConfig struct {
	Vault struct {
		Address   string        `config:"address" default:"https://vault.internal:8200" validate:"url"`
		TokenFile string        `config:"token_file" validate:"required"`
		Mount     string        `config:"mount" default:"secret"`
		Path      string        `config:"path" default:"app"`
		Timeout   time.Duration `config:"timeout" default:"5s" validate:"min=1ms"`
		Poll      time.Duration `config:"poll" default:"5m" validate:"min=1s"`
	} `config:"vault"`
}

// newVaultClient is the client every load reads through. Vault's own VAULT_*
// variables set what BootConfig does not, such as VAULT_CACERT and
// VAULT_NAMESPACE.
func newVaultClient(boot *BootConfig) (*vault.Client, error) {
	settings := vault.DefaultConfig()
	settings.Address = boot.Vault.Address
	settings.Timeout = boot.Vault.Timeout
	client, err := vault.NewClient(settings)
	return client, err
}

// vaultSecret reads the latest version of the KV v2 secret on every load,
// each key split on "." into the config's tree. The Agent writes a new token
// once the old one reaches its maximum TTL, so each load reads the sink file
// and gives the client what it holds now.
func vaultSecret(client *vault.Client, boot *BootConfig) (config.ContextProvider, error) {
	kv := client.KVv2(boot.Vault.Mount)
	read := func(ctx context.Context) (map[string]any, error) {
		token, err := os.ReadFile(boot.Vault.TokenFile)
		if err != nil {
			err = fmt.Errorf("reading the Vault token: %w", err)
			return nil, err
		}
		client.SetToken(strings.TrimSpace(string(token)))
		secret, err := kv.Get(ctx, boot.Vault.Path)
		if err != nil {
			return nil, err
		}
		// A deleted version has metadata and no data. Read as an empty source,
		// it would set every key back to its default.
		if secret.Data == nil {
			err = fmt.Errorf("the latest version of the Vault secret %s/%s is deleted", boot.Vault.Mount, boot.Vault.Path)
			return nil, err
		}
		return secret.Data, nil
	}
	provider, err := config.NewMapProvider(read, ".")
	return provider, err
}

// newReloader layers the secret over config.yaml and the environment, and
// reads it again every poll. A refused reload is logged through logger, in
// the program's own stream.
func newReloader(ctx context.Context, secret config.ContextProvider, poll time.Duration, logger *slog.Logger) (*reload.Reloader[AppConfig], error) {
	loader := config.NewLoader[AppConfig](
		config.WithFile("config.yaml"),
		config.WithEnvPrefix("APP"),
		config.WithOverrideProvider(secret, nil),
		config.WithLogger(logger),
	)
	reloader, err := reload.New(ctx, loader, logger, reload.WithPollInterval(poll))
	return reloader, err
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	logger := slogx.New(os.Stdout, new(slog.LevelVar))
	err := run(ctx, logger)
	stop()
	if err != nil {
		logger.Error("vault config", slog.Any("error", err))
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	boot, err := config.Load[BootConfig](ctx, config.WithEnvPrefix("BOOT"), config.WithLogger(logger)) // BOOT_VAULT_TOKEN_FILE, ...
	if err != nil {
		return err
	}
	client, err := newVaultClient(boot)
	if err != nil {
		return err
	}
	secret, err := vaultSecret(client, boot)
	if err != nil {
		return err
	}
	reloader, err := newReloader(ctx, secret, boot.Vault.Poll, logger)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- reloader.Run(ctx) }()
	logger.InfoContext(ctx, "running", slog.String("db_host", reloader.Config().DB.Host))

	<-ctx.Done()
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err = reloader.Stop(stopCtx)
	if err != nil {
		return err
	}
	err = <-done
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
