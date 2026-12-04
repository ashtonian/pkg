//go:build unit || integration

package quarryopenapi_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/quarryopenapi"
)

// oasSchema is the OpenAPI 3.1 schema that validates a document and every
// Schema Object in it against OpenAPI's JSON Schema dialect, as the
// OpenAPI Initiative publishes it (testdata/oas3.1).
const oasSchema = "https://spec.openapis.org/oas/3.1/schema-base/2026-11-05"

// requireValidOpenAPI fails t when doc is no valid OpenAPI 3.1 document.
func requireValidOpenAPI(t *testing.T, doc *quarryopenapi.Document) {
	t.Helper()
	err := validateOpenAPI(t, doc)
	require.NoError(t, err)
}

// validateOpenAPI is why doc is no valid OpenAPI 3.1 document, nil when it
// is one.
func validateOpenAPI(t *testing.T, doc *quarryopenapi.Document) error {
	t.Helper()
	c := jsonschema.NewCompiler()
	files, err := filepath.Glob("testdata/oas3.1/*.json")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, file := range files {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		schema, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		require.NoError(t, err)
		id, _ := schema.(map[string]any)["$id"].(string)
		require.NotEmpty(t, id, "%s names no $id", file)
		require.NoError(t, c.AddResource(id, schema))
	}
	validator, err := c.Compile(oasSchema)
	require.NoError(t, err)
	data, err := json.Marshal(doc)
	require.NoError(t, err)
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	require.NoError(t, err)
	err = validator.Validate(instance)
	return err
}
