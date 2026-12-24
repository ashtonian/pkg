package config

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/input"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/validate"
)

// rejectedKeys is a WithInvalidEntries report recording the keys it
// withholds in into: an empty slice when it runs with none.
func rejectedKeys(into *[]string) SourceOption {
	keys := WithInvalidEntries(func(_ context.Context, entries []KeyError) error {
		*into = []string{}
		for _, ke := range entries {
			*into = append(*into, ke.Key)
		}
		return nil
	})
	return keys
}

type secretDB struct {
	Host     string `config:"host" default:"localhost"`
	Password string `config:"password" validate:"required"`
}

type secretFilledConfig struct {
	DB        secretDB                    `config:"db"`
	Upstreams map[string]secretedUpstream `config:"upstreams" validate:"dive"`
}

type secretedUpstream struct {
	URL   string `config:"url" validate:"required"`
	Token string `config:"token" validate:"required"`
}

// A field the secret populator fills fails every judgement, which runs
// before secrets, but no entry sets it: an entry whose section merges key
// by key and holds nothing at that field is not to blame, and is kept.
func TestJudge_SecretFilledFieldBlamesNoEntry(t *testing.T) {
	secrets := WithSecretPopulator(func(_ context.Context, target any) error {
		c := target.(*secretFilledConfig)
		c.DB.Password = "s3cret"
		for name, u := range c.Upstreams {
			u.Token = "t"
			c.Upstreams[name] = u
		}
		return nil
	})
	var rejected []string
	got, err := Load[secretFilledConfig](t.Context(), secrets,
		WithBaseProvider(configtest.MapSource{"upstreams": map[string]any{"a": map[string]any{"url": "https://a.example"}}}, nil, rejectedKeys(&rejected)),
		WithOverrideEntries(configtest.ReadEntries(map[string]any{"db": map[string]any{"host": "prod-db"}}), rejectedKeys(&rejected)))
	require.NoError(t, err)
	assert.Equal(t, "prod-db", got.DB.Host)
	assert.Equal(t, secretedUpstream{URL: "https://a.example", Token: "t"}, got.Upstreams["a"])
	assert.Empty(t, rejected)
}

type tlsPairSection struct {
	CertFile   string `config:"cert_file" validate:"required_with=KeyFile"`
	KeyFile    string `config:"key_file" validate:"required_with=CertFile"`
	MinVersion int    `config:"min_version" default:"12" validate:"ltefield=MaxVersion"`
	MaxVersion int    `config:"max_version" default:"13"`
}

type tlsPairConfig struct {
	TLS tlsPairSection `config:"tls"`
}

type pairSection struct {
	A  int `config:"a"`
	B  int `config:"b"`
	Lo int `config:"lo" validate:"ltefield=Hi"`
	Hi int `config:"hi" default:"10"`
}

// pairConfig's a and b are valid only equal, which only its Validate
// method says.
type pairConfig struct {
	Pair pairSection `config:"pair"`
}

func (c *pairConfig) Validate() error {
	if c.Pair.A != c.Pair.B {
		err := errors.New("a and b differ")
		return err
	}
	return nil
}

type crossStructInner struct {
	Limit int `config:"limit" default:"10"`
}

type crossStructConfig struct {
	Inner crossStructInner `config:"inner"`
	Value int              `config:"value" validate:"ltecsfield=Inner.Limit"`
	Name  string           `config:"name"`
}

// A rule comparing fields blames the entries setting the fields it names,
// never the struct holding them: a valid pair beside a sibling that breaks
// such a rule is kept, and so are two entries valid only together. A
// cross-struct rule's param is placed as its key.
func TestJudge_CrossFieldRuleBlamesTheFieldsItNames(t *testing.T) {
	got, rejected, err := judged[tlsPairConfig](t, map[string]any{
		"tls.cert_file": "/etc/tls/crt.pem", "tls.key_file": "/etc/tls/key.pem", "tls.min_version": 99}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"tls.min_version"}, rejected)
	assert.Equal(t, tlsPairSection{CertFile: "/etc/tls/crt.pem", KeyFile: "/etc/tls/key.pem", MinVersion: 12, MaxVersion: 13}, got.TLS)

	pair, rejected, err := judged[pairConfig](t, map[string]any{"pair.a": 3, "pair.b": 3, "pair.lo": 20}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"pair.lo"}, rejected)
	assert.Equal(t, pairSection{A: 3, B: 3, Hi: 10}, pair.Pair)

	cross, rejected, err := judged[crossStructConfig](t, map[string]any{"value": 99, "name": "x"}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"value"}, rejected)
	assert.Equal(t, crossStructConfig{Inner: crossStructInner{Limit: 10}, Name: "x"}, *cross)
}

type shadowedPortConfig struct {
	Port int    `config:"port" default:"1" validate:"min=1"`
	Name string `config:"name"`
}

// A failure at a key a source not judged sets above the entries blames no
// entry: the entry it sets over is not reported, and the load fails with
// that source's value.
func TestJudge_AFailureAHigherSourceSetsBlamesNoEntry(t *testing.T) {
	var rejected []string
	_, err := Load[shadowedPortConfig](t.Context(),
		WithBaseProvider(configtest.MapSource{"port": 8080, "name": "x"}, nil, rejectedKeys(&rejected)),
		WithOverrideProvider(configtest.MapSource{"port": 0}, nil))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "port(min=1)")
	assert.Equal(t, []string{}, rejected)
}

type trioConfig struct {
	A int `config:"a"`
	B int `config:"b"`
	C int `config:"c"`
	D int `config:"d"`
}

func (c *trioConfig) Validate() error {
	switch {
	case c.D > 0:
		err := errors.New("d is set")
		return err
	case c.A > 0 && c.B > 0 && c.C == 0:
		err := errors.New("a and b need c")
		return err
	}
	return nil
}

// Judging runs no Validate method, so a Validate method's failure an entry
// causes withholds nothing: the load fails with it, as it fails with any
// failure at no key.
func TestJudge_ValidateMethodFailuresWithholdNothing(t *testing.T) {
	_, rejected, err := judged[trioConfig](t, map[string]any{"a": 1, "b": 1, "c": 1, "d": 1}, nil)
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "d is set")
	assert.Empty(t, rejected)

	var reported []string
	stored := map[string]any{"addresses": map[string]any{"first": map[string]any{"port": 2}}, "primary": map[string]any{"port": 6}}
	_, err = Load[configtest.EditConfig](t.Context(), WithDefaults(editDefaults(false)), WithOverrideProvider(configtest.MapSource(stored), nil, rejectedKeys(&reported)))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "addresses first and second share a port")
	assert.Equal(t, []string{}, reported)
}

// When two judged sources set one key, a failure there is the higher
// one's: it is withheld, and the lower one's value loads.
func TestJudge_TwoJudgedSourcesBlameTheHigher(t *testing.T) {
	var lower, higher []string
	got, err := Load[keyConfig](t.Context(),
		WithBaseProvider(configtest.MapSource{"port": 5}, nil, rejectedKeys(&lower)),
		WithOverrideEntries(configtest.ReadEntries(map[string]any{"port": 500}), rejectedKeys(&higher)))
	require.NoError(t, err)
	assert.Equal(t, 5, got.Port)
	assert.Equal(t, []string{}, lower)
	assert.Equal(t, []string{"port"}, higher)
}

// An entry withheld can leave another that needs it unable to apply: the
// next round finds it, and it is withheld too.
func TestJudge_AWithheldEntryExposesTheNext(t *testing.T) {
	type cfg struct {
		Pool []struct {
			Host string `config:"host" validate:"required"`
			Port int    `config:"port" validate:"max=100"`
		} `config:"pool" validate:"dive"`
	}
	got, rejected, err := judged[cfg](t, map[string]any{"pool[0].host": "a", "pool[1]": map[string]any{"host": "b", "port": 500}, "pool[2].host": "c"}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"pool[1]", "pool[2].host"}, rejected)
	require.Len(t, got.Pool, 1)
	assert.Equal(t, "a", got.Pool[0].Host)
}

// countingRules runs the default validator's rules and counts the
// configurations it validates: every judgement, and the load's own.
type countingRules struct{ n *int }

func (c countingRules) Struct(v any) error {
	*c.n++
	err := validate.DefaultValidator().Struct(v)
	return err
}

type labelsConfig struct {
	Labels map[string]string `config:"labels"`
	Limit  int               `config:"limit" validate:"max=5"`
	Floor  int               `config:"floor" validate:"max=5"`
}

// Judging costs at most 2k+1 judgements for k entries ever blamed, however
// many entries there are: one bad entry among a thousand takes three — the
// first judgement, its test beside the rest, and the round that confirms
// it — and two take four.
func TestJudge_JudgementsAreBoundedByTheEntriesBlamed(t *testing.T) {
	for _, tc := range []struct {
		bad  map[string]any
		want int
	}{
		{map[string]any{"limit": 9}, 3},
		{map[string]any{"limit": 9, "floor": 9}, 4},
	} {
		entries := map[string]any{}
		for i := range 1000 {
			entries[fmt.Sprintf(`labels["k%04d"]`, i)] = "v"
		}
		maps.Copy(entries, tc.bad)
		calls := 0
		_, rejected, err := judged[labelsConfig](t, entries, nil, WithValidator(countingRules{&calls}))
		require.NoError(t, err)
		assert.Len(t, rejected, len(tc.bad))
		assert.Equal(t, tc.want, calls-1, "judgements, less the load's own validation")
		assert.LessOrEqual(t, calls-1, 2*len(tc.bad)+1)
	}
}

// Loads sharing one provider's data judge it concurrently without a race:
// each merge works on copies.
func TestJudge_ConcurrentLoadsShareProviderData(t *testing.T) {
	src := configtest.MapSource{"pair": map[string]any{"a": 3, "b": 3, "lo": 20}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got, err := Load[pairConfig](context.Background(),
				WithBaseProvider(src, nil, WithInvalidEntries(nil)),
				WithOverrideEntries(configtest.ReadEntries(map[string]any{"pair.a": 4, "pair.b": 4})))
			require.NoError(t, err)
			assert.Equal(t, pairSection{A: 4, B: 4, Hi: 10}, got.Pair)
		})
	}
	wg.Wait()
	assert.Equal(t, configtest.MapSource{"pair": map[string]any{"a": 3, "b": 3, "lo": 20}}, src)
}

// Entries that break a rule together, each valid beside the entries not
// blamed, are kept and the load fails on the rule: under a file's max of
// 50, an override provider's min of 20 passes beside that max, and its max
// of 15 beside the default min, so neither is withheld.
func TestJudge_EntriesThatConflictAreKeptAndTheLoadFails(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "max: 50\n")
	var rejected []string
	_, err := Load[orderedConfig](t.Context(), WithFile(file),
		WithOverrideProvider(configtest.MapSource{"min": 20, "max": 15}, nil, rejectedKeys(&rejected)))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "min(ltefield=max)")
	assert.Equal(t, []string{}, rejected)
}

type grownServer struct {
	Host string `config:"host"`
	Port int    `config:"port"`
}

type grownConfig struct {
	Pool      []grownServer          `config:"pool" validate:"max=3"`
	Upstreams map[string]grownServer `config:"upstreams" validate:"max=2"`
	Name      string                 `config:"name"`
}

func grownDefaults() Option {
	defaults := WithDefaults(map[string]any{
		"pool":      []any{map[string]any{"host": "a"}, map[string]any{"host": "b"}},
		"upstreams": map[string]any{"base": map[string]any{"host": "u"}},
	})
	return defaults
}

// A failure at a collection's key — a list's max, a map's len — blames the
// entries beneath it that the merge keeps: stored rows that grow it past
// its rule are judged, each beside the entries not blamed. An entry valid
// there is kept, so rows each valid that break the rule together are kept
// and the load fails on it. Entries a higher source replaces whole are no
// one's to blame.
func TestJudge_AFailureAtACollectionBlamesTheEntriesItHolds(t *testing.T) {
	got, rejected, err := judged[grownConfig](t, map[string]any{"pool[2].host": "c", "pool[3].host": "d", "name": "x"}, []Option{grownDefaults()})
	require.NoError(t, err)
	assert.Equal(t, []string{"pool[3].host"}, rejected)
	assert.Equal(t, []grownServer{{Host: "a"}, {Host: "b"}, {Host: "c"}}, got.Pool)
	assert.Equal(t, "x", got.Name)

	_, rejected, err = judged[grownConfig](t, map[string]any{`upstreams["x"].host`: "x", `upstreams["y"].host`: "y"}, []Option{grownDefaults()})
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "upstreams(max")
	assert.Empty(t, rejected)

	four := []any{map[string]any{"host": "1"}, map[string]any{"host": "2"}, map[string]any{"host": "3"}, map[string]any{"host": "4"}}
	_, rejected, err = judged[grownConfig](t, map[string]any{"pool[2].host": "c"}, []Option{grownDefaults()},
		WithOverrideProvider(configtest.MapSource{"pool": four}, nil))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "pool(max")
	assert.Empty(t, rejected)
}

// A input.ListEdit merges into the list beneath it element by element, as
// input.mergeValue merges it: the spine gives an element it sets, or appends, to
// the edit's owner and leaves the rest to what set them, and over no list it
// makes a list of the edit's elements alone. What the spine holds is what
// input.mergeValue's merge holds. Each edit's indexes run on from the list's end,
// as the edit tree makes them.
func TestJudge_SpineMergesAListEditByElement(t *testing.T) {
	layer := entryRef{layer: 0, entry: -1}
	beneath := beneathLayers()
	onTwo := map[string]any{"pool": input.ListEdit{1: map[string]any{"port": 2}, 2: map[string]any{"host": "c"}}}
	fresh := map[string]any{"pool": input.ListEdit{0: map[string]any{"port": 2}, 1: map[string]any{"host": "c"}}}
	for _, tt := range []struct {
		name       string
		base, edit map[string]any
		want       map[string]entryRef
	}{
		{
			name: "over a list",
			base: map[string]any{"pool": []any{map[string]any{"host": "a", "port": 1}, map[string]any{"host": "b"}}},
			edit: onTwo,
			want: map[string]entryRef{
				"pool": layer, "pool[0].host": beneath, "pool[0].port": beneath,
				"pool[1].host": beneath, "pool[1].port": layer, "pool[2].host": layer, "pool[2].port": beneath,
			},
		},
		{
			name: "over a value that is no list",
			base: map[string]any{"pool": map[string]any{"host": "a"}},
			edit: fresh,
			want: map[string]entryRef{"pool": layer, "pool[0].host": beneath, "pool[0].port": layer, "pool[1].host": layer, "pool[2].host": beneath},
		},
		{
			name: "over nothing",
			base: map[string]any{},
			edit: fresh,
			want: map[string]entryRef{"pool": layer, "pool[0].host": beneath, "pool[0].port": layer, "pool[1].host": layer},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			merged := deepCopyMap(tt.base)
			input.Merge(tt.edit, merged)
			for key, want := range tt.want {
				p, err := keypath.Parse(key)
				require.NoError(t, err)
				s := newSpine(p, tt.base)
				s.apply(0, tt.edit, layer)
				node := s.nodes[len(p)]
				assert.Equal(t, want, node.owner, key)
				assert.Equal(t, holdsRaw(merged, p.Raw()), node.present, "%s: present as the merge holds it", key)
			}
		})
	}
}

type provSection struct {
	Host string `config:"host"`
	Port int    `config:"port"`
}

type provConfig struct {
	Name    string                 `config:"name"`
	DB      provSection            `config:"db"`
	Servers map[string]provSection `config:"servers"`
	Pool    []provSection          `config:"pool"`
	Tags    map[string]string      `config:"tags"`
}

// The judge's setter names, for every key of a load, the source its
// provenance names: what merges key by key, a typed section, a typed map,
// an entries source's index and map-key entries, a provider judged entry by
// entry, and a higher source replacing them whole.
func TestJudge_SetterAgreesWithProvenance(t *testing.T) {
	defaults := WithDefaults(map[string]any{
		"pool":    []any{map[string]any{"host": "d0", "port": 1}, map[string]any{"host": "d1"}},
		"servers": map[string]any{"a": map[string]any{"host": "da"}},
	})
	entries := map[string]any{
		"pool[1].host": "B", "pool[2]": map[string]any{"host": "C"},
		`servers["a"].port`: 7, `servers["b"]`: map[string]any{"host": "b"}, "name": "n",
	}
	for name, opts := range map[string][]Option{
		"maps merging key by key": {
			WithBaseProvider(configtest.MapSource{"name": "a", "db": map[string]any{"host": "h"}, "tags": map[string]any{"x": "1"}}, nil),
			WithOverrideProvider(configtest.MapSource{"db": map[string]any{"port": 5}, "tags": map[string]any{"y": "2"}}, nil),
		},
		"a typed section": {
			WithBaseProvider(configtest.MapSource{"db": map[string]any{"host": "h", "port": 1}, "name": "a"}, nil),
			WithOverrideProvider(configtest.MapSource{"db": provSection{Host: "t"}}, nil),
		},
		"a typed map": {
			defaults,
			WithBaseProvider(configtest.MapSource{"servers": map[string]any{"b": map[string]any{"host": "b", "port": 2}}}, nil),
			WithOverrideProvider(configtest.MapSource{"servers": map[string]provSection{"c": {Host: "c"}}}, nil),
		},
		"entries with index and map-key entries": {
			defaults,
			WithBaseProvider(configtest.MapSource{"servers": map[string]any{"a": map[string]any{"host": "a"}}, "db": map[string]any{"host": "h"}}, nil),
			WithOverrideEntries(configtest.ReadEntries(entries), WithInvalidEntries(nil)),
		},
		"a provider judged entry by entry": {
			defaults,
			WithBaseProvider(configtest.MapSource{"db": map[string]any{"host": "h"}, "servers": map[string]any{"b": map[string]any{"host": "b"}}, "tags": map[string]any{"x": "1"}}, nil, WithInvalidEntries(nil)),
			WithOverrideProvider(configtest.MapSource{"db": map[string]any{"port": 5}, "tags": map[string]any{"y": "2"}}, nil),
		},
		"a higher source replacing entries whole": {
			defaults,
			WithBaseEntries(configtest.ReadEntries(entries), WithInvalidEntries(nil)),
			WithOverrideProvider(configtest.MapSource{"pool": []any{map[string]any{"host": "r"}}, "servers": map[string]provSection{"z": {Host: "z"}}}, nil),
		},
	} {
		t.Run(name, func(t *testing.T) {
			snap, err := LoadSnapshot[provConfig](t.Context(), opts...)
			require.NoError(t, err)

			o := buildOptions(opts)
			root := reflect.TypeFor[provConfig]()
			node, err := loadSchema(root, o)
			require.NoError(t, err)
			l := newMerger(root, node, o.log())
			err = l.addSchemaDefaults(o.decodeHook(nil))
			require.NoError(t, err)
			if len(o.defaults) > 0 {
				require.NoError(t, l.addFlat("WithDefaults", o.defaults, constant(Source{Kind: SourceDefaults})))
			}
			layers, _, err := l.readLayers(t.Context(), o)
			require.NoError(t, err)
			j := newJudge(t.Context(), layers)
			j.from, j.base = 0, input.SettledMap(l.merged)
			all := make([]bool, len(j.candidates))
			for c := range all {
				all[c] = true
			}
			for _, y := range layers {
				_, refused := l.mergeLayer(y, y.entries)
				require.Empty(t, refused)
			}
			merged := l.merged

			require.NotEmpty(t, snap.Provenance)
			for key, origin := range snap.Provenance {
				p, err := keypath.Parse(key)
				require.NoError(t, err, key)
				by := j.setter(p, all, nil)
				unset := origin.Input.Kind == SourceZero || origin.Input.Kind == SourceTag
				switch {
				case by.layer < 0:
					assert.True(t, unset || origin.Input.Kind == SourceDefaults, "%s: %v", key, origin.Input)
				case unset:
					// No source holds a value there; the setter names the
					// source that replaced a key holding one.
					assert.False(t, holdsRaw(merged, p.Raw()), "%s: %v", key, origin.Input)
				default:
					assert.Equal(t, origin.Input, layers[by.layer].label.at(p.Raw()), key)
				}
			}
		})
	}
}
