package config

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/go-viper/mapstructure/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/keypath"
)

type rangeConfig struct {
	Min int `config:"min" default:"0" validate:"min=0"`
	Max int `config:"max" default:"10" alias:"maximum"`
}

func (c *rangeConfig) Validate() error {
	if c.Min > c.Max {
		err := errors.New("min exceeds max")
		return err
	}
	return nil
}

// A batch is validated once, as a whole, over the baseline it edits: a pair
// each valid alone can fail together, and a pair each invalid alone can
// pass together. Against defaults CheckKey agrees with each edit alone.
func TestDecodeEdits_JudgesTheBatchTogetherOverItsBaseline(t *testing.T) {
	stored := &rangeConfig{Min: 15, Max: 30}
	for _, tc := range []struct {
		name     string
		baseline *rangeConfig
		edits    map[string]any
		want     *rangeConfig // nil: the batch is refused
	}{
		{"defaults: each passes alone, the pair fails", nil, map[string]any{"min": 8, "max": 4}, nil},
		{"defaults: min alone fails", nil, map[string]any{"min": 12}, nil},
		{"defaults: the pair passes", nil, map[string]any{"min": 12, "max": 20}, &rangeConfig{12, 20}},
		{"baseline: min alone passes", stored, map[string]any{"min": 20}, &rangeConfig{20, 30}},
		{"baseline: max alone fails", stored, map[string]any{"max": 12}, nil},
		{"baseline: the pair fails", stored, map[string]any{"min": 8, "max": 4}, nil},
		{"baseline: the pair passes", stored, map[string]any{"min": 12, "max": 20}, &rangeConfig{12, 20}},
		{"baseline alone", stored, nil, &rangeConfig{15, 30}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeEdits(t.Context(), tc.baseline, tc.edits)
			assert.Equal(t, &rangeConfig{15, 30}, stored, "the baseline is only read")
			if tc.want != nil {
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
				return
			}
			assert.Nil(t, got, "no partial candidate")
			require.ErrorIs(t, err, ErrValidation)
			var edits *EditsError
			require.ErrorAs(t, err, &edits)
			assert.Len(t, edits.Keys, len(tc.edits))
		})
	}
	require.NoError(t, CheckKey[rangeConfig](t.Context(), "min", 8))
	require.NoError(t, CheckKey[rangeConfig](t.Context(), "max", 4))
	require.ErrorIs(t, CheckKey[rangeConfig](t.Context(), "min", 12), ErrValidation)
}

// Keys that cannot all apply refuse the batch whole with one *EditsError,
// every refused key in it in key order, whichever stage refused it: unknown
// keys, also inside a value; one value set under two spellings; an index
// past the next element; a key beneath a value that cannot hold it; keys
// selecting both elements and fields of one value. The error matches each
// refused key's category: ErrKey for an unknown key, ErrValidation for any
// other refusal.
func TestDecodeEdits_RefusesKeysThatCannotAllApply(t *testing.T) {
	baseline := &configtest.EditConfig{Primary: configtest.EditServer{Host: "p", Port: 5}, Pool: []configtest.EditServer{{Host: "x", Port: 1}}}
	for _, tc := range []struct {
		name    string
		edits   map[string]any
		refused map[string]bool // refused key → Unknown
	}{
		{"unknown keys", map[string]any{"prot": 1, "primary.prot": 2, "primary.port": 3}, map[string]bool{"primary.prot": true, "prot": true}},
		{"a wildcard", map[string]any{"pool[*].port": 1}, map[string]bool{"pool[*].port": true}},
		{"an unknown key inside a value", map[string]any{"primary": map[string]any{"bogus": 1, "port": 2}}, map[string]bool{"primary.bogus": true}},
		{"unknown and index refusals together", map[string]any{"prot": 1, "pool[5].host": "z"}, map[string]bool{"pool[5].host": false, "prot": true}},
		{"spelled by alias", map[string]any{"primary.port": 6, "MAIN.port": 7}, map[string]bool{"primary.port": false}},
		{"spelled by case", map[string]any{"primary.port": 6, "PRIMARY.Port": 7}, map[string]bool{"primary.port": false}},
		{"an index past the next element", map[string]any{"pool[2].host": "z"}, map[string]bool{"pool[2].host": false}},
		{"an index past the end of a list the batch sets", map[string]any{"pool": []any{map[string]any{"host": "a"}}, "pool[2].host": "z"}, map[string]bool{"pool[2].host": false}},
		{"a key beneath a number", map[string]any{"primary": 5, "primary.port": 7}, map[string]bool{"primary.port": false}},
		{"a key beneath nil", map[string]any{"primary": nil, "primary.port": 7}, map[string]bool{"primary.port": false}},
		{"an element of a value holding no elements", map[string]any{"pool": map[string]any{"host": "h"}, "pool[0].port": 1}, map[string]bool{"pool[0].port": false}},
		{"an element and a key of one interface", map[string]any{"extra.x": 1, "extra[0]": 2}, map[string]bool{"extra[0]": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeEdits(t.Context(), baseline, tc.edits)
			assert.Nil(t, got)
			var edits *EditsError
			require.ErrorAs(t, err, &edits)
			refused := map[string]bool{}
			var order []string
			unknown, invalid := false, false
			for _, ke := range edits.Refused {
				refused[ke.Key] = ke.Unknown
				order = append(order, ke.Key)
				assert.Equal(t, ke.Unknown, errors.Is(&ke, ErrKey), ke.Key)
				unknown, invalid = unknown || ke.Unknown, invalid || !ke.Unknown
			}
			assert.Equal(t, tc.refused, refused)
			assert.True(t, slices.IsSortedFunc(order, func(a, b string) int {
				pa, _ := keypath.Parse(a)
				pb, _ := keypath.Parse(b)
				cmp := comparePaths(pa, pb)
				return cmp
			}), "in key order: %v", order)
			assert.Equal(t, unknown, errors.Is(err, ErrKey))
			assert.Equal(t, invalid, errors.Is(err, ErrValidation))
			assert.Empty(t, edits.Keys)
			for key := range tc.refused {
				assert.Contains(t, err.Error(), key)
			}
		})
	}
	assert.Equal(t, &configtest.EditConfig{Primary: configtest.EditServer{Host: "p", Port: 5}, Pool: []configtest.EditServer{{Host: "x", Port: 1}}}, baseline)
}

// Refused keys are in key order, an index by its number, and a key that
// does not parse follows every key that does.
func TestDecodeEdits_RefusesInKeyOrder(t *testing.T) {
	baseline := &configtest.EditConfig{Pool: []configtest.EditServer{{Host: "x", Port: 1}}}
	_, err := DecodeEdits(t.Context(), baseline, map[string]any{
		"pool[10].host": "b", "pool[2].host": "a", "prot": 1, "primary..port": 1, "pool[3]": nil,
	})
	var ee *EditsError
	require.ErrorAs(t, err, &ee)
	var order []string
	for _, ke := range ee.Refused {
		order = append(order, ke.Key)
	}
	assert.Equal(t, []string{"pool[2].host", "pool[3]", "pool[10].host", "prot", "primary..port"}, order)
	assert.Less(t, strings.Index(err.Error(), "pool[2].host"), strings.Index(err.Error(), "pool[10].host"))
}

// nil sets the zero value, as an explicit null from any source does.
func TestDecodeEdits_NilSetsTheZeroValue(t *testing.T) {
	baseline := &configtest.EditConfig{Primary: configtest.EditServer{Host: "p", Port: 5}, Pool: []configtest.EditServer{{Host: "x", Port: 1}}, Extra: 3}
	got, err := DecodeEdits(t.Context(), baseline, map[string]any{"primary.port": nil, "pool": nil, "extra": nil})
	require.NoError(t, err)
	assert.Equal(t, &configtest.EditConfig{Primary: configtest.EditServer{Host: "p", Port: 0}}, got)

	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "primary: {host: p, port: 5}\npool: [{host: x, port: 1}]\nextra: 3\n")
	loaded, err := Load[configtest.EditConfig](t.Context(), WithFile(file), WithOverrideEntries(configtest.ReadEntries(map[string]any{"primary.port": nil, "pool": nil, "extra": nil})))
	require.NoError(t, err)
	assert.Equal(t, got, loaded)
}

// A baseline's value reaches the candidate as it is, one that does not
// marshal to text included.
func TestDecodeEdits_BaselineValueIsKeptWhole(t *testing.T) {
	type cfg struct {
		Value failingText `config:"value"`
		Port  int         `config:"port"`
	}
	got, err := DecodeEdits(t.Context(), &cfg{Value: failingText{n: -1}}, map[string]any{"port": 1})
	require.NoError(t, err)
	assert.Equal(t, cfg{Value: failingText{n: -1}, Port: 1}, *got)
}

// Edits apply in key order, an index by its number, so one batch appends
// several elements — pool[10] after pool[9] — and edits to one element,
// entry or section merge.
func TestDecodeEdits_AppliesEditsInKeyOrder(t *testing.T) {
	baseline := &configtest.EditConfig{
		Addresses: map[string]configtest.EditServer{"first": {Host: "a", Port: 1}},
		Pool:      []configtest.EditServer{{Host: "x", Port: 1}},
		Route:     netip.MustParsePrefix("10.0.0.0/8"),
		Extra:     []any{1},
	}
	edits := map[string]any{
		"pool[0].port":            7,
		"pool[1].host":            "y",
		"pool[1].port":            2,
		"pool[2]":                 configtest.EditServer{Host: "z", Port: 3},
		`addresses["first"].host`: "b",
		`addresses["second"]`:     map[string]any{"port": 2},
		`addresses["third"].host`: "c",
		`addresses["third"].port`: 3,
		"primary.host":            "p",
		"PRIMARY.port":            5,
		"route":                   "192.0.2.0/24",
		"extra[1]":                2,
	}
	want := []configtest.EditServer{{Host: "x", Port: 7}, {Host: "y", Port: 2}, {Host: "z", Port: 3}}
	for i := 3; i <= 10; i++ {
		edits["pool["+strconv.Itoa(i)+"].port"] = i
		want = append(want, configtest.EditServer{Port: i})
	}
	got, err := DecodeEdits(t.Context(), baseline, edits)
	require.NoError(t, err)
	assert.Equal(t, &configtest.EditConfig{
		Addresses: map[string]configtest.EditServer{"first": {Host: "b", Port: 1}, "second": {Host: "", Port: 2}, "third": {Host: "c", Port: 3}},
		Primary:   configtest.EditServer{Host: "p", Port: 5},
		Pool:      want,
		Route:     netip.MustParsePrefix("192.0.2.0/24"),
		Extra:     []any{1, 2},
	}, got)
}

// A key beneath another applies after it, setting what it names in the
// value the other set: merged into the baseline when that value is a map,
// in place of the baseline's when it replaces it.
func TestDecodeEdits_KeyBeneathAnotherAppliesAfterIt(t *testing.T) {
	baseline := &configtest.EditConfig{Primary: configtest.EditServer{Host: "p", Port: 5}, Pool: []configtest.EditServer{{Host: "x", Port: 1}}, Extra: 3}
	for _, tc := range []struct {
		name  string
		edits map[string]any
		check func(t *testing.T, got *configtest.EditConfig)
	}{
		{"a map, then a key beneath it", map[string]any{"primary": map[string]any{"port": 6}, "primary.port": 7}, func(t *testing.T, got *configtest.EditConfig) {
			assert.Equal(t, configtest.EditServer{Host: "p", Port: 7}, got.Primary)
		}},
		{"a struct, then a key beneath it", map[string]any{"primary": configtest.EditServer{Port: 6}, "primary.port": 7}, func(t *testing.T, got *configtest.EditConfig) {
			assert.Equal(t, configtest.EditServer{Host: "", Port: 7}, got.Primary, "the struct replaced the baseline's section")
		}},
		{"three keys, each beneath the one before", map[string]any{"addresses": map[string]any{}, `addresses["a"]`: configtest.EditServer{Host: "h"}, `addresses["a"].port`: 2}, func(t *testing.T, got *configtest.EditConfig) {
			assert.Equal(t, map[string]configtest.EditServer{"a": {Host: "h", Port: 2}}, got.Addresses)
		}},
		{"a list, then an element appended to it", map[string]any{"pool": []any{map[string]any{"host": "a"}}, "pool[1].host": "b", "pool[0].port": 3}, func(t *testing.T, got *configtest.EditConfig) {
			assert.Equal(t, []configtest.EditServer{{Host: "a", Port: 3}, {Host: "b", Port: 0}}, got.Pool, "the list replaced the baseline's")
		}},
		{"an element, then a key beneath it", map[string]any{"pool[0]": map[string]any{"host": "y"}, "pool[0].port": 4}, func(t *testing.T, got *configtest.EditConfig) {
			assert.Equal(t, []configtest.EditServer{{Host: "y", Port: 4}}, got.Pool)
		}},
		{"an interface's map, then a key beneath it", map[string]any{"extra": map[string]any{"y": 1}, "extra.x": 2}, func(t *testing.T, got *configtest.EditConfig) {
			assert.Equal(t, map[string]any{"x": 2, "y": 1}, got.Extra)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeEdits(t.Context(), baseline, tc.edits)
			require.NoError(t, err)
			tc.check(t, got)
		})
	}
}

// Each refused key keeps its own category in a batch, as DecodeKey gives
// it alone: an unknown key matches ErrKey, any other refusal ErrValidation,
// and errors.As reaches every *KeyError, so a batch of one is judged as
// DecodeKey judges its key.
func TestDecodeEdits_EachRefusedKeyKeepsItsCategory(t *testing.T) {
	baseline := &configtest.EditConfig{Pool: []configtest.EditServer{{Host: "x", Port: 1}}}
	for _, tc := range []struct {
		name          string
		edits         map[string]any
		key, validate bool // whether the batch's error matches ErrKey, ErrValidation
	}{
		{"an index past the next element", map[string]any{"pool[5].host": "z"}, false, true},
		{"one value under two spellings", map[string]any{"pool[0].port": 1, "POOL[0].port": 2}, false, true},
		{"an unknown key", map[string]any{"prot": 1}, true, false},
		{"both", map[string]any{"prot": 1, "pool[5].host": "z"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeEdits(t.Context(), baseline, tc.edits)
			var edits *EditsError
			require.ErrorAs(t, err, &edits)
			assert.Equal(t, tc.key, errors.Is(err, ErrKey), "ErrKey")
			assert.Equal(t, tc.validate, errors.Is(err, ErrValidation), "ErrValidation")
			var ke *KeyError
			require.ErrorAs(t, err, &ke)
			assert.Equal(t, edits.Refused[0], *ke, "errors.As reaches the first refused key")
			if len(tc.edits) == 1 {
				for key, value := range tc.edits {
					_, alone := DecodeKey[configtest.EditConfig](t.Context(), key, value, WithDefaults(map[string]any{"pool": []configtest.EditServer{{Host: "x", Port: 1}}}))
					assert.Equal(t, errors.Is(alone, ErrKey), errors.Is(err, ErrKey), "as DecodeKey: ErrKey")
					assert.Equal(t, errors.Is(alone, ErrValidation), errors.Is(err, ErrValidation), "as DecodeKey: ErrValidation")
				}
			}
		})
	}
	_, err := DecodeEdits(t.Context(), baseline, map[string]any{"pool[0].port": "not a number"})
	require.ErrorIs(t, err, ErrValidation)
	require.NotErrorIs(t, err, ErrKey)
	var ke *KeyError
	assert.NotErrorAs(t, err, &ke, "a candidate that fails names no refused key")
}

// A map a key sets beneath a value an earlier key of the batch set merges
// into that value key by key, as it merges into a baseline's, at every
// depth; a typed value there replaces it. The same holds for the entries
// of one source, judged or not.
func TestDecodeEdits_MapBeneathAnEarlierEditsValueMergesIntoIt(t *testing.T) {
	edits := map[string]any{
		"addresses":      map[string]any{"a": map[string]any{"host": "h", "port": 1}, "b": map[string]any{"host": "i", "port": 2}},
		`addresses["a"]`: map[string]any{"port": 3},
		`addresses["b"]`: configtest.EditServer{Port: 4},
		"pool":           []any{map[string]any{"host": "p", "port": 1}},
		"pool[0]":        map[string]any{"port": 2},
		"extra":          map[string]any{"n": map[string]any{"x": 1, "y": map[string]any{"k": 1}}},
		"extra.n":        map[string]any{"y": map[string]any{"j": 2}},
		"primary":        map[string]any{"host": "q"},
		"primary.port":   5,
	}
	want := configtest.EditConfig{
		Addresses: map[string]configtest.EditServer{"a": {Host: "h", Port: 3}, "b": {Host: "", Port: 4}},
		Primary:   configtest.EditServer{Host: "q", Port: 5},
		Pool:      []configtest.EditServer{{Host: "p", Port: 2}},
		Extra:     map[string]any{"n": map[string]any{"x": 1, "y": map[string]any{"k": 1, "j": 2}}},
	}
	check := func(t *testing.T, got *configtest.EditConfig) {
		t.Helper()
		assert.Equal(t, want.Addresses, got.Addresses)
		assert.Equal(t, want.Primary, got.Primary)
		assert.Equal(t, want.Pool, got.Pool)
		assert.Equal(t, want.Extra, got.Extra)
	}
	read := func(context.Context) (map[string]any, error) {
		copyMap := deepCopyMap(edits)
		return copyMap, nil
	}
	t.Run("DecodeEdits", func(t *testing.T) {
		got, err := DecodeEdits[configtest.EditConfig](t.Context(), nil, deepCopyMap(edits))
		require.NoError(t, err)
		check(t, got)
	})
	t.Run("DecodeEdits over a baseline", func(t *testing.T) { // the list replaces the baseline's
		got, err := DecodeEdits(t.Context(), &configtest.EditConfig{Addresses: map[string]configtest.EditServer{"a": {Host: "z", Port: 9}}, Pool: []configtest.EditServer{{Host: "z", Port: 9}, {Host: "z", Port: 9}}}, deepCopyMap(edits))
		require.NoError(t, err)
		check(t, got)
	})
	t.Run("entries", func(t *testing.T) {
		got, err := Load[configtest.EditConfig](t.Context(), WithBaseEntries(read))
		require.NoError(t, err)
		check(t, got)
	})
	t.Run("judged entries", func(t *testing.T) {
		var rejected []KeyError
		got, err := Load[configtest.EditConfig](t.Context(), WithBaseEntries(read, WithInvalidEntries(func(_ context.Context, r []KeyError) error {
			rejected = r
			return nil
		})))
		require.NoError(t, err)
		assert.Empty(t, rejected)
		check(t, got)
	})
}

// A batch of one is DecodeKey: the same candidate, with the decode hooks
// applied; its failures name keys and never values.
func TestDecodeEdits_OneEditIsDecodeKey(t *testing.T) {
	nine := WithDecodeHook(mapstructure.DecodeHookFuncType(func(from, to reflect.Type, v any) (any, error) {
		matched := from.Kind() == reflect.String && to.Kind() == reflect.Int && v == "nine"
		if matched {
			return 9, nil
		}
		return v, nil
	}))
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"port", "nine"}, {"old_port", 11}, {"nested.count", 4}, {"items[0].port", 3}, {`names["a.b"]`, 2},
	} {
		want, err := DecodeKey[keyConfig](t.Context(), tc.key, tc.value, nine)
		require.NoError(t, err, tc.key)
		got, err := DecodeEdits[keyConfig](t.Context(), nil, map[string]any{tc.key: tc.value}, nine)
		require.NoError(t, err, tc.key)
		assert.Equal(t, want, got, tc.key)
	}

	_, err := DecodeEdits[keyConfig](t.Context(), nil, map[string]any{"port": "invalid-secret-value", "floor": 2})
	var edits *EditsError
	require.ErrorAs(t, err, &edits)
	assert.Equal(t, []string{"floor", "port"}, edits.Keys)
	assert.Empty(t, edits.Refused)
	require.ErrorIs(t, err, ErrValidation)
	require.NotErrorIs(t, err, ErrKey)
	assert.NotContains(t, err.Error(), "invalid-secret-value")
	_, err = DecodeKey[keyConfig](t.Context(), "port", "invalid-secret-value")
	assert.NotContains(t, err.Error(), "invalid-secret-value")
}

// The candidate shares nothing with the baseline or the edits, and decoding
// a baseline with no edits gives it back.
func TestDecodeEdits_CandidateIsDetached(t *testing.T) {
	baseline := &configtest.EditConfig{
		Addresses: map[string]configtest.EditServer{"first": {Host: "a", Port: 1}},
		Primary:   configtest.EditServer{Host: "p", Port: 5},
		Pool:      []configtest.EditServer{{Host: "x", Port: 1}},
		Route:     netip.MustParsePrefix("10.0.0.0/8"),
		Extra:     map[string]any{"x": []any{1}},
	}
	got, err := DecodeEdits(t.Context(), baseline, nil)
	require.NoError(t, err)
	assert.Equal(t, baseline, got)

	value := map[string]any{"y": []any{2}}
	got, err = DecodeEdits(t.Context(), baseline, map[string]any{"extra": value, "pool[0].port": 2})
	require.NoError(t, err)
	got.Addresses["first"] = configtest.EditServer{}
	got.Pool[0].Host = "changed"
	extra := got.Extra.(map[string]any)
	extra["x"].([]any)[0] = 97
	extra["y"].([]any)[0] = 99
	value["y"].([]any)[0] = 98
	assert.Equal(t, map[string]any{"x": []any{97}, "y": []any{99}}, extra, "the caller's edit value is copied")
	assert.Equal(t, &configtest.EditConfig{
		Addresses: map[string]configtest.EditServer{"first": {Host: "a", Port: 1}},
		Primary:   configtest.EditServer{Host: "p", Port: 5},
		Pool:      []configtest.EditServer{{Host: "x", Port: 1}},
		Route:     netip.MustParsePrefix("10.0.0.0/8"),
		Extra:     map[string]any{"x": []any{1}},
	}, baseline)
}

type remainSection struct {
	Name string         `config:"name"`
	Rest map[string]any `config:",remain"`
}

// A key a section's remain field collects is a key: an edit sets it, and
// what lies beneath it, as a source would.
func TestDecodeEdits_KeysARemainFieldCollects(t *testing.T) {
	type cfg struct {
		Section remainSection `config:"section"`
	}
	got, err := DecodeEdits[cfg](t.Context(), nil, map[string]any{"section.extra": 1, `section["a.b"].c`: 2, "section.name": "n"})
	require.NoError(t, err)
	assert.Equal(t, remainSection{Name: "n", Rest: map[string]any{"extra": 1, "a.b": map[string]any{"c": 2}}}, got.Section)
	one, err := DecodeKey[cfg](t.Context(), "section.extra", 1)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"extra": 1}, one.Section.Rest)
}

type embeddedTarget struct{ X []int }

// embeddedHook promotes X through an unexported embedded pointer.
type embeddedHook struct {
	*embeddedTarget
	Name string
}

type embeddedHookConfig struct {
	Sec struct {
		Host string       `config:"host"`
		Hook embeddedHook `config:"-"`
	} `config:"sec"`
	Other int `config:"other"`
}

// A candidate's config:"-" field shares nothing settable with the baseline,
// what an unexported embedded pointer promotes included.
func TestDecodeEdits_CandidateSharesNothingSettableWithTheBaseline(t *testing.T) {
	var base embeddedHookConfig
	base.Sec.Host = "h"
	base.Sec.Hook = embeddedHook{embeddedTarget: &embeddedTarget{X: []int{1}}}
	got, err := DecodeEdits(t.Context(), &base, map[string]any{"other": 1})
	require.NoError(t, err)
	require.Equal(t, []int{1}, got.Sec.Hook.X)
	got.Sec.Hook.X = []int{42}
	assert.Equal(t, []int{1}, base.Sec.Hook.X)
}

// An empty batch over a configuration already invalid is refused, saying
// no key was edited.
func TestDecodeEdits_AnEmptyBatchOverAnInvalidBaseline(t *testing.T) {
	type cfg struct {
		Port int `config:"port" validate:"max=10"`
	}
	_, err := DecodeEdits(t.Context(), &cfg{Port: 50}, nil)
	require.ErrorIs(t, err, ErrValidation)
	var ee *EditsError
	require.ErrorAs(t, err, &ee)
	assert.Empty(t, ee.Keys)
	assert.Equal(t, "config: edits refused: the configuration is invalid with no key edited", err.Error())
}

// failingText marshals to text only when n is not negative.
type failingText struct{ n int }

func (f failingText) MarshalText() ([]byte, error) {
	if f.n < 0 {
		err := errors.New("negative")
		return nil, err
	}
	text := []byte(strconv.Itoa(f.n))
	return text, nil
}

func (f *failingText) UnmarshalText(b []byte) error {
	n, err := strconv.Atoi(string(b))
	f.n = n
	return err
}
