package schema

import (
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A location is its name and offsets. reflect.DeepEqual would also compare the
// lookup each holds, which a use at another time of year changes.
func TestSameWhole_Locations(t *testing.T) {
	load := func(name string) *time.Location {
		loc, err := time.LoadLocation(name)
		require.NoError(t, err)
		return loc
	}
	tests := []struct {
		name string
		a, b *time.Location
		want bool
	}{
		{"one zone loaded twice", load("Europe/Paris"), load("Europe/Paris"), true},
		{"two zones on one clock", load("Europe/Paris"), load("Europe/Berlin"), false},
		{"fixed zones of one name", time.FixedZone("shop", 3600), time.FixedZone("shop", 7200), false},
		{"a fixed zone named as a loaded one", time.FixedZone("Europe/Paris", 3600), load("Europe/Paris"), false},
		{"local", time.Local, time.Local, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, SameWhole(reflect.ValueOf(tt.a).Elem(), reflect.ValueOf(tt.b).Elem()))
		})
	}
}
