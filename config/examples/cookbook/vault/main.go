// Command vault layers a HashiCorp Vault KV v2 secret over its config file
// and environment through koanf's Vault provider, and reads it again on a
// poll so a rotated value reaches the process. Each key of the secret is a
// key of the config — db.password sets db.password — and one naming no key
// fails the load, so a typo in Vault never goes unnoticed. The token is the
// one a Vault Agent sidecar writes to its sink file, read on every load.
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

	"github.com/knadh/koanf/providers/vault/v2"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/reload"
)

type DBConfig struct {
	Host     string `koanf:"host" default:"localhost"`
	Password string `koanf:"password" validate:"required"`
}

type AppConfig struct {
	DB         DBConfig `koanf:"db"`
	SigningKey string   `koanf:"signing_key" validate:"required"`
}

// BootConfig is what the process needs before it can reach Vault, from the
// BOOT_VAULT_* variables. TokenFile is the sink file of a Vault Agent's
// auto-auth, which the Agent keeps renewed and replaces after it logs in
// again.
type BootConfig struct {
	Vault struct {
		Address   string        `koanf:"address" default:"https://vault.internal:8200" validate:"url"`
		TokenFile string        `koanf:"token_file" validate:"required"`
		Path      string        `koanf:"path" default:"secret/data/app"`
		Timeout   time.Duration `koanf:"timeout" default:"5s" validate:"min=1ms"`
		Poll      time.Duration `koanf:"poll" default:"5m" validate:"min=1s"`
	} `koanf:"vault"`
}

// vaultSecret reads the KV v2 secret at boot.Vault.Path on every load: its
// data, not its metadata, each key split on "." into the config's tree. The
// Vault provider holds the token it is built with, and the Agent writes a
// new one once the old one reaches its maximum TTL, so each load reads the
// sink file and builds the provider with what it holds now.
func vaultSecret(boot *BootConfig) (config.ContextProvider, error) {
	// The provider's Read takes no context; boot.Vault.Timeout bounds it.
	read := func(context.Context) (map[string]any, error) {
		token, err := os.ReadFile(boot.Vault.TokenFile)
		if err != nil {
			err = fmt.Errorf("reading the Vault token: %w", err)
			return nil, err
		}
		source, err := vault.Provider(vault.Config{
			Address:     boot.Vault.Address,
			Token:       strings.TrimSpace(string(token)),
			Path:        boot.Vault.Path,
			Timeout:     boot.Vault.Timeout,
			ExcludeMeta: true,
		})
		if err != nil {
			return nil, err
		}
		secret, err := source.Read()
		return secret, err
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
	reloader, err := reload.New(ctx, loader, reload.WithPollInterval(poll))
	return reloader, err
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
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
	secret, err := vaultSecret(boot)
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
