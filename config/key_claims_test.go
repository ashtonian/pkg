package config

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/knadh/koanf/providers/confmap"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type claimServeCfg struct {
	ListenAddr string `koanf:"listen_addr"`
	DB         struct {
		Host string `koanf:"host"`
	} `koanf:"db"`
	Pools map[string]struct {
		Size int `koanf:"size"`
	} `koanf:"pools"`
}

type claimWorkerCfg struct {
	QueueURL string `koanf:"queue_url"`
	DB       struct {
		Host string `koanf:"host"`
		Pool int    `koanf:"pool"`
	} `koanf:"db"`
	Brokers map[string]struct {
		URL string `koanf:"url"`
	} `koanf:"brokers"`
	Pools struct {
		Primary struct {
			Size    int    `koanf:"size"`
			Timeout string `koanf:"timeout"`
		} `koanf:"primary"`
	} `koanf:"pools"`
}

type claimAuditCfg struct {
	Sink string `koanf:"sink"`
}

// A load claims the keys a sibling's config reads from a file they share:
// a key the loaded type has no field for, one beneath a section both read,
// a section only the sibling reads, and one beneath a section the two
// declare as a struct and a map. What neither reads still fails the load.
func TestWithKeysOf_ClaimsASiblingsKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.yaml")
	shared := `listen_addr: ":8080"
queue_url: amqp://queue
db:
  host: db.internal
  pool: 4
brokers:
  primary:
    url: tcp://broker
pools:
  primary:
    size: 2
    timeout: 5s
sink: stdout
`
	require.NoError(t, os.WriteFile(path, []byte(shared), 0o600))
	for _, tt := range []struct {
		name   string
		claims []Option
		want   []string
	}{
		{
			name: "no claim reports every key the loaded type does not read",
			want: []string{"brokers", "db.pool", `pools["primary"].timeout`, "queue_url", "sink"},
		},
		{
			name:   "the sibling's keys, sections and differently shaped sections are claimed",
			claims: []Option{WithKeysOf[claimWorkerCfg]()},
			want:   []string{"sink"},
		},
		{
			name:   "calls accumulate",
			claims: []Option{WithKeysOf[claimWorkerCfg](), WithKeysOf[claimAuditCfg]()},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts := append([]Option{WithFile(path)}, tt.claims...)
			got, err := Load[claimServeCfg](t.Context(), opts...)
			if len(tt.want) == 0 {
				require.NoError(t, err)
				assert.Equal(t, ":8080", got.ListenAddr)
				assert.Equal(t, 2, got.Pools["primary"].Size)
				return
			}
			require.ErrorIs(t, err, ErrValidation)
			var unknown *UnknownKeysError
			require.ErrorAs(t, err, &unknown)
			var keys []string
			for _, k := range unknown.Keys {
				keys = append(keys, k.Key)
			}
			assert.Equal(t, tt.want, keys)
		})
	}
}

// A key neither type reads stays in the report, with its suggestion from the
// loaded type, while the sibling's keys beside it are claimed.
func TestWithKeysOf_KeepsAMisspellingNeitherReads(t *testing.T) {
	var reported []UnknownKey
	report := WithUnknownKeys(func(_ context.Context, unknown *UnknownKeysError) error {
		reported = unknown.Keys
		return nil
	})
	provider := WithBaseProvider(confmap.Provider(map[string]any{
		"listen_adr": ":8080",
		"queue_url":  "amqp://queue",
		"db":         map[string]any{"hots": "typo", "pool": 4},
	}, ""), nil)
	_, err := Load[claimServeCfg](t.Context(), provider, report, WithKeysOf[claimWorkerCfg]())
	require.NoError(t, err)
	assert.Equal(t, []UnknownKey{
		{Key: "db.hots", Suggestion: "db.host"},
		{Key: "listen_adr", Suggestion: "listen_addr"},
	}, reported)
}

// An entry naming a key only the sibling reads is dropped from its source,
// so it neither fails the load nor reaches the source's unknown-entries
// report; one neither reads still does.
func TestWithKeysOf_ClaimsEntries(t *testing.T) {
	var reported []string
	entries := WithOverrideEntries(func(context.Context) (map[string]any, error) {
		rows := map[string]any{"listen_addr": ":9090", "queue_url": "amqp://queue", "brokers.primary.url": "tcp://broker", "sinkk": "stdout"}
		return rows, nil
	}, WithUnknownEntries(func(_ context.Context, unknown []UnknownKey) error {
		reported = nil
		for _, k := range unknown {
			reported = append(reported, k.Key)
		}
		return nil
	}))

	got, err := Load[claimServeCfg](t.Context(), entries, WithKeysOf[claimWorkerCfg]())
	require.NoError(t, err)
	assert.Equal(t, ":9090", got.ListenAddr)
	assert.Equal(t, []string{"sinkk"}, reported)

	_, err = Load[claimServeCfg](t.Context(), entries)
	require.NoError(t, err)
	slices.Sort(reported)
	assert.Equal(t, []string{`brokers.primary.url`, "queue_url", "sinkk"}, reported)
}

// A claimed type a load would refuse fails every load that claims it, before
// any source is read.
func TestWithKeysOf_RefusedType(t *testing.T) {
	type misspelt struct {
		Port int `koanf:"port" defualt:"8080"`
	}
	_, err := Load[claimServeCfg](t.Context(), WithKeysOf[misspelt]())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "claiming the keys of config.misspelt")

	_, err = Load[claimServeCfg](t.Context(), WithKeysOf[int]())
	require.ErrorIs(t, err, ErrSchema)
}
