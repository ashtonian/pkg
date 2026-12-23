// Command kubernetes takes its settings from a ConfigMap and its credentials
// from a Secret, both mounted as volumes, and reloads when either changes.
// The kubelet updates a volume by swapping its ..data symlink: the file watch
// follows it for config.yaml, and the Secret provider's own watch sees it.
//
//	volumes:
//	  - name: config
//	    configMap: {name: app}        # key config.yaml
//	  - name: secrets
//	    secret: {secretName: app}     # key db.password
//	containers:
//	  - volumeMounts:                 # no subPath: a subPath mount never updates
//	      - {name: config, mountPath: /etc/app/config}
//	      - {name: secrets, mountPath: /etc/app/secrets}
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/knadh/koanf/providers/k8smount"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/reload"
)

type DBConfig struct {
	Host     string `koanf:"host" default:"localhost"`
	MaxConns int    `koanf:"max_conns" default:"25" validate:"min=1"`
	Password string `koanf:"password" validate:"required"`
}

type AppConfig struct {
	LogLevel string   `koanf:"log_level" default:"info" validate:"oneof=debug info warn error"`
	DB       DBConfig `koanf:"db"`
}

// BootConfig names the volumes' mount paths, from the BOOT_* variables.
type BootConfig struct {
	ConfigDir string `koanf:"config_dir" default:"/etc/app/config"`
	SecretDir string `koanf:"secret_dir" default:"/etc/app/secrets"`
}

// secretVolume reads every key of a mounted Secret as a key of the config:
// the Secret key db.password sets db.password.
func secretVolume(dir string) *k8smount.K8SMount {
	volume := k8smount.Provider(dir, ".", k8smount.Opt{
		TransformFunc: func(key, value string) (string, any) {
			trimmed := strings.TrimSpace(value)
			return key, trimmed
		},
	})
	return volume
}

// newReloader layers the Secret over config.yaml from the ConfigMap volume
// and the environment, and watches config.yaml. A refused update is logged
// through logger, in the program's own stream.
func newReloader(ctx context.Context, configDir string, secrets *k8smount.K8SMount, logger *slog.Logger) (*reload.Reloader[AppConfig], error) {
	loader := config.NewLoader[AppConfig](
		config.WithRequiredFile(filepath.Join(configDir, "config.yaml")),
		config.WithEnvPrefix("APP"),
		config.WithOverrideProvider(secrets, nil),
		config.WithLogger(logger),
	)
	reloader, err := reload.New(ctx, loader, reload.WithFileWatch(0))
	return reloader, err
}

// watchSecrets reloads on any change to the Secret volume — a rotated value,
// or a key added later — through the provider's own watch. Any koanf
// provider with a Watch method (Consul, etcd, NATS, AppConfig) bridges the
// same way; SourceChanged coalesces a burst into one reload.
func watchSecrets(secrets *k8smount.K8SMount, reloader *reload.Reloader[AppConfig], logger *slog.Logger) error {
	err := secrets.Watch(func(_ any, err error) {
		if err != nil {
			logger.Error("secret volume watch stopped; rotations need a restart", slog.Any("error", err))
			return
		}
		reloader.SourceChanged()
	})
	return err
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	err := run(ctx, logger)
	stop()
	if err != nil {
		logger.Error("kubernetes config", slog.Any("error", err)) // names the key, never the secret
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	boot, err := config.Load[BootConfig](ctx, config.WithEnvPrefix("BOOT"), config.WithLogger(logger)) // BOOT_CONFIG_DIR, BOOT_SECRET_DIR
	if err != nil {
		return err
	}
	secrets := secretVolume(boot.SecretDir)
	reloader, err := newReloader(ctx, boot.ConfigDir, secrets, logger)
	if err != nil {
		return err
	}
	// Arm before reporting ready: a volume that cannot be watched fails here.
	err = reloader.Arm(ctx)
	if err != nil {
		return err
	}
	err = watchSecrets(secrets, reloader, logger)
	if err != nil {
		return err
	}
	defer func() {
		unwatchErr := secrets.Unwatch()
		if unwatchErr != nil {
			logger.WarnContext(ctx, "closing the secret volume watch", slog.Any("error", unwatchErr))
		}
	}()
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
