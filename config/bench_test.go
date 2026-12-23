package config

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/knadh/koanf/providers/confmap"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

// benchPortGateway is the route table keyed by port, so each entry's key is
// read and named through its key type's codec.
type benchPortGateway struct {
	Name   string                        `koanf:"name" default:"gateway"`
	Routes map[int]configtest.BenchRoute `koanf:"routes"`
}

func benchRoutePort(i int) string {
	routePort := strconv.Itoa(8000 + i)
	return routePort
}

func benchGatewayOptions(hooks ...func(context.Context, *configtest.BenchGateway) error) []Option {
	opts := []Option{
		WithBaseProvider(confmap.Provider(configtest.BenchRoutes(configtest.BenchRouteName), ""), nil),
		WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		WithSkipValidation(),
		WithPostLoad(func(context.Context, *configtest.BenchGateway) error { return nil }),
	}
	for _, h := range hooks {
		opts = append(opts, WithPostLoad(h))
	}
	return opts
}

func benchPortGatewayOptions() []Option {
	opts := []Option{
		WithBaseProvider(confmap.Provider(configtest.BenchRoutes(benchRoutePort), ""), nil),
		WithLogger(slog.New(slog.DiscardHandler)),
		WithSkipValidation(),
	}
	return opts
}

// The small fixture is a file, the environment and one post-load hook.
func benchSmallOptions(b *testing.B) []Option {
	file := filepath.Join(b.TempDir(), "config.yaml")
	configtest.WriteFile(b, file, "region: eu\nlabels:\n  a: '1'\n  b: '2'\ntags: [x, y, z]\nitems:\n  one: {port: 1}\n  two: {port: 2}\ndb:\n  password: p\n")
	smallOptions := []Option{WithFile(file), WithEnvPrefix("APP"), WithEnviron(func() []string { return nil }), WithSkipValidation(),
		WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		WithPostLoad(func(context.Context, *configtest.ProvenanceConfig) error { return nil })}
	return smallOptions
}

func BenchmarkLoad(b *testing.B) {
	b.Run("small", func(b *testing.B) { benchLoad[configtest.ProvenanceConfig](b, benchSmallOptions(b)) })
	b.Run("large", func(b *testing.B) { benchLoad[configtest.BenchGateway](b, benchGatewayOptions()) })
	b.Run("large-port-keyed", func(b *testing.B) { benchLoad[benchPortGateway](b, benchPortGatewayOptions()) })
	// A hook that rewrites every route's name: 256 transformed values.
	b.Run("large-transformed", func(b *testing.B) {
		benchLoad[configtest.BenchGateway](b, benchGatewayOptions(func(_ context.Context, c *configtest.BenchGateway) error {
			for k, r := range c.Routes {
				r.Name += "-normalized"
				c.Routes[k] = r
			}
			return nil
		}))
	})
}

func benchLoad[T any](b *testing.B, opts []Option) {
	b.Run("Load", func(b *testing.B) {
		for b.Loop() {
			_, err := Load[T](context.Background(), opts...)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("LoadSnapshot", func(b *testing.B) {
		for b.Loop() {
			_, err := LoadSnapshot[T](context.Background(), opts...)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkCanonicalKey resolves a key beneath an entry of a map keyed by
// strings, and of one keyed by integers, whose entry text the key's codec
// reads: as the key's own text, and spelled another way.
func BenchmarkCanonicalKey(b *testing.B) {
	b.Run("string", func(b *testing.B) { benchCanonicalKey[configtest.BenchGateway](b, `routes["route-001"].port`) })
	b.Run("int", func(b *testing.B) { benchCanonicalKey[benchPortGateway](b, `routes["8001"].port`) })
	b.Run("int-respelled", func(b *testing.B) { benchCanonicalKey[benchPortGateway](b, `routes["0x1f41"].port`) })
}

func benchCanonicalKey[T any](b *testing.B, key string) {
	b.ReportAllocs()
	for b.Loop() {
		_, err := CanonicalKey[T](key)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDiff(b *testing.B) {
	load := func() *configtest.BenchGateway {
		cfg, err := Load[configtest.BenchGateway](context.Background(), benchGatewayOptions()...)
		if err != nil {
			b.Fatal(err)
		}
		return cfg
	}
	a, c := load(), load()
	b.Run("equal", func(b *testing.B) {
		for b.Loop() {
			_, err := Diff(a, c)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	changed := load()
	for k, r := range changed.Routes {
		r.Limit++
		changed.Routes[k] = r
	}
	b.Run("every-route", func(b *testing.B) {
		for b.Loop() {
			_, err := Diff(a, changed)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
}
