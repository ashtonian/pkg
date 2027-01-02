// Command awssecrets resolves its credentials from AWS Secrets Manager:
// every field tagged secret:"<ref>" is fetched through SecretsFrom on each
// load, and a poll picks up rotations. The refs name secrets relative to a
// per-environment prefix, so one config type serves every environment.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/reload"
	"github.com/ashtonian/pkg/slogx"
)

type DBConfig struct {
	Host     string `config:"host" default:"localhost"`
	User     string `config:"user" secret:"db#username"`
	Password string `config:"password" secret:"db#password" validate:"required"`
}

type AppConfig struct {
	DB         DBConfig `config:"db"`
	WebhookKey string   `config:"webhook_key" secret:"webhook-key,optional"` // a dev file may set it instead
}

// BootConfig is what the process needs before it can reach the store, from
// the BOOT_* variables.
type BootConfig struct {
	SecretPrefix  string        `config:"secret_prefix" validate:"required"` // e.g. prod/app/
	FetchTimeout  time.Duration `config:"fetch_timeout" default:"10s" validate:"min=1ms"`
	RotationCheck time.Duration `config:"rotation_check" default:"15m" validate:"min=1m"`
}

// secretValues is the part of the Secrets Manager client a fetch uses.
type secretValues interface {
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, optFns ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// fetchSecret reads the secret prefix+ref. One that does not exist is
// config.ErrSecretNotFound, so an ,optional tag leaves its field as the
// sources set it.
func fetchSecret(sm secretValues, prefix string) func(ctx context.Context, ref string) (string, error) {
	secret := func(ctx context.Context, ref string) (string, error) {
		out, err := sm.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(prefix + ref)})
		var missing *types.ResourceNotFoundException
		switch {
		case errors.As(err, &missing):
			err = fmt.Errorf("%w: %s%s", config.ErrSecretNotFound, prefix, ref)
			return "", err
		case err != nil:
			return "", err
		case out.SecretString == nil:
			err = fmt.Errorf("secret %s%s is binary; store it as a string", prefix, ref)
			return "", err
		}
		return *out.SecretString, nil
	}
	return secret
}

// newReloader resolves the secret tags over config.yaml and the environment,
// and fetches them again every rotation check. A fetch that fails is logged
// through logger, in the program's own stream, and keeps the previous config.
func newReloader(ctx context.Context, sm secretValues, boot *BootConfig, logger *slog.Logger) (*reload.Reloader[AppConfig], error) {
	loader := config.NewLoader[AppConfig](
		config.WithFile("config.yaml"),
		config.WithEnvPrefix("APP"),
		config.WithSecretPopulator(config.SecretsFrom(fetchSecret(sm, boot.SecretPrefix))),
		config.WithLogger(logger),
	)
	reloader, err := reload.New(ctx, loader, logger, reload.WithPollInterval(boot.RotationCheck))
	return reloader, err
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	logger := slogx.New(os.Stdout, new(slog.LevelVar))
	err := run(ctx, logger)
	stop()
	if err != nil {
		logger.Error("aws secrets", slog.Any("error", err)) // names the key and ref, never a value
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	boot, err := config.Load[BootConfig](ctx, config.WithEnvPrefix("BOOT"), config.WithLogger(logger)) // BOOT_SECRET_PREFIX, ...
	if err != nil {
		return err
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithHTTPClient(awshttp.NewBuildableClient().WithTimeout(boot.FetchTimeout)))
	if err != nil {
		return err
	}
	reloader, err := newReloader(ctx, secretsmanager.NewFromConfig(awsCfg), boot, logger)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- reloader.Run(ctx) }()
	logger.InfoContext(ctx, "running", slog.String("db_user", reloader.Config().DB.User))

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
