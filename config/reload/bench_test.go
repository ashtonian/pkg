package reload

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"

	"github.com/knadh/koanf/providers/confmap"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

func benchGatewayOptions(hooks ...func(context.Context, *configtest.BenchGateway) error) []config.Option {
	opts := []config.Option{
		config.WithBaseProvider(confmap.Provider(configtest.BenchRoutes(configtest.BenchRouteName), ""), nil),
		config.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		config.WithSkipValidation(),
		config.WithPostLoad(func(context.Context, *configtest.BenchGateway) error { return nil }),
	}
	for _, h := range hooks {
		opts = append(opts, config.WithPostLoad(h))
	}
	return opts
}

// The small fixture is a file, the environment and one post-load hook.
func benchSmallOptions(b *testing.B) []config.Option {
	file := filepath.Join(b.TempDir(), "config.yaml")
	configtest.WriteFile(b, file, "region: eu\nlabels:\n  a: '1'\n  b: '2'\ntags: [x, y, z]\nitems:\n  one: {port: 1}\n  two: {port: 2}\ndb:\n  password: p\n")
	smallOptions := []config.Option{config.WithFile(file), config.WithEnvPrefix("APP"), config.WithEnviron(func() []string { return nil }), config.WithSkipValidation(),
		config.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		config.WithPostLoad(func(context.Context, *configtest.ProvenanceConfig) error { return nil })}
	return smallOptions
}

// BenchmarkReload measures an unchanged reload — a poll that finds nothing
// to do — with provenance, an applier owning the bulk of the config, both,
// or neither.
func BenchmarkReload(b *testing.B) {
	b.Run("small", func(b *testing.B) { benchReload[configtest.ProvenanceConfig](b, benchSmallOptions(b), "items") })
	b.Run("large", func(b *testing.B) { benchReload[configtest.BenchGateway](b, benchGatewayOptions(), "routes") })
}

func benchReload[T any](b *testing.B, opts []config.Option, owned string) {
	for _, mode := range []string{"plain", "provenance", "applier", "both"} {
		b.Run(mode, func(b *testing.B) {
			loadOpts := slices.Clone(opts)
			if mode == "provenance" || mode == "both" {
				loadOpts = append(loadOpts, config.WithProvenance())
			}
			var ro []Option
			if mode == "applier" || mode == "both" {
				ro = append(ro, WithApplier(Applier[T]{Name: "owner", Prefixes: []string{owned},
					Apply: func(context.Context, ApplyEvent[T]) (ApplyResult, error) { return ApplyResult{}, nil }}))
			}
			loader := config.NewLoader[T](loadOpts...)
			r, err := New(context.Background(), loader, ro...)
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = r.Stop(context.Background()) }()
			for b.Loop() {
				_, err = r.Reload(context.Background())
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
