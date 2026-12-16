//go:build unit

package filter

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseFacetTag_RefusesWhatNoQueryCounts(t *testing.T) {
	for tag, want := range map[string]string{
		"range:,":          "range 1 is empty",
		"range:0-50,,50+":  "range 2 is empty",
		"range:50-10":      `range "50-10": its minimum is not below its maximum`,
		"range:10-10":      `range "10-10": its minimum is not below its maximum`,
		"range:NaN+":       `range "NaN+" has a non-finite bound`,
		"range:0-Inf":      `range "0-Inf" has a non-finite bound`,
		"range:0-100,5-20": `ranges "0-100" and "5-20" overlap`,
		"range:50+,0-60":   `ranges "0-60" and "50+" overlap`,
		"range:0-5,0-5":    `range "0-5" is declared twice`,
		"terms:0":          "terms facet limit 0 is below 1",
		"terms:-5":         "terms facet limit -5 is below 1",
	} {
		t.Run(tag, func(t *testing.T) {
			_, err := parseFacetTag(tag)
			assert.EqualError(t, err, want)
		})
	}
}

// ValidateFacetTag and schema generation refuse the same tags, for the same
// reason.
func TestValidateFacetTag_AgreesWithTheSchema(t *testing.T) {
	for _, tag := range []string{"", "terms", "terms:20", "range:0-50,50+", "terms:0", "terms:many", "range:", "range:50-10", "range:0-100,5-20", "histogram"} {
		t.Run(tag, func(t *testing.T) {
			_, generated := parseFacetTag(tag)
			err := ValidateFacetTag(tag)
			if generated == nil {
				require.NoError(t, err)
				return
			}
			assert.EqualError(t, err, fmt.Sprintf("facet:%q: %v", tag, generated))
		})
	}
}

func TestParseFacetTag_ReadsWellFormedTags(t *testing.T) {
	terms, err := parseFacetTag("terms")
	require.NoError(t, err)
	assert.Equal(t, 0, terms.Limit)

	// A struct tag is not request input: its limit has no cap.
	big, err := parseFacetTag("terms:99999999")
	require.NoError(t, err)
	assert.Equal(t, 99999999, big.Limit)

	ranges, err := parseFacetTag("range:-10-0, 0-50 ,50+")
	require.NoError(t, err)
	keys := make([]string, 0, len(ranges.Ranges))
	for _, r := range ranges.Ranges {
		keys = append(keys, r.Key)
	}
	assert.Equal(t, []string{"-10-0", "0-50", "50+"}, keys)
}
