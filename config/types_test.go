package config_test

import (
	"bytes"
	"context"
	"reflect"
	"testing"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/reload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type pointedCfg struct {
	Port int `config:"port" default:"8080" validate:"min=1"`
}

// Every function whose type parameter is the config type refuses a pointer
// to one, naming the type to pass.
func TestPointerConfigTypeIsRefused(t *testing.T) {
	const want = "*config_test.pointedCfg is a pointer; use the struct type config_test.pointedCfg"
	cfg := &pointedCfg{Port: 1}
	discard := inspect.WithWriter(&bytes.Buffer{})
	load := func(ctx context.Context, opts ...config.Option) error {
		_, err := config.Load[pointedCfg](ctx, opts...)
		return err
	}
	reloader := func(ctx context.Context, opts ...reload.Option) error {
		_, err := reload.New(ctx, config.NewLoader[pointedCfg](), configtest.DiscardLogger(), opts...)
		return err
	}
	for name, run := range map[string]func(context.Context) error{
		"Load": func(ctx context.Context) error { _, err := config.Load[*pointedCfg](ctx); return err },
		"Load, not validating": func(ctx context.Context) error {
			_, err := config.Load[*pointedCfg](ctx, config.WithSkipValidation())
			return err
		},
		"Load, its hook for the struct": func(ctx context.Context) error {
			hook := config.WithPostLoad(func(context.Context, *pointedCfg) error { return nil })
			_, err := config.Load[*pointedCfg](ctx, hook)
			return err
		},
		"LoadSnapshot": func(ctx context.Context) error { _, err := config.LoadSnapshot[*pointedCfg](ctx); return err },
		"Decode":       func(ctx context.Context) error { _, err := config.Decode[*pointedCfg](ctx, nil); return err },
		"NewLoader": func(ctx context.Context) error {
			_, err := config.NewLoader[*pointedCfg]().Load(ctx)
			return err
		},
		"CheckKey": func(ctx context.Context) error {
			err := config.CheckKey[*pointedCfg](ctx, "port", 1)
			return err
		},
		"DecodeKey":     func(ctx context.Context) error { _, err := config.DecodeKey[*pointedCfg](ctx, "port", 1); return err },
		"DecodeEdits":   func(ctx context.Context) error { _, err := config.DecodeEdits(ctx, &cfg, nil); return err },
		"CanonicalKey":  func(context.Context) error { _, err := config.CanonicalKey[*pointedCfg]("port"); return err },
		"FieldsChecked": func(context.Context) error { _, err := config.FieldsChecked[*pointedCfg](); return err },
		"FieldFor":      func(context.Context) error { _, err := config.FieldFor[*pointedCfg]("port"); return err },
		"Diff":          func(context.Context) error { _, err := config.Diff(&cfg, &cfg); return err },
		"KeyOf":         func(context.Context) error { _, err := config.KeyOf(&cfg, &cfg.Port); return err },
		"KeyOfValue": func(context.Context) error {
			_, err := config.KeyOfValue(&cfg, reflect.ValueOf(cfg).Elem().Field(0))
			return err
		},
		"MatchFields":  func(context.Context) error { _, err := config.MatchFields(&cfg, nil); return err },
		"MatchTargets": func(context.Context) error { _, err := config.MatchTargets(&cfg, nil); return err },
		"WithKeysOf": func(ctx context.Context) error {
			err := load(ctx, config.WithKeysOf[*pointedCfg]())
			return err
		},
		"WithVariablesOf": func(ctx context.Context) error {
			err := load(ctx, config.WithVariablesOf[*pointedCfg]("APP"))
			return err
		},
		"WithPostLoad": func(ctx context.Context) error {
			err := load(ctx, config.WithPostLoad(func(context.Context, **pointedCfg) error { return nil }))
			return err
		},
		"inspect.Usage":         func(context.Context) error { _, err := inspect.Usage[*pointedCfg](); return err },
		"inspect.PrintUsage":    func(context.Context) error { err := inspect.PrintUsage[*pointedCfg]("APP", discard); return err },
		"inspect.PrintTemplate": func(context.Context) error { err := inspect.PrintTemplate[*pointedCfg]("APP", discard); return err },
		"inspect.JSONSchema":    func(context.Context) error { _, err := inspect.JSONSchema[*pointedCfg](); return err },
		"inspect.PrintExplain": func(context.Context) error {
			err := inspect.PrintExplain(&cfg, map[string]config.Origin{}, discard)
			return err
		},
		"reload.New": func(ctx context.Context) error {
			_, err := reload.New(ctx, config.NewLoader[*pointedCfg](), configtest.DiscardLogger())
			return err
		},
		"reload.NewFunc": func(ctx context.Context) error {
			loaded := &cfg
			_, err := reload.NewFunc(ctx, func(context.Context) (**pointedCfg, error) { return loaded, nil }, configtest.DiscardLogger())
			return err
		},
		"reload.WithApplier": func(ctx context.Context) error {
			apply := func(context.Context, reload.ApplyEvent[*pointedCfg]) (reload.ApplyResult, error) {
				return reload.ApplyResult{}, nil
			}
			err := reloader(ctx, reload.WithApplier(reload.Applier[*pointedCfg]{Name: "port", Prefixes: []string{"port"}, Apply: apply}))
			return err
		},
		"reload.WithOnSuccess": func(ctx context.Context) error {
			err := reloader(ctx, reload.WithOnSuccess(func(context.Context, reload.Event[*pointedCfg]) {}))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := run(t.Context())
			require.ErrorIs(t, err, config.ErrSchema)
			assert.Contains(t, err.Error(), want)
		})
	}

	// These two return no error: the type has no fields, as any type a load
	// refuses has none, and FieldsChecked says why.
	assert.Empty(t, config.Fields[*pointedCfg]())
	assert.Empty(t, config.DefaultsFromTags[*pointedCfg]())
	assert.Len(t, config.Fields[pointedCfg](), 1)
	assert.Equal(t, map[string]any{"port": "8080"}, config.DefaultsFromTags[pointedCfg]())
}

// A type that is no struct, behind a pointer or not, keeps its own message.
func TestConfigTypeThatIsNoStruct(t *testing.T) {
	_, err := config.Load[int](t.Context())
	require.EqualError(t, err, "loading config: invalid configuration schema: int is not a struct")
	_, err = config.Load[*int](t.Context())
	require.EqualError(t, err, "loading config: invalid configuration schema: *int is not a struct")
	_, err = config.Load[**pointedCfg](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "**config_test.pointedCfg is a pointer; use the struct type config_test.pointedCfg")
}

// selfPointer points at itself; loopA and loopB point at each other. Neither
// chain of pointer types ever reaches a type that is not a pointer.
type (
	selfPointer *selfPointer
	loopA       *loopB
	loopB       *loopA
)

type selfPointerCfg struct {
	Name   string        `config:"name"`
	Skip   selfPointer   `config:"-"`
	Keyed  selfPointer   `config:"keyed"`
	Into   *selfPointer  `config:"-"`
	Mutual loopA         `config:"-"`
	Dived  []selfPointer `config:"dived" validate:"dive"`
}

// Every walk over a type ends where its pointer chain loops back on itself:
// the validator's rule pre-check, decoding, key checks and the generators.
// A walk that followed such a chain would never return, and the pre-check
// would block every later load of the type behind it.
func TestPointerCycle_WalksEnd(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(ctx context.Context) error
	}{
		{"Decode", func(ctx context.Context) error {
			got, err := config.Decode[selfPointerCfg](ctx, map[string]any{"name": "x"})
			if err == nil {
				assert.Equal(t, "x", got.Name)
			}
			return err
		}},
		{"Load again", func(ctx context.Context) error { _, err := config.Load[selfPointerCfg](ctx); return err }},
		{"CheckKey", func(ctx context.Context) error {
			err := config.CheckKey[selfPointerCfg](ctx, "name", "y")
			return err
		}},
		{"reload.New", func(ctx context.Context) error {
			loader := config.NewLoader[selfPointerCfg]()
			r, err := reload.New(ctx, loader, configtest.DiscardLogger())
			if r != nil {
				require.NoError(t, r.Stop(ctx))
			}
			return err
		}},
		{"Usage", func(context.Context) error { _, err := inspect.Usage[selfPointerCfg]("APP"); return err }},
		{"JSONSchema", func(context.Context) error { _, err := inspect.JSONSchema[selfPointerCfg]("APP"); return err }},
		{"PrintEnv", func(context.Context) error {
			err := inspect.PrintEnv(&selfPointerCfg{}, "APP", inspect.WithWriter(&bytes.Buffer{}))
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, tc.run(t.Context()))
		})
	}
}

// A config value that is itself such a pointer, holding its own address,
// holds no struct: the redacting and tree views show nothing, and PrintEnv
// refuses it as it refuses any value that is not a config struct.
func TestPointerCycle_ValueThatHoldsItselfIsNotAConfig(t *testing.T) {
	var p selfPointer
	p = &p

	tree, err := inspect.Tree(p)
	require.NoError(t, err)
	assert.Empty(t, tree)
	assert.Empty(t, inspect.RedactedTree(p))

	redacted, err := inspect.RedactedMapChecked(p)
	require.NoError(t, err)
	assert.Empty(t, redacted)
	var out bytes.Buffer
	require.NoError(t, inspect.PrintRedacted(p, inspect.WithWriter(&out), inspect.WithFormat(inspect.FormatYAML)))
	assert.Empty(t, out.String())

	err = inspect.PrintEnv(p, "APP", inspect.WithWriter(&out))
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "not a struct")
}
