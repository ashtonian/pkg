package jsonvalue_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/jsonvalue"
)

func TestFreshReplacesWithoutMutatingAliases(t *testing.T) {
	old := map[string]int{"old": 1}
	value := old
	require.NoError(t, jsonvalue.UnmarshalFresh([]byte(`{"new":2}`), &value))
	assert.Equal(t, map[string]int{"new": 2}, value)
	assert.Equal(t, map[string]int{"old": 1}, old)

	slice := []int{8, 9, 10}
	alias := slice
	require.NoError(t, jsonvalue.UnmarshalFresh([]byte(`[1]`), &slice))
	assert.Equal(t, []int{1}, slice)
	assert.Equal(t, []int{8, 9, 10}, alias)

	record := struct{ Old, New int }{Old: 1}
	require.NoError(t, jsonvalue.UnmarshalFresh([]byte(`{"New":2}`), &record))
	assert.Zero(t, record.Old)
	assert.Equal(t, 2, record.New)
}

func TestFreshFailurePreservesDestinationAndErrorType(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		check       func(*testing.T, error)
	}{
		{"type", `{"new":3,"bad":"integer"}`, func(t *testing.T, err error) {
			var target *json.UnmarshalTypeError
			assert.ErrorAs(t, err, &target)
		}},
		{"syntax", `{"new":3,`, func(t *testing.T, err error) {
			var target *json.SyntaxError
			assert.ErrorAs(t, err, &target)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := map[string]int{"old": 1}
			alias := value
			err := jsonvalue.UnmarshalFresh([]byte(tc.input), &value)
			require.Error(t, err)
			tc.check(t, err)
			assert.Equal(t, map[string]int{"old": 1}, value)
			assert.Equal(t, map[string]int{"old": 1}, alias)
		})
	}
}

// A destination holding its zero value is decoded in place; a failure part
// way leaves it zero, as a fresh value's failure leaves it untouched.
func TestZeroDestinationFailureLeavesZero(t *testing.T) {
	var counts map[string]int
	var typeErr *json.UnmarshalTypeError
	require.ErrorAs(t, jsonvalue.UnmarshalFresh([]byte(`{"new":3,"bad":"integer"}`), &counts), &typeErr)
	assert.Nil(t, counts)

	var record struct{ A, B int }
	require.Error(t, jsonvalue.UnmarshalFresh([]byte(`{"A":1,"B":"x"}`), &record))
	assert.Zero(t, record)

	var custom customValue
	require.ErrorIs(t, jsonvalue.UnmarshalFresh([]byte(`"reject"`), &custom), errDecode)
	assert.Zero(t, custom)

	var absent map[string]int
	require.Error(t, jsonvalue.UnmarshalPresent([]byte("null"), &absent))
	assert.Nil(t, absent)

	var raw json.RawMessage
	require.NoError(t, jsonvalue.UnmarshalPresent([]byte(`{"a":1}`), &raw))
	assert.JSONEq(t, `{"a":1}`, string(raw))
	require.NoError(t, jsonvalue.UnmarshalFresh([]byte(`"accept"`), &custom))
	assert.Equal(t, 42, custom.Value)
}

// selfAddressed records the receiver its UnmarshalJSON is called on, which
// must hold its zero value.
type selfAddressed struct{ Receiver *selfAddressed }

func (v *selfAddressed) UnmarshalJSON([]byte) error {
	if v.Receiver != nil {
		err := errors.New("receiver was not zero")
		return err
	}
	v.Receiver = v
	return nil
}

// A zero destination is the receiver itself; a set one is replaced by a
// fresh value its receiver decoded, as before.
func TestReceiverIsTheZeroDestinationOrAFreshValue(t *testing.T) {
	var zero selfAddressed
	require.NoError(t, jsonvalue.UnmarshalFresh([]byte(`{}`), &zero))
	assert.Same(t, &zero, zero.Receiver)

	set := selfAddressed{Receiver: &selfAddressed{}}
	previous := set.Receiver
	require.NoError(t, jsonvalue.UnmarshalFresh([]byte(`{}`), &set))
	require.NotNil(t, set.Receiver)
	assert.NotSame(t, &set, set.Receiver)
	assert.NotSame(t, previous, set.Receiver)
}

// Presence holds for a zero destination as for a set one: a decoded nil
// map, slice, pointer or interface is refused and the destination stays
// nil, while an empty document, a raw null and a scalar's null are kept.
func TestPresenceOfAZeroDestination(t *testing.T) {
	for _, target := range []any{new(map[string]int), new([]int), new(*int), new(any)} {
		require.Error(t, jsonvalue.UnmarshalPresent([]byte("null"), target))
		assert.True(t, reflect.ValueOf(target).Elem().IsNil(), "%T", target)
		require.NoError(t, jsonvalue.UnmarshalFresh([]byte("null"), target))
		assert.True(t, reflect.ValueOf(target).Elem().IsNil(), "%T", target)
	}
	var value map[string]any
	require.NoError(t, jsonvalue.UnmarshalPresent([]byte("{}"), &value))
	assert.NotNil(t, value)
	assert.Empty(t, value)
	var raw json.RawMessage
	require.NoError(t, jsonvalue.UnmarshalPresent([]byte("null"), &raw))
	assert.JSONEq(t, "null", string(raw))
	var scalar int
	require.NoError(t, jsonvalue.UnmarshalPresent([]byte("null"), &scalar))
	assert.Zero(t, scalar)
}

// Decoding into a zero destination allocates no fresh value: one
// allocation fewer than the same decode into a set destination.
func TestZeroDestinationAllocatesNoFreshValue(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector drops pooled decoders at random, which allocates")
	}
	doc := []byte(`{"a":1}`)
	one := json.RawMessage(`1`)
	var zeroErr, setErr error
	var zero, set json.RawMessage
	inPlace := testing.AllocsPerRun(100, func() {
		zero = nil
		zeroErr = jsonvalue.UnmarshalPresent(doc, &zero)
	})
	fresh := testing.AllocsPerRun(100, func() {
		set = one
		setErr = jsonvalue.UnmarshalPresent(doc, &set)
	})
	require.NoError(t, zeroErr)
	require.NoError(t, setErr)
	// AllocsPerRun's averages are whole numbers.
	assert.Equal(t, int(fresh)-1, int(inPlace))
}

var errDecode = errors.New("custom decoder rejected value")

type customValue struct{ Value int }

func (v *customValue) UnmarshalJSON(data []byte) error {
	if v.Value != 0 {
		err := errors.New("receiver was not fresh")
		return err
	}
	v.Value = 42
	if string(data) == `"reject"` {
		return errDecode
	}
	return nil
}

func TestFreshCustomDecoderUsesFreshReceiverAndPreservesCause(t *testing.T) {
	value := customValue{Value: 7}
	require.ErrorIs(t, jsonvalue.UnmarshalFresh([]byte(`"reject"`), &value), errDecode)
	assert.Equal(t, 7, value.Value)
	require.NoError(t, jsonvalue.UnmarshalFresh([]byte(`"accept"`), &value))
	assert.Equal(t, 42, value.Value)
}

func TestInvalidDestination(t *testing.T) {
	for _, decode := range []struct {
		name string
		call func([]byte, any) error
	}{
		{"fresh", jsonvalue.UnmarshalFresh}, {"present", jsonvalue.UnmarshalPresent},
	} {
		t.Run(decode.name, func(t *testing.T) {
			for _, target := range []any{nil, "not a pointer", (*string)(nil)} {
				var invalid *json.InvalidUnmarshalError
				assert.ErrorAs(t, decode.call([]byte(`"text"`), target), &invalid)
			}
		})
	}
}

func TestPresenceRejectsNilWithoutReplacement(t *testing.T) {
	number := 7
	for _, tc := range []struct {
		name         string
		target, want any
	}{
		{"map", new(map[string]int{"old": 1}), new(map[string]int{"old": 1})},
		{"slice", new([]int{1}), new([]int{1})},
		{"pointer", new(&number), new(&number)},
		{"interface", new(any("retained")), new(any("retained"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Error(t, jsonvalue.UnmarshalPresent([]byte("null"), tc.target))
			assert.Equal(t, tc.want, tc.target)
			require.NoError(t, jsonvalue.UnmarshalFresh([]byte("null"), tc.target))
			assert.True(t, reflect.ValueOf(tc.target).Elem().IsNil())
		})
	}
}

func TestPresenceRetainsEmptyValuesAndRawNull(t *testing.T) {
	value := map[string]any{"old": true}
	require.NoError(t, jsonvalue.UnmarshalPresent([]byte("{}"), &value))
	assert.NotNil(t, value)
	assert.Empty(t, value)
	slice := []int{1}
	require.NoError(t, jsonvalue.UnmarshalPresent([]byte("[]"), &slice))
	assert.NotNil(t, slice)
	assert.Empty(t, slice)
	raw := json.RawMessage(`{"old":true}`)
	require.NoError(t, jsonvalue.UnmarshalPresent([]byte("null"), &raw))
	assert.Equal(t, json.RawMessage("null"), raw)
	scalar := 7
	require.NoError(t, jsonvalue.UnmarshalPresent([]byte("null"), &scalar))
	assert.Zero(t, scalar)
}
