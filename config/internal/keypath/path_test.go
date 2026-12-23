package keypath

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
)

func TestKeyPath_RoundTrip(t *testing.T) {
	for _, key := range []string{
		"db.host",
		"items[0].port",
		`named["primary"].port`,
		`limits["/upload"]`,
		`named["a.b"]["c]d"][3]`,
		`named["0"]`,
		`named[""]`,
		`named["quote\"d"].x`,
		"items[*].port",
	} {
		p, err := Parse(key)
		require.NoError(t, err, key)
		assert.Equal(t, key, p.String())
	}
	for _, bad := range []string{
		"", ".db", "db.", "db..host", "[0]", "db[01]", "db[-1]", "db[x]", `db["x"`, `db["x"]y`, "db.a*b",
	} {
		_, err := Parse(bad)
		assert.ErrorIs(t, err, cfgerr.ErrKey, bad)
	}
}
