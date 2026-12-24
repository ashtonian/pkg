// Command kubernetes takes its settings from a ConfigMap and its credentials
// from a Secret, both mounted as volumes, and reloads when either changes.
// The kubelet updates a volume by swapping its ..data symlink, which the file
// watch follows for both.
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
	Host     string `config:"host" default:"localhost"`
	MaxConns int    `config:"max_conns" default:"25" validate:"min=1"`
	Password string `config:"password" validate:"required"`
}

type AppConfig struct {
	LogLevel string   `config:"log_level" default:"info" validate:"oneof=debug info warn error"`
	DB       DBConfig `config:"db"`
}

// BootConfig names the volumes' mount paths, from the BOOT_* variables.
type BootConfig struct {
	ConfigDir string `config:"config_dir" default:"/etc/app/config"`
	SecretDir string `config:"secret_dir" default:"/etc/app/secrets"`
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
// and the environment, and watches both volumes: config.yaml as the loader's
// file, and the Secret's directory for a rotated value or a key added later.
// A refused update is logged through logger, in the program's own stream.
func newReloader(ctx context.Context, boot *BootConfig, logger *slog.Logger) (*reload.Reloader[AppConfig], error) {
	loader := config.NewLoader[AppConfig](
		config.WithRequiredFile(filepath.Join(boot.ConfigDir, "config.yaml")),
		config.WithEnvPrefix("APP"),
		config.WithOverrideProvider(secretVolume(boot.SecretDir), nil),
		config.WithLogger(logger),
	)
	reloader, err := reload.New(ctx, loader, logger,
		reload.WithFileWatch(0),
		reload.WithWatchedFiles(boot.SecretDir),
	)
	return reloader, err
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
	reloader, err := newReloader(ctx, boot, logger)
	if err != nil {
		return err
	}
	// Arm before reporting ready: a volume that cannot be watched fails here,
	// and Run reloads if one changed since the first load.
	err = reloader.Arm(ctx)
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
