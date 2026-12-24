package inspect

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The printed config names an entry of a map keyed by any type with text by
// that text.
func TestMapKeys_PrintsNameEntriesByKeyText(t *testing.T) {
	type server struct {
		Host string `config:"host"`
	}
	type cfg struct {
		ByInt map[int]server           `config:"by_int"`
		ByDur map[time.Duration]string `config:"by_dur"`
	}
	printed, err := RedactedMapChecked(&cfg{
		ByInt: map[int]server{80: {Host: "b"}},
		ByDur: map[time.Duration]string{time.Minute: "y"},
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{`by_int["80"].host`: "b", `by_dur["1m0s"]`: "y"}, printed)
}
