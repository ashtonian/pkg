//go:build !race

package msgpackjson

import "testing"

// Marshal allocates the document it returns and nothing for a row or a map in
// it. The race detector empties the buffer pool at random, so the count holds
// only without it.
func TestMarshalAllocations(t *testing.T) {
	for _, tt := range []struct {
		name  string
		value any
	}{
		{"page of 100 rows", samplePage()},
		{"message with maps", sampleEvent()},
	} {
		for _, codec := range []*Codec{New(), New(WithBinaryTypes())} {
			allocated := testing.AllocsPerRun(100, func() {
				_, err := codec.Marshal(tt.value)
				if err != nil {
					t.Fatal(err)
				}
			})
			if allocated > 2 {
				t.Errorf("%s with %+v: %v allocations", tt.name, codec.options, allocated)
			}
		}
	}
}
