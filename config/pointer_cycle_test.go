package config_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/reload"
)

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
