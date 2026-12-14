//go:build unit

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A command line without a schema file to read is refused with the usage
// and exit status 2, before anything is read or written.
func TestRun_RefusesACommandLineWithoutASchema(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"no flags", nil, "-schema is required"},
		{"an empty -schema", []string{"-schema", ""}, "-schema is required"},
		{"the file without its flag", []string{"schemas.json"}, `unexpected argument "schemas.json"`},
		{"an unknown flag", []string{"-schema", "schemas.json", "-rows", "x=y"}, "flag provided but not defined: -rows"},
		{"a repeated row", []string{"-schema", "schemas.json", "-row", "items=example.org/sdk.Item", "-row", "items=example.org/sdk.Other"}, "expected a unique resource=import/path.Type"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			status := run(tt.args, &stderr)
			assert.Equal(t, exitUsage, status)
			assert.Contains(t, stderr.String(), tt.want)
			assert.Contains(t, stderr.String(), usageMessage)
		})
	}
}

// -h prints the usage and succeeds, as the flag package's commands do.
func TestRun_HelpIsNoFailure(t *testing.T) {
	var stderr bytes.Buffer
	status := run([]string{"-h"}, &stderr)
	assert.Equal(t, exitOK, status)
	assert.Contains(t, stderr.String(), usageMessage)
}

// A schema file that cannot be read, or that generates nothing, fails with
// status 1 and the reason; a valid one writes the resource's catalog.
func TestRun_GeneratesFromTheSchemaFile(t *testing.T) {
	src := t.TempDir()
	schema := filepath.Join(src, "schemas.json")
	require.NoError(t, os.WriteFile(schema, []byte(`{"schemas":[{"version":2,"resource":"items"}]}`), 0o600))
	row := "items=example.org/sdk.Item"

	var stderr bytes.Buffer
	status := run([]string{"-schema", filepath.Join(src, "absent.json"), "-row", row}, &stderr)
	assert.Equal(t, exitFailed, status)
	assert.Contains(t, stderr.String(), "absent.json")

	stderr.Reset()
	status = run([]string{"-schema", schema, "-dir", t.TempDir()}, &stderr)
	assert.Equal(t, exitFailed, status)
	assert.Contains(t, stderr.String(), `missing SDK row for resource "items"`)

	stderr.Reset()
	out := t.TempDir()
	status = run([]string{"-schema", schema, "-dir", out, "-row", row}, &stderr)
	assert.Equal(t, exitOK, status, stderr.String())
	assert.FileExists(t, filepath.Join(out, "itemsq", "catalog_gen.go"))
}
