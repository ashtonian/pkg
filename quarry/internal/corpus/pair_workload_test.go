//go:build integration

package corpus

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPairWorkReads(t *testing.T) {
	for _, tt := range []struct {
		name, header     string
		decoded, fetched float64
	}{
		{"apply reads reported outside the node tree", "rows decoded from KV: 20 (888 B, 5 gRPC calls)", 20, 20},
		{"streamer fetch ahead", "rows decoded from KV: 20 (1.3 KiB, 2,020 KVs, 9 gRPC calls)", 20, 2020},
		{"large counters", "rows decoded from KV: 40,198,012 (1.7 GiB, 797 gRPC calls)", 40198012, 40198012},
		{"no rows", "rows decoded from KV: 0 (0 B, 0 gRPC calls)", 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			decoded, fetched := pairWorkReads(t, Cockroach, wlPlan{raw: tt.header})
			assert.InDelta(t, tt.decoded, decoded, 0)
			assert.InDelta(t, tt.fetched, fetched, 0)
		})
	}
}
