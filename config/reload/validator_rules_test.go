package reload

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// A reloader whose type has an unreadable rule is never built, so nothing
// is published.
func TestDefaultValidator_ReloaderRefusesUnreadableRules(t *testing.T) {
	loader := config.NewLoader[configtest.MisspeltRuleConfig]()
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Nil(t, r)

	r, err = NewFunc(t.Context(), func(ctx context.Context) (*configtest.MisspeltRuleConfig, error) {
		loaded, loadErr := config.Load[configtest.MisspeltRuleConfig](ctx)
		return loaded, loadErr
	}, configtest.DiscardLogger())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Nil(t, r)
}

type applyBadParamCfg struct {
	Count int `config:"count" validate:"min=abc"`
}

type applyLenOnBoolCfg struct {
	On bool `config:"on" validate:"len=3"`
}

type applyOneOfOnFloatCfg struct {
	Ratio float64 `config:"ratio" validate:"oneof=1 2"`
}

type applyRequiredIfCfg struct {
	Mode  string `config:"mode"`
	Count int    `config:"count" validate:"required_if=Mode"`
}

type applyDynamicCfg struct {
	Plugin any `config:"plugin"`
}

type applyDynamicPlugin struct {
	Port int `validate:"requird"`
}

// A rule that cannot apply to its field's type panics in go-playground
// wherever validation meets it. A load, a key check and a reloader's first
// load return it as ErrSchema naming the field by key and carrying the
// validator's message.
func TestDefaultValidator_RuleThatCannotApplyIsSchemaError(t *testing.T) {
	for _, tc := range []struct {
		name string
		load func(context.Context) error
		at   string
		msg  string
	}{
		{"unparsable param", func(ctx context.Context) error {
			_, err := config.Decode[applyBadParamCfg](ctx, map[string]any{"count": 1})
			return err
		}, "count", `parsing "abc": invalid syntax`},
		{"len on a bool", func(ctx context.Context) error {
			_, err := config.Decode[applyLenOnBoolCfg](ctx, map[string]any{"on": true})
			return err
		}, "on", "Bad field type bool"},
		{"oneof on a float", func(ctx context.Context) error {
			_, err := config.Decode[applyOneOfOnFloatCfg](ctx, map[string]any{"ratio": 1.5})
			return err
		}, "ratio", "Bad field type float64"},
		{"required_if with an odd param count", func(ctx context.Context) error {
			_, err := config.Decode[applyRequiredIfCfg](ctx, map[string]any{"mode": "x"})
			return err
		}, "count", "Bad param number for required_if count"},
		{"unreadable tag beneath an interface", func(ctx context.Context) error {
			_, err := config.Load[applyDynamicCfg](ctx, config.WithPostLoad(func(_ context.Context, c *applyDynamicCfg) error {
				c.Plugin = applyDynamicPlugin{Port: 1}
				return nil
			}))
			return err
		}, "plugin", "Undefined validation function 'requird' on field 'Port'"},
		{"reloader's first load", func(ctx context.Context) error {
			loader := config.NewLoader[applyBadParamCfg](config.WithDefaults(map[string]any{"count": 1}))
			r, err := New(ctx, loader, configtest.DiscardLogger())
			assert.Nil(t, r)
			return err
		}, "count", `parsing "abc": invalid syntax`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			require.NotPanics(t, func() { err = tc.load(t.Context()) })
			require.ErrorIs(t, err, config.ErrSchema)
			require.NotErrorIs(t, err, config.ErrValidation)
			assert.Contains(t, err.Error(), "does not apply to its field at "+tc.at+": ")
			assert.Contains(t, err.Error(), tc.msg)
		})
	}
}
