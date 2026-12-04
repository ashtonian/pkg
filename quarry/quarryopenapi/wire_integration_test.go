//go:build integration

package quarryopenapi_test

import (
	"encoding/json"
	"flag"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/corpus"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
)

var update = flag.Bool("update", false, "rewrite testdata/sdk_wire_openapi.json from the routes the SDK wire fixture was recorded through") //nolint:gochecknoglobals // a test flag

// wireDocumentFixture is the OpenAPI document of the routes quarry's SDK
// wire fixture (sdk_wire.json) was recorded through, which the example
// server's tests replay every recorded exchange against with an OpenAPI
// validator of its own.
const wireDocumentFixture = "../testdata/sdk_wire_openapi.json"

// The wire fixture's document is valid OpenAPI 3.1, and the fixture is
// the document the routes build.
func TestWireDocument_IsRendered(t *testing.T) {
	doc := corpus.WireDocument(t, providertest.Compile(filter.SQLiteDialect{}))
	requireValidOpenAPI(t, doc)
	data, err := json.MarshalIndent(doc, "", "  ")
	require.NoError(t, err)
	data = append(data, '\n')
	if *update {
		require.NoError(t, os.WriteFile(wireDocumentFixture, data, 0o644))
		return
	}
	want, err := os.ReadFile(wireDocumentFixture)
	require.NoError(t, err, "missing fixture; regenerate with -update")
	require.JSONEq(t, string(want), string(data), "the wire document is stale; regenerate with -update")
}
