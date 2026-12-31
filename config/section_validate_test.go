package config

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errRefused = errors.New("refused")

// ruled fails its own rule when Bad is set.
type ruled struct {
	Bad bool `config:"bad"`
}

func (r *ruled) check(name string, runs *[]string) error {
	*runs = append(*runs, name)
	if r.Bad {
		return errRefused
	}
	return nil
}

// sectionRuns are the Validate methods a load of sectionedConfig called. The
// tests that read it do not run in parallel.
var sectionRuns []string //nolint:gochecknoglobals // a Validate method has no other way to report that it ran

type poolSection struct {
	ruled `config:",squash"`
}

func (p *poolSection) Validate() error {
	err := p.check("pool", &sectionRuns)
	return err
}

type dbSection struct {
	ruled `config:",squash"`
	Pool  poolSection  `config:"pool"`
	Spare *poolSection `config:"spare"`
}

func (d *dbSection) Validate() error {
	err := d.check("db", &sectionRuns)
	return err
}

type routeEntry struct {
	ruled `config:",squash"`
}

// Validate has a value receiver: a map entry has no address.
func (r routeEntry) Validate() error {
	err := r.check("route", &sectionRuns)
	return err
}

type levelName string

func (l levelName) Validate() error {
	sectionRuns = append(sectionRuns, "level")
	if l == "loud" {
		return errRefused
	}
	return nil
}

// SharedSection is embedded without a key.
type SharedSection struct {
	SharedBad bool `config:"shared_bad"`
}

func (s *SharedSection) Validate() error {
	sectionRuns = append(sectionRuns, "shared")
	if s.SharedBad {
		return errRefused
	}
	return nil
}

type sectionedConfig struct {
	SharedSection `config:",squash"`
	RootBad       bool                   `config:"root_bad"`
	Level         levelName              `config:"level"`
	DB            dbSection              `config:"db"`
	Routes        []routeEntry           `config:"routes"`
	Named         map[string]*routeEntry `config:"named"`
	Tokens        map[string]routeEntry  `config:"tokens" sensitive:"true"`
	Extra         map[string]poolSection `config:",remain"`
	Held          any                    `config:"held"`
	Unkeyed       poolSection            `config:"-"`
}

func (c *sectionedConfig) Validate() error {
	sectionRuns = append(sectionRuns, "root")
	if c.RootBad {
		return errRefused
	}
	return nil
}

func TestALoadRunsEverySectionsValidate(t *testing.T) {
	entries := func(bad bool) map[string]any {
		entry := map[string]any{"bad": bad}
		return entry
	}
	tests := []struct {
		name   string
		values map[string]any
		runs   []string
		want   string
	}{
		{
			name: "innermost first, nil sections left out",
			runs: []string{"level", "pool", "db", "shared", "root"},
		},
		{
			name:   "entries of lists, maps and the remain field",
			values: map[string]any{"db.spare.bad": false, "routes": []any{entries(false), entries(false)}, "named": map[string]any{"a": entries(false)}, "other": entries(false)},
			runs:   []string{"level", "pool", "pool", "db", "route", "route", "route", "pool", "shared", "root"},
		},
		{
			name:   "a section that failed keeps those around it from running",
			values: map[string]any{"db.pool.bad": true, "root_bad": true},
			runs:   []string{"level", "pool", "shared"},
			want:   "db.pool: refused",
		},
		{
			name:   "sections apart are all reported",
			values: map[string]any{"level": "loud", "db.bad": true, "routes": []any{entries(false), entries(true)}, "named": map[string]any{"a.b": entries(true)}, "other": entries(true)},
			runs:   []string{"level", "pool", "db", "route", "route", "route", "pool", "shared"},
			want:   `level: refused; db: refused; routes[1]: refused; named["a.b"]: refused; other: refused`,
		},
		{
			name:   "an embedded struct's own rule runs beside the one that hides it",
			values: map[string]any{"shared_bad": true},
			runs:   []string{"level", "pool", "db", "shared"},
			want:   "refused",
		},
		{
			name:   "the root's is unnamed",
			values: map[string]any{"root_bad": true},
			runs:   []string{"level", "pool", "db", "shared", "root"},
			want:   "refused",
		},
		{
			name:   "a sensitive map's keys are withheld",
			values: map[string]any{"tokens": map[string]any{"secret-name": entries(true)}},
			runs:   []string{"level", "pool", "db", "route", "shared"},
			want:   "tokens: refused",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sectionRuns = nil
			got, err := Load[sectionedConfig](t.Context(), WithDefaults(tt.values))
			assert.Equal(t, tt.runs, sectionRuns)
			if tt.want == "" {
				require.NoError(t, err)
				require.NotNil(t, got)
				return
			}
			require.ErrorIs(t, err, ErrValidation)
			require.ErrorIs(t, err, errRefused)
			require.EqualError(t, err, ErrValidation.Error()+": "+tt.want)

			sectionRuns = nil
			_, err = Load[sectionedConfig](t.Context(), WithDefaults(tt.values), WithSkipValidation())
			require.NoError(t, err)
			assert.Empty(t, sectionRuns)
		})
	}
}

type linkedSection struct {
	ruled `config:",squash"`
	Next  *linkedSection `config:"next"`
}

func (l *linkedSection) Validate() error {
	err := l.check("linked", &sectionRuns)
	return err
}

type linkedConfig struct {
	First linkedSection `config:"first"`
}

func TestARecursiveSectionsValidateEnds(t *testing.T) {
	sectionRuns = nil
	_, err := Load[linkedConfig](t.Context(), WithDefaults(map[string]any{"first.next.next.bad": true}))
	require.EqualError(t, err, ErrValidation.Error()+": first.next.next: refused")
	assert.Equal(t, []string{"linked"}, sectionRuns)

	// A hook can close a cycle, which the default validator refuses first.
	sectionRuns = nil
	loop := WithPostLoad(func(_ context.Context, c *linkedConfig) error {
		c.First.Next = &linkedSection{}
		c.First.Next.Next = c.First.Next
		return nil
	})
	_, err = Load[linkedConfig](t.Context(), loop, WithValidator(nopValidator{}))
	require.NoError(t, err)
	assert.Equal(t, []string{"linked", "linked"}, sectionRuns)
}

// A key check judges a section as the load would.
func TestCheckKeyRunsASectionsValidate(t *testing.T) {
	err := CheckKey[sectionedConfig](t.Context(), "db.pool.bad", true)
	require.ErrorIs(t, err, ErrValidation)
	require.ErrorIs(t, err, errRefused)
	require.NoError(t, CheckKey[sectionedConfig](t.Context(), "db.pool.bad", false))
}
