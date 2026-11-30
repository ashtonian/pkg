//go:build unit

package core_test

import (
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// The key's bytes are a persisted format: an index on parse_network_key
// holds keys an earlier release wrote, and SQLite trusts a deterministic
// function to produce them again. Each vector is derived from the
// documented layout, not from NetworkKey: the family (4 or 6), the network
// address, the prefix length, then the address. A change to any of them
// fails here, and needs a REINDEX of every such index.
func TestNetworkKey_BytesArePinned(t *testing.T) {
	tests := []struct {
		text string
		key  string
	}{
		{"0.0.0.0/0", "04" + "00000000" + "00" + "00000000"},
		{"10.0.0.1", "04" + "0a000001" + "20" + "0a000001"},
		{"10.0.0.1/24", "04" + "0a000000" + "18" + "0a000001"},
		{"10.0.0.1/32", "04" + "0a000001" + "20" + "0a000001"},
		{"::/0", "06" + "00000000000000000000000000000000" + "00" + "00000000000000000000000000000000"},
		{"::ffff:10.0.0.1", "06" + "00000000000000000000ffff0a000001" + "80" + "00000000000000000000ffff0a000001"},
		{"2001:DB8::5/64", "06" + "20010db8000000000000000000000000" + "40" + "20010db8000000000000000000000005"},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			key, err := core.NetworkKey(tt.text)
			require.NoError(t, err)
			assert.Equal(t, tt.key, hex.EncodeToString(key))
		})
	}
}

func TestNetworkKey_RefusesTextNoNetworkValue(t *testing.T) {
	for _, text := range []string{"", "ten", "10.0.0.256", "10.0.0.0/33", "fe80::1%eth0"} {
		_, err := core.NetworkKey(text)
		assert.Error(t, err, text)
	}
}
