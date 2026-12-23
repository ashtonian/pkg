package inspect

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ashtonian/pkg/config/internal/redact"
)

// A field whose name only contains a credential word's letters keeps its
// value in every redacted output; one whose words include it does not.
func TestRedactedMap_JudgesFieldNamesByWords(t *testing.T) {
	type cfg struct {
		Keyspace  string `koanf:"keyspace"`
		Tokenizer string `koanf:"tokenizer"`
		APIKey    string `koanf:"api_key"`
	}
	got := RedactedMap(cfg{Keyspace: "events", Tokenizer: "unicode", APIKey: "k-123"})
	assert.Equal(t, map[string]string{"keyspace": "events", "tokenizer": "unicode", "api_key": redact.Placeholder}, got)
}
