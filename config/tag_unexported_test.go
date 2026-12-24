package config_test

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
)

//lint:file-ignore U1000 the unexported fields are what these configs declare

type unexportedKey struct {
	port int    `config:"port"`
	Name string `config:"name"`
}

type unexportedDefault struct {
	port int    `default:"8080"`
	Name string `config:"name"`
}

type unexportedRule struct {
	port int    `validate:"required"`
	Name string `config:"name"`
}

type unexportedInSection struct {
	Name string        `config:"name"`
	Main unexportedKey `config:"main"`
}

type unexportedInElement struct {
	Name  string          `config:"name"`
	Items []unexportedKey `config:"items"`
}

type unexportedBase struct {
	Region string `config:"region" default:"us"`
	zone   string `config:"zone"`
}

type unexportedInSquashed struct {
	unexportedBase `config:",squash"`
	Name           string `config:"name"`
}

type unexportedSection struct {
	promotedBase `config:"base"`
	Name         string `config:"name"`
}

// A tag config reads on a field decoding cannot set would be ignored, so a
// load refuses it wherever the config's structs reach the field.
func TestUnexportedField_TagIsRefused(t *testing.T) {
	data := map[string]any{"name": "svc"}
	for name, tc := range map[string]struct {
		load func() error
		want string
	}{
		"its key": {
			func() error { _, err := config.Decode[unexportedKey](t.Context(), data); return err },
			"field port of config_test.unexportedKey is tagged config",
		},
		"a default": {
			func() error { _, err := config.Decode[unexportedDefault](t.Context(), data); return err },
			"field port of config_test.unexportedDefault is tagged default",
		},
		"a rule": {
			func() error { _, err := config.Decode[unexportedRule](t.Context(), data); return err },
			"field port of config_test.unexportedRule is tagged validate",
		},
		"in a section": {
			func() error { _, err := config.Decode[unexportedInSection](t.Context(), data); return err },
			"field port of config_test.unexportedKey is tagged config",
		},
		"in a list element": {
			func() error { _, err := config.Decode[unexportedInElement](t.Context(), data); return err },
			"field port of config_test.unexportedKey is tagged config",
		},
		"in a squashed struct": {
			func() error { _, err := config.Decode[unexportedInSquashed](t.Context(), data); return err },
			"field zone of config_test.unexportedBase is tagged config",
		},
		"an embedded struct with a key": {
			func() error { _, err := config.Decode[unexportedSection](t.Context(), data); return err },
			"field promotedBase of config_test.unexportedSection is tagged config",
		},
		"by a generator": {
			func() error { _, err := inspect.Usage[unexportedKey](); return err },
			"field port of config_test.unexportedKey is tagged config",
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.load()
			require.ErrorIs(t, err, config.ErrSchema)
			assert.Contains(t, err.Error(), tc.want+", but decoding cannot set an unexported field; export it or drop the tag")
		})
	}
	assert.Len(t, config.Fields[unexportedKey](), 1, "raw inspection still lists the type's keys")
}

type promotedBase struct {
	Region string `config:"region" default:"us"`
}

type unexportedState struct {
	promotedBase `config:",squash"`
	Name         string `config:"name"`

	mu     sync.Mutex
	cached string `db:"cached"`
	state  string `config:"-"`
	checks string `config:"-" validate:"required"`
}

// An unexported field with no tag of config's, or one that says it is no
// key, is the program's own, and an embedded struct squashed is promoted.
func TestUnexportedField_WithoutATagIsIgnored(t *testing.T) {
	cfg, err := config.Decode[unexportedState](t.Context(), map[string]any{"name": "svc"})
	require.NoError(t, err)
	assert.Equal(t, "svc", cfg.Name)
	assert.Equal(t, "us", cfg.Region)
}
