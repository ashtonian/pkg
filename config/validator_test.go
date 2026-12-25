package config

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/go-playground/validator/v10"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type keysWithoutDiveCfg struct {
	Limits map[string]int `config:"limits" validate:"keys,min=1,endkeys"`
}

// A validate tag the default validator cannot read fails every load and
// key check with ErrSchema naming the field, before any source is read,
// rather than panicking in the middle of the load.
func TestDefaultValidator_RefusesUnreadableRules(t *testing.T) {
	read := 0
	src, err := NewMapProvider(func(context.Context) (map[string]any, error) { read++; return nil, nil }, "")
	require.NoError(t, err)
	opts := []Option{WithBaseProvider(src, nil)}

	_, err = Load[configtest.MisspeltRuleConfig](t.Context(), opts...)
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), `field Count of configtest.MisspeltRuleConfig has a validate tag the validator cannot read: Undefined validation function 'requird'`)
	assert.Zero(t, read, "no source is read")

	err = CheckKey[configtest.MisspeltRuleConfig](t.Context(), "name", "x")
	require.ErrorIs(t, err, ErrSchema)
	var ke *KeyError
	assert.NotErrorAs(t, err, &ke, "a declaration is not one key's fault")
	_, err = DecodeKey[configtest.MisspeltRuleConfig](t.Context(), "name", "x")
	require.ErrorIs(t, err, ErrSchema)
	_, err = DecodeEdits[configtest.MisspeltRuleConfig](t.Context(), nil, map[string]any{"name": "x"})
	require.ErrorIs(t, err, ErrSchema)

	_, err = Load[keysWithoutDiveCfg](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "field Limits of config.keysWithoutDiveCfg")
	assert.Contains(t, err.Error(), "'keys' tag must be immediately preceded by the 'dive' tag")

}

// The check reads declarations only: a valid rule a value breaks is still a
// validation error, a rule a caller's validator registers still runs, and
// skipping validation reads no rule.
func TestDefaultValidator_RuleChecksAreDeclarationsOnly(t *testing.T) {
	_, err := Decode[configtest.MisspeltRuleItem](t.Context(), map[string]any{"port": 0})
	require.ErrorIs(t, err, ErrValidation)
	require.NotErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "port(min=1)")

	type evenCfg struct {
		Count int `config:"count" validate:"even"`
	}
	v := validator.New()
	ran := 0
	require.NoError(t, v.RegisterValidation("even", func(fl validator.FieldLevel) bool {
		ran++
		ok := fl.Field().Int()%2 == 0
		return ok
	}))
	_, err = Decode[evenCfg](t.Context(), map[string]any{"count": 3}, WithValidator(v))
	require.ErrorIs(t, err, ErrValidation)
	got, err := Decode[evenCfg](t.Context(), map[string]any{"count": 4}, WithValidator(v))
	require.NoError(t, err)
	assert.Equal(t, 4, got.Count)
	assert.Equal(t, 2, ran)

	got2, err := Load[configtest.MisspeltRuleConfig](t.Context(), WithSkipValidation())
	require.NoError(t, err)
	assert.Zero(t, got2.Count)
}

// A panic in the caller's own code — a rule it registered — is not a
// declaration problem and still panics.
func TestDefaultValidator_CallerPanicsAreTheirs(t *testing.T) {
	type boomCfg struct {
		Count int `config:"count" validate:"boom"`
	}
	v := validator.New()
	require.NoError(t, v.RegisterValidation("boom", func(validator.FieldLevel) bool { panic("caller rule") }))
	assert.PanicsWithValue(t, "caller rule", func() {
		_, _ = Load[boomCfg](t.Context(), WithValidator(v))
	})
}

type unreadInner struct {
	Port int `validate:"requird"`
}

type unreadSkippedCfg struct {
	Name  string      `config:"name"`
	Inner unreadInner `config:"-"`
}

type unreadText struct {
	Host string `validate:"hostnam"`
}

func (u *unreadText) UnmarshalText(b []byte) error { u.Host = string(b); return nil }

type unreadTextCfg struct {
	Addr unreadText `config:"addr"`
}

type unreadEmbedded struct {
	Port int `config:"port" validate:"requird"`
}

type unreadEmbeddedCfg struct {
	unreadEmbedded `config:",squash"`
}

type unreadSectionCfg struct {
	Outer unreadOuter `config:"outer"`
}

type unreadOuter struct {
	Inner unreadInner `config:"inner"`
}

// The pre-check reads the tags the default validator reads on every
// validation, as it descends, not as config's schema does: a struct config
// skips (config:"-") or decodes whole from text is still validated field by
// field, and so are an embedded struct and a section's sections.
func TestDefaultValidator_RefusesUnreadableRulesItDescendsTo(t *testing.T) {
	for _, tc := range []struct {
		name  string
		load  func(ctx context.Context, opts ...Option) error
		field string
	}{
		{"skipped struct", loadErrOpts[unreadSkippedCfg], "field Port of config.unreadInner"},
		{"text unmarshaler struct", loadErrOpts[unreadTextCfg], "field Host of config.unreadText"},
		{"embedded struct", loadErrOpts[unreadEmbeddedCfg], "field Port of config.unreadEmbedded"},
		{"nested section", loadErrOpts[unreadSectionCfg], "field Port of config.unreadInner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := 0
			src, err := NewMapProvider(func(context.Context) (map[string]any, error) { read++; return nil, nil }, "")
			require.NoError(t, err)
			err = tc.load(t.Context(), WithBaseProvider(src, nil))
			require.ErrorIs(t, err, ErrSchema)
			assert.Contains(t, err.Error(), tc.field)
			assert.Zero(t, read, "refused before any source is read")
		})
	}
}

func loadErrOpts[T any](ctx context.Context, opts ...Option) error {
	_, err := Load[T](ctx, opts...)
	return err
}

type unreadElem struct {
	Port int `config:"port" validate:"maxx=9"`
}

type unreadNoDiveCfg struct {
	Items map[string]unreadElem `config:"items"`
	List  []unreadElem          `config:"list" validate:"min=0"`
}

type unreadStructOnlyCfg struct {
	Elem unreadOnly `config:"elem" validate:"structonly"`
}

type unreadOnly struct {
	Inner unreadElem `config:"inner"`
}

type unreadStructOnlyReadCfg struct {
	Elem unreadElem `config:"elem" validate:"structonly"`
}

type unreadKeyedCfg struct {
	Keyed map[unreadKey]int `config:"keyed" validate:"dive,keys,endkeys"`
}

type unreadKey struct {
	Name string `validate:"maxx=1"`
}

func (k unreadKey) MarshalText() ([]byte, error) {
	text := []byte(k.Name)
	return text, nil
}

func (k *unreadKey) UnmarshalText(b []byte) error { k.Name = string(b); return nil }

// A rule the validator never reads is not refused: a collection's elements
// without a dive, the fields' values of a struct a structonly rule reaches
// (whose own tags it reads), a map key struct whose keys rules end at
// endkeys.
func TestDefaultValidator_LeavesUnreadRulesAlone(t *testing.T) {
	got, err := Decode[unreadNoDiveCfg](t.Context(), map[string]any{
		"items": map[string]any{"a": map[string]any{"port": 1}},
		"list":  []any{map[string]any{"port": 2}},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, got.Items["a"].Port)
	assert.Equal(t, 2, got.List[0].Port)

	_, err = Decode[unreadStructOnlyCfg](t.Context(), map[string]any{"elem": map[string]any{"inner": map[string]any{"port": 1}}})
	require.NoError(t, err)
	_, err = Decode[unreadStructOnlyReadCfg](t.Context(), nil)
	require.ErrorIs(t, err, ErrSchema, "structonly still reads the struct's own tags")
	assert.Contains(t, err.Error(), "field Port of config.unreadElem")

	keyed, err := Decode[unreadKeyedCfg](t.Context(), map[string]any{"keyed": map[string]any{"ab": 1}})
	require.NoError(t, err)
	assert.Equal(t, 1, keyed.Keyed[unreadKey{Name: "ab"}])
}

// libInner's rule is registered on a validator other than config's, as a
// library's own type may carry.
type libInner struct {
	Host string `validate:"lib_host"`
}

type behindPointerCfg struct {
	Name   string    `config:"name"`
	Handle *libInner `config:"-"`
}

type behindSliceCfg struct {
	Items []libInner `config:"items" validate:"dive"`
}

type behindMapCfg struct {
	Items map[string]libInner `config:"items" validate:"dive,keys,min=1,endkeys"`
}

type behindArrayPointerCfg struct {
	Items [1]*libInner `config:"-" validate:"dive"`
}

type behindOmitEmptyCfg struct {
	Lib libInner `config:"-" validate:"omitempty"`
}

// valuerInner is validated as the string it returns, not as its fields.
type valuerInner struct {
	Host string `validate:"lib_host"`
}

func (v valuerInner) ValidatorValue() any { return v.Host }

type behindValuerCfg struct {
	Lib valuerInner `config:"-"`
}

// The validator reads a struct behind a pointer, a slice, a map or an
// interface, or beneath omitempty, only when a value puts one there, and a
// struct that names its own ValidatorValue never: the pre-check leaves
// their tags alone, and a config that leaves them out loads. A value that
// does put one there meets the tag when validation does, as ErrSchema.
func TestDefaultValidator_LeavesNilableEdgesToValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		empty func(context.Context) error
		set   func(context.Context) error
	}{
		{"pointer", func(ctx context.Context) error {
			_, err := Decode[behindPointerCfg](ctx, map[string]any{"name": "x"})
			return err
		}, func(ctx context.Context) error {
			_, err := Load[behindPointerCfg](ctx, WithPostLoad(func(_ context.Context, c *behindPointerCfg) error {
				c.Handle = &libInner{Host: "h"}
				return nil
			}))
			return err
		}},
		{"slice", func(ctx context.Context) error {
			_, err := Decode[behindSliceCfg](ctx, nil)
			return err
		}, func(ctx context.Context) error {
			_, err := Decode[behindSliceCfg](ctx, map[string]any{"items": []any{map[string]any{"host": "h"}}})
			return err
		}},
		{"map", func(ctx context.Context) error {
			_, err := Decode[behindMapCfg](ctx, nil)
			return err
		}, func(ctx context.Context) error {
			_, err := Decode[behindMapCfg](ctx, map[string]any{"items": map[string]any{"a": map[string]any{"host": "h"}}})
			return err
		}},
		{"pointer in an array", func(ctx context.Context) error {
			_, err := Decode[behindArrayPointerCfg](ctx, nil)
			return err
		}, func(ctx context.Context) error {
			_, err := Load[behindArrayPointerCfg](ctx, WithPostLoad(func(_ context.Context, c *behindArrayPointerCfg) error {
				c.Items[0] = &libInner{Host: "h"}
				return nil
			}))
			return err
		}},
		{"omitempty", func(ctx context.Context) error {
			_, err := Decode[behindOmitEmptyCfg](ctx, nil)
			return err
		}, func(ctx context.Context) error {
			_, err := Load[behindOmitEmptyCfg](ctx, WithPostLoad(func(_ context.Context, c *behindOmitEmptyCfg) error {
				c.Lib.Host = "h"
				return nil
			}))
			return err
		}},
		{"validator value", func(ctx context.Context) error {
			_, err := Load[behindValuerCfg](ctx, WithPostLoad(func(_ context.Context, c *behindValuerCfg) error {
				c.Lib.Host = "h"
				return nil
			}))
			return err
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.empty != nil {
				require.NoError(t, tc.empty(t.Context()))
			}
			if tc.set != nil {
				var err error
				require.NotPanics(t, func() { err = tc.set(t.Context()) })
				require.ErrorIs(t, err, ErrSchema)
				assert.Contains(t, err.Error(), "Undefined validation function 'lib_host' on field 'Host'")
			}
		})
	}
}

type applyDiveOnIntCfg struct {
	Count int `config:"count" validate:"dive"`
}

type diveSection struct {
	Count int `config:"count" validate:"dive"`
}

type keysOnSliceSection struct {
	List []string `config:"list" validate:"dive,keys,min=1,endkeys"`
}

type misappliedDiveCfg struct {
	Name      string             `config:"name"`
	Count     int                `config:"count" validate:"dive"`
	List      []string           `config:"list" validate:"omitempty,dive,keys,min=1,endkeys"`
	Matrix    [][]int            `config:"matrix" validate:"dive,dive,dive"`
	Pointer   *int               `config:"pointer" validate:"dive"`
	KeyDive   map[string]int     `config:"key_dive" validate:"dive,keys,dive,endkeys"`
	ValueDive map[string]int     `config:"value_dive" validate:"dive,keys,min=1,endkeys,dive"`
	Section   diveSection        `config:"section"`
	Skipped   keysOnSliceSection `config:"-"`
}

type appliedDivesCfg struct {
	Ints     []int            `config:"ints" validate:"dive,min=1"`
	Lists    map[string][]int `config:"lists" validate:"dive,keys,min=1,endkeys,dive,min=0"`
	Arrays   [][2]int         `config:"arrays" validate:"dive,dive"`
	Pointers []*[]int         `config:"pointers" validate:"dive,dive"`
	Dynamic  []any            `config:"dynamic" validate:"dive,dive"`
	Labels   map[string]int   `config:"labels" validate:"dive,keys,min=1"`
}

// A dive a field's tag takes on a kind it cannot walk — a dive on an int,
// keys after a dive on a slice — is wrong whatever the field holds, so a
// field the validator reads on every validation has it refused before any
// source is read, by field and rule, though the validator would only panic
// on it once the field held something to walk.
func TestDefaultValidator_RefusesDivesThatCannotApply(t *testing.T) {
	read := 0
	src, err := NewMapProvider(func(context.Context) (map[string]any, error) { read++; return nil, nil }, "")
	require.NoError(t, err)
	_, err = Load[misappliedDiveCfg](t.Context(), WithBaseProvider(src, nil))
	require.ErrorIs(t, err, ErrSchema)
	assert.Zero(t, read, "refused before any source is read")
	for _, want := range []string{
		"field Count of config.misappliedDiveCfg has a validate tag the validator cannot apply: dive on int, which is not a slice, an array or a map",
		"field List of config.misappliedDiveCfg has a validate tag the validator cannot apply: keys after a dive on []string, which is not a map",
		"field Matrix of config.misappliedDiveCfg has a validate tag the validator cannot apply: dive on int,",
		"field Pointer of config.misappliedDiveCfg has a validate tag the validator cannot apply: dive on int,",
		"field KeyDive of config.misappliedDiveCfg has a validate tag the validator cannot apply: dive on string,",
		"field ValueDive of config.misappliedDiveCfg has a validate tag the validator cannot apply: dive on int,",
		"field Count of config.diveSection has a validate tag the validator cannot apply: dive on int,",
		"field List of config.keysOnSliceSection has a validate tag the validator cannot apply: keys after a dive on []string,",
	} {
		assert.Contains(t, err.Error(), want)
	}
	assert.NotContains(t, err.Error(), "Name")

	got, err := Decode[appliedDivesCfg](t.Context(), map[string]any{
		"ints":     []any{1},
		"lists":    map[string]any{"a": []any{0}},
		"arrays":   []any{[]any{1, 2}},
		"pointers": []any{[]any{1}},
		"dynamic":  []any{[]any{"x"}},
		"labels":   map[string]any{"b": 1},
	})
	require.NoError(t, err, "dives that apply are not refused")
	assert.Equal(t, []int{1}, got.Ints)
}

type arrayOfLibCfg struct {
	Items [1]libInner `config:"-" validate:"dive"`
}

type arrayOfDiveSectionCfg struct {
	Sections [2]diveSection `config:"sections" validate:"dive"`
}

type arrayOfKeysOnSliceCfg struct {
	Sections [1]keysOnSliceSection `config:"-" validate:"dive"`
}

type emptyArraysCfg struct {
	Lib      [0]libInner    `config:"-" validate:"dive"`
	Sections [0]diveSection `config:"-" validate:"dive"`
	Ints     [0]int         `config:"-" validate:"dive,dive"`
	Keys     [0]string      `config:"-" validate:"dive,keys,min=1,endkeys"`
}

// An array of one or more elements holds them on every validation, so a
// dive into it reaches each element's struct as a field held by value does:
// an unreadable tag or a misapplied dive there is refused before any source
// is read. An array of no elements is never walked, and nothing beneath its
// dive is refused.
func TestDefaultValidator_ArraysAreReachedByLength(t *testing.T) {
	for _, tc := range []struct {
		name string
		load func(context.Context, Option) error
		want string
	}{
		{"unreadable tag in an element", func(ctx context.Context, src Option) error {
			_, err := Load[arrayOfLibCfg](ctx, src)
			return err
		}, "field Host of config.libInner has a validate tag the validator cannot read: Undefined validation function 'lib_host'"},
		{"dive on an element's int", func(ctx context.Context, src Option) error {
			_, err := Load[arrayOfDiveSectionCfg](ctx, src)
			return err
		}, "field Count of config.diveSection has a validate tag the validator cannot apply: dive on int,"},
		{"keys on an element's empty slice", func(ctx context.Context, src Option) error {
			_, err := Load[arrayOfKeysOnSliceCfg](ctx, src)
			return err
		}, "field List of config.keysOnSliceSection has a validate tag the validator cannot apply: keys after a dive on []string,"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := 0
			src, err := NewMapProvider(func(context.Context) (map[string]any, error) { read++; return nil, nil }, "")
			require.NoError(t, err)
			err = tc.load(t.Context(), WithBaseProvider(src, nil))
			require.ErrorIs(t, err, ErrSchema)
			assert.Contains(t, err.Error(), tc.want)
			assert.Zero(t, read, "refused before any source is read")
		})
	}

	_, err := Decode[emptyArraysCfg](t.Context(), nil)
	require.NoError(t, err)
}

type behindDivePointerCfg struct {
	Section *diveSection `config:"section"`
}

type behindKeysSliceCfg struct {
	Items []keysOnSliceSection `config:"items" validate:"dive"`
}

// The same dive in a struct the validator reaches only through a value is
// left to validation, which names the field it was validating by key; the
// field's value is never shown.
func TestDefaultValidator_DiveBehindAnEdgeNamesItsField(t *testing.T) {
	_, err := Decode[behindDivePointerCfg](t.Context(), nil)
	require.NoError(t, err)
	_, err = Decode[behindDivePointerCfg](t.Context(), map[string]any{"section": map[string]any{"count": 4242}})
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "a validate tag of config.behindDivePointerCfg does not apply to its field at section.count: dive error! can't dive on a non slice or map")
	assert.NotContains(t, err.Error(), "4242")

	_, err = Decode[behindKeysSliceCfg](t.Context(), map[string]any{"items": []any{map[string]any{"list": []any{"secret-ish"}}}})
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "does not apply to its field at items[0].list: runtime error: invalid memory address or nil pointer dereference")
	assert.NotContains(t, err.Error(), "secret-ish")
}

type panickyValue struct{ N int }

func (panickyValue) Validate() error { panic("caller method") }

type callerMethodCfg struct {
	Value panickyValue `config:"value" validate:"validateFn"`
}

// A key check meets the same rule: its error is the declaration's, as it
// is, and no key's or batch's — whether the pre-check refuses the tag before
// the candidate decodes or validation meets it behind a pointer the edit
// sets.
func TestDefaultValidator_KeyCheckRuleThatCannotApplyIsSchemaError(t *testing.T) {
	upFront := "dive on int, which is not a slice, an array or a map"
	atValidation := "does not apply to its field at section.count: dive error! can't dive on a non slice or map"
	tests := []struct {
		name  string
		check func() error
		want  string
	}{
		{"DecodeKey up front", func() error { _, err := DecodeKey[applyDiveOnIntCfg](t.Context(), "count", 1); return err }, upFront},
		{"CheckKey up front", func() error {
			err := CheckKey[applyDiveOnIntCfg](t.Context(), "count", 1)
			return err
		}, upFront},
		{"DecodeEdits up front", func() error {
			_, err := DecodeEdits[applyDiveOnIntCfg](t.Context(), nil, map[string]any{"count": 1})
			return err
		}, upFront},
		{"DecodeKey at validation", func() error {
			_, err := DecodeKey[behindDivePointerCfg](t.Context(), "section.count", 1)
			return err
		}, atValidation},
		{"CheckKey at validation", func() error {
			err := CheckKey[behindDivePointerCfg](t.Context(), "section.count", 1)
			return err
		}, atValidation},
		{"DecodeEdits at validation", func() error {
			_, err := DecodeEdits[behindDivePointerCfg](t.Context(), nil, map[string]any{"section.count": 1})
			return err
		}, atValidation},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			require.NotPanics(t, func() { err = tt.check() })
			require.ErrorIs(t, err, ErrSchema)
			assert.Contains(t, err.Error(), tt.want)
			require.NotErrorIs(t, err, ErrValidation)
			var ke *KeyError
			assert.NotErrorAs(t, err, &ke)
			var ee *EditsError
			assert.NotErrorAs(t, err, &ee)
		})
	}
}

// A panic raised by the caller's own code that the default validator calls
// — a validateFn rule's method — is the caller's and still panics.
func TestDefaultValidator_CallerMethodPanicsAreTheirs(t *testing.T) {
	assert.PanicsWithValue(t, "caller method", func() {
		_, _ = Decode[callerMethodCfg](t.Context(), map[string]any{"value": map[string]any{"n": 1}})
	})
}

type paramsLimits struct {
	Low  int `config:"low"`
	High int `config:"high" validate:"gtefield=Low"`
}

type paramsShared struct {
	Mode string `config:"mode"`
}

type paramsCfg struct {
	paramsShared `config:",squash"`

	MinWait time.Duration `config:"min_wait"`
	MaxWait time.Duration `config:"max_wait" validate:"gtefield=MinWait"`

	Store struct {
		Type   string `config:"type"`
		Bucket string `config:"bucket" validate:"required_if=Type s3"`
		Region string `config:"region" validate:"required_unless=Type local"`
		Owner  string `config:"owner" validate:"required_with=Bucket Region"`
		Notes  string `config:"notes" validate:"excluded_with_all=Bucket Region"`
	} `config:"store"`

	Limits paramsLimits   `config:"limits"`
	Pools  []paramsLimits `config:"pools" validate:"dive"`
	Cap    int            `config:"cap" validate:"ltecsfield=Limits.High"`
	Label  string         `config:"label" validate:"fieldcontains=Mode"`
	Proxy  string         `config:"proxy" validate:"required_if=Mode 'via proxy'"`
	Unseen string         `config:"unseen" validate:"eqfield=Missing"`

	Secret  string `config:"secret" sensitive:"true"`
	Backup  string `config:"backup" validate:"required_if=Secret open"`
	Mirror  string `config:"mirror" validate:"nefield=Secret"`
	Contact string `config:"contact" validate:"required_without_all=Secret Mode"`
}

// A summary names the fields a cross-field rule refers to by key, as it
// names the field that failed. A rule that compares against a sensitive
// field's value shows no param.
func TestValidation_NamesCrossFieldParamsByKey(t *testing.T) {
	values := map[string]any{
		"mode":     "via proxy",
		"min_wait": "2s",
		"max_wait": "1s",
		"store":    map[string]any{"type": "s3", "notes": "n", "bucket": "", "region": "", "owner": ""},
		"limits":   map[string]any{"low": 5, "high": 1},
		"pools":    []map[string]any{{"low": 3, "high": 2}},
		"cap":      9,
		"label":    "plain",
		"unseen":   "x",
		"secret":   "open",
		"mirror":   "open",
		"backup":   "",
		"contact":  "",
		"proxy":    "",
	}
	_, err := Load[paramsCfg](t.Context(), WithDefaults(values))
	require.Error(t, err)
	for _, want := range []string{
		"max_wait(gtefield=min_wait)",
		"store.bucket(required_if=store.type s3)",
		"store.region(required_unless=store.type local)",
		"limits.high(gtefield=limits.low)",
		"pools[0].high(gtefield=pools[0].low)",
		"cap(ltecsfield=limits.high)",
		"label(fieldcontains=mode)",
		"proxy(required_if=mode 'via proxy')",
		"unseen(eqfield=Missing)",
		"backup(required_if)",
		"mirror(nefield=secret)",
	} {
		assert.Contains(t, err.Error(), want)
	}
	assert.NotContains(t, err.Error(), "open")
}

// Lists of fields name every field by key.
func TestValidation_NamesFieldListParamsByKey(t *testing.T) {
	values := map[string]any{"store": map[string]any{"bucket": "b", "region": "r", "notes": "n"}}
	_, err := Load[paramsCfg](t.Context(), WithDefaults(values), WithPostLoad(func(_ context.Context, c *paramsCfg) error {
		c.Mode, c.Secret, c.Contact = "", "", ""
		return nil
	}))
	require.Error(t, err)
	for _, want := range []string{
		"store.owner(required_with=store.bucket store.region)",
		"store.notes(excluded_with_all=store.bucket store.region)",
		"contact(required_without_all=secret mode)",
	} {
		assert.Contains(t, err.Error(), want)
	}
}

type rootSection struct {
	Port int `config:"port" validate:"min=1"`
}

// unnamedRoot has no type name, so the validator's namespaces for it start
// at the field: DB.Port, not unnamedRoot.DB.Port.
type unnamedRoot = struct {
	Port    int          `config:"port"`
	Min     int          `config:"min"`
	Max     int          `config:"max" validate:"gtefield=Min"`
	DB      rootSection  `config:"db"`
	Section *diveSection `config:"section"`
}

// genericRoot's type name holds its type argument's: genericRoot[time.Duration].
type genericRoot[T any] struct {
	Value T           `config:"value"`
	Port  int         `config:"port"`
	DB    rootSection `config:"db"`
}

// A failure is named by its own key under a root type of any name: one with
// none, and a generic one whose name holds a qualified type argument. A
// root field sharing the failed field's name is not the one named.
func TestValidation_NamesFieldsUnderAnyRootTypeName(t *testing.T) {
	_, err := Load[unnamedRoot](t.Context(), WithDefaults(map[string]any{
		"port": 5, "min": 3, "max": 1, "db": map[string]any{"port": 0},
	}))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "configuration validation failed: max(gtefield=min), db.port(min=1)")

	_, err = Load[genericRoot[time.Duration]](t.Context(), WithDefaults(map[string]any{
		"port": 5, "db": map[string]any{"port": 0},
	}))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "configuration validation failed: db.port(min=1)")

	_, err = Load[unnamedRoot](t.Context(), WithDefaults(map[string]any{
		"max": 1, "db": map[string]any{"port": 1}, "section": map[string]any{"count": 1},
	}))
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "does not apply to its field at section.count: dive error!")
}

// selfPointer points at itself: its chain of pointers ends nowhere.
type selfPointer *selfPointer

type cycNode struct {
	Name     string              `config:"name"`
	Next     *cycNode            `config:"next"`
	Prev     *cycNode            `config:"prev"`
	Children map[string]*cycNode `config:"children" validate:"dive"`
}

type cycSection struct {
	Port int         `config:"port"`
	Back *cycSection `config:"back"`
}

type cycCfg struct {
	Name    string      `config:"name"`
	Section *cycSection `config:"section"`
	Self    selfPointer `config:"-"`
	Any     any         `config:"-"`
	Chain   *cycNode    `config:"-"`
	Tree    *cycNode    `config:"-"`
	Parent  *cycCfg     `config:"-"`
	Valued  cycValuer   `config:"-"`
}

// cycValuer is validated as the node it returns.
type cycValuer struct{ node *cycNode }

func (v cycValuer) ValidatorValue() any { return v.node }

// A value holding a cycle on a path the default validator walks would keep
// it walking forever — spinning on a pointer that holds its own address,
// or recursing through a struct graph until the stack overflows and the
// process dies. The load refuses it with ErrValidation, naming the field
// where the cycle closes and the field it leads back to, and never the
// value.
func TestValidation_RefusesAValueHoldingACycle(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*cycCfg)
		want string
	}{
		{"pointer holding its own address", func(c *cycCfg) {
			var p selfPointer
			p = &p
			c.Self = p
		}, "Self holds a cycle back to Self"},
		{"interface holding a pointer to itself", func(c *cycCfg) {
			var a any
			a = &a
			c.Any = a
		}, "Any holds a cycle back to Any"},
		{"doubly linked structs", func(c *cycCfg) {
			a, b := &cycNode{Name: "a"}, &cycNode{Name: "b"}
			a.Next, b.Prev = b, a
			c.Chain = a
		}, "Chain.next.prev holds a cycle back to Chain"},
		{"map entry under a dive", func(c *cycCfg) {
			n := &cycNode{Name: "root"}
			n.Children = map[string]*cycNode{"self": n}
			c.Tree = n
		}, "Tree.children[self] holds a cycle back to Tree"},
		{"keyed section", func(c *cycCfg) {
			c.Section = &cycSection{Port: 1}
			c.Section.Back = c.Section
		}, "section.back holds a cycle back to section"},
		{"the config itself", func(c *cycCfg) { c.Parent = c }, "Parent holds a cycle back to $"},
		{"a validator value", func(c *cycCfg) {
			n := &cycNode{Name: "v"}
			n.Next = n
			c.Valued = cycValuer{node: n}
		}, "Valued.next holds a cycle back to Valued"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load[cycCfg](t.Context(), WithPostLoad(func(_ context.Context, c *cycCfg) error {
				tc.set(c)
				return nil
			}))
			require.ErrorIs(t, err, ErrValidation)
			require.NotErrorIs(t, err, ErrSchema)
			assert.Contains(t, err.Error(), tc.want)
			assert.NotContains(t, err.Error(), "0x", "no address is shown")
		})
	}
}

type cycUnwalkedCfg struct {
	Name     string     `config:"name"`
	Skipped  *cycNode   `config:"-" validate:"-"`
	NoStruct *cycNode   `config:"-" validate:"nostructlevel"`
	Only     *cycNode   `config:"-" validate:"structonly"`
	List     []*cycNode `config:"-"`
	hidden   *cycNode
}

type cycSharedCfg struct {
	Name  string     `config:"name"`
	A     *cycNode   `config:"-"`
	B     *cycNode   `config:"-"`
	Nodes []*cycNode `config:"-" validate:"dive"`
}

// A cycle the validator never walks into is not refused: behind
// validate:"-", nostructlevel or structonly, in a collection without a
// dive, or in an unexported field. Nor is a value that reaches one struct
// along several paths without returning to it.
func TestValidation_LoadsWhatTheValidatorNeverWalksInACycle(t *testing.T) {
	looped := func() *cycNode {
		n := &cycNode{Name: "n"}
		n.Next = n
		return n
	}
	_, err := Load[cycUnwalkedCfg](t.Context(), WithPostLoad(func(_ context.Context, c *cycUnwalkedCfg) error {
		c.Skipped, c.NoStruct, c.Only, c.List, c.hidden = looped(), looped(), looped(), []*cycNode{looped()}, looped()
		return nil
	}))
	require.NoError(t, err)

	_, err = Load[cycSharedCfg](t.Context(), WithPostLoad(func(_ context.Context, c *cycSharedCfg) error {
		// A diamond: two paths from top to bottom, every node reached
		// through two fields and both list entries.
		bottom := &cycNode{Name: "bottom"}
		mid := &cycNode{Name: "mid", Next: bottom, Prev: bottom}
		top := &cycNode{Name: "top", Next: mid, Prev: mid, Children: map[string]*cycNode{"a": mid, "b": bottom}}
		c.A, c.B, c.Nodes = top, top, []*cycNode{top, top}
		return nil
	}))
	require.NoError(t, err)
}

type cycPanickyValuer struct{ N int }

func (cycPanickyValuer) ValidatorValue() any { panic("caller valuer") }

type cycPanickyCfg struct {
	Value cycPanickyValuer `config:"value"`
}

// A panic raised by the caller's ValidatorValue is the caller's.
func TestValidation_ValuerPanicIsTheCallers(t *testing.T) {
	assert.PanicsWithValue(t, "caller valuer", func() {
		_, _ = Load[cycPanickyCfg](t.Context())
	})
}

type cycAnyCfg struct {
	Name  string `config:"name"`
	Extra any    `config:"-"`
}

// A config whose only path to a cycle is an interface is walked, and a self
// pointer a hook puts there refused.
func TestValidation_RefusesACycleInAnInterface(t *testing.T) {
	_, err := Load[cycAnyCfg](t.Context(), WithPostLoad(func(_ context.Context, c *cycAnyCfg) error {
		var a any
		a = &a
		c.Extra = a
		return nil
	}))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "Extra holds a cycle back to Extra")
}

func TestWithPostLoad_RunsAndMutates(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: hello\n")

	cfg, err := Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error {
			c.Derived = strings.ToUpper(c.Raw)
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Derived != "HELLO" {
		t.Errorf("Derived = %q, want %q", cfg.Derived, "HELLO")
	}
}

// The hook must run BEFORE validation, otherwise a field only the hook can
// populate can never satisfy validate:"required". This is the ordering the
// whole option exists for.
func TestWithPostLoad_RunsBeforeValidation(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: hello\n")

	// Without the hook, Derived is empty and validation must fail.
	_, err := Load[configtest.PostLoadConfig](t.Context(), WithRequiredFile(path))
	if err == nil {
		t.Fatal("expected validation to fail with Derived unset")
	} else if !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation, got: %v", err)
	}

	// With the hook, Derived is populated by the time the validator sees it.
	_, err = Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error {
			c.Derived = c.Raw
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// Secrets are injected before the hook, so a hook may derive from a resolved
// secret value.
func TestWithPostLoad_RunsAfterSecrets(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: hello\n")

	cfg, err := Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithSecretPopulator(func(_ context.Context, target any) error {
			target.(*configtest.PostLoadConfig).Secret = "resolved"
			return nil
		}),
		WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error {
			if c.Secret != "resolved" {
				err := fmt.Errorf("hook ran before secrets: Secret = %q", c.Secret)
				return err
			}
			c.Derived = c.Secret + "-derived"
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Derived != "resolved-derived" {
		t.Errorf("Derived = %q, want %q", cfg.Derived, "resolved-derived")
	}
}

func TestWithPostLoad_ErrorAbortsLoad(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: hello\n")
	sentinel := errors.New("derivation blew up")

	_, err := Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithPostLoad(func(_ context.Context, _ *configtest.PostLoadConfig) error { return sentinel }),
	)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !errors.Is(err, ErrPostLoad) {
		t.Errorf("expected ErrPostLoad, got: %v", err)
	}
	msg := err.Error()
	sentinelMsg := sentinel.Error()
	if !strings.Contains(msg, sentinelMsg) {
		t.Errorf("error should carry the hook's message, got: %v", err)
	}
}

func TestWithPostLoad_MultipleHooksRunInOrder(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: a\n")

	cfg, err := Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error { c.Derived = c.Raw + "1"; return nil }),
		WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error { c.Derived += "2"; return nil }),
		WithPostLoad(func(_ context.Context, c *configtest.PostLoadConfig) error { c.Derived += "3"; return nil }),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Derived != "a123" {
		t.Errorf("Derived = %q, want %q (hooks must run in registration order)", cfg.Derived, "a123")
	}
}

func TestWithPostLoad_FirstErrorStopsTheChain(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: a\n")
	var ran []string

	_, err := Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithPostLoad(func(_ context.Context, _ *configtest.PostLoadConfig) error { ran = append(ran, "first"); return nil }),
		WithPostLoad(func(_ context.Context, _ *configtest.PostLoadConfig) error {
			ran = append(ran, "second")
			err := errors.New("stop here")
			return err
		}),
		WithPostLoad(func(_ context.Context, _ *configtest.PostLoadConfig) error { ran = append(ran, "third"); return nil }),
	)
	if err == nil {
		t.Fatal("expected an error")
	}
	if len(ran) != 2 || ran[0] != "first" || ran[1] != "second" {
		t.Errorf("ran = %v, want [first second] — the third hook must not run", ran)
	}
}

// A hook typed for one struct handed to a load of another is caller error, but
// it must surface as a described error rather than a panic.
func TestWithPostLoad_TypeMismatchIsAnError(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: a\n")

	_, err := Load[configtest.PostLoadConfig](t.Context(),
		WithRequiredFile(path),
		WithPostLoad(func(_ context.Context, _ *configtest.ListenConfig) error { return nil }),
	)
	if err == nil {
		t.Fatal("expected an error for a mistyped hook")
	}
	if !errors.Is(err, ErrPostLoad) {
		t.Errorf("expected ErrPostLoad, got: %v", err)
	}
}

func TestWithPostLoad_ReceivesCallerContext(t *testing.T) {
	path := configtest.WriteYAML(t, "raw: a\n")
	type ctxKey struct{}
	ctx := context.WithValue(t.Context(), ctxKey{}, "carried")

	_, err := Load[configtest.PostLoadConfig](ctx,
		WithRequiredFile(path),
		WithPostLoad(func(hookCtx context.Context, c *configtest.PostLoadConfig) error {
			got := hookCtx.Value(ctxKey{})
			if got != "carried" {
				err := fmt.Errorf("hook ctx value = %v, want %q", got, "carried")
				return err
			}
			c.Derived = "ok"
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
