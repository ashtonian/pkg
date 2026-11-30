package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkout writes files, by slash-separated path, under a new directory and
// returns it.
func checkout(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		require.NoError(t, err)
		err = os.WriteFile(path, []byte(content), 0o644)
		require.NoError(t, err)
	}
	return dir
}

// release is a checkout of example.com/m at a release: its root package, an
// internal package, and a nested module, all in one workspace.
func release(t *testing.T, root, internal, nested string) string {
	t.Helper()
	dir := checkout(t, map[string]string{
		"go.work":           "go 1.27.0\n\nuse (\n\t./m\n\t./m/nested\n)\n",
		"m/go.mod":          "module example.com/m\n\ngo 1.27.0\n",
		"m/m.go":            "package m\n\n" + root,
		"m/internal/x/x.go": "package x\n\n" + internal,
		"m/nested/go.mod":   "module example.com/m/nested\n\ngo 1.27.0\n",
		"m/nested/n.go":     "package nested\n\n" + nested,
	})
	return dir
}

func compareDirs(t *testing.T, oldDir, newDir string) (Report, int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), oldDir, newDir, &stdout, &stderr)
	var report Report
	if code != exitFailed {
		err := json.Unmarshal(stdout.Bytes(), &report)
		require.NoError(t, err, stdout.String())
	}
	return report, code, stderr.String()
}

func TestCompare_ReportsTheModulesOwnPackagesAlone(t *testing.T) {
	// The internal package and the nested module change incompatibly too,
	// and neither is the module's API.
	oldDir := release(t, "func A() {}\n\nfunc B() {}\n", "func X() {}\n", "func N() {}\n")
	newDir := release(t, "func A() {}\n\nfunc C() {}\n", "func X(int) {}\n", "")

	report, code, stderr := compareDirs(t, filepath.Join(oldDir, "m"), filepath.Join(newDir, "m"))

	assert.Equal(t, exitIncompatible, code, stderr)
	assert.Equal(t, []string{"B: removed"}, report.Incompatible)
	assert.Equal(t, []string{"C: added"}, report.Compatible)
	assert.Equal(t, "example.com/m", report.Old.Module)
	assert.Equal(t, []string{"example.com/m"}, report.New.Packages)
	assert.Equal(t, filepath.Join(filepath.Dir(report.New.Dir), "go.work"), report.New.Workspace)
}

func TestCompare_ExitsZeroWhenEveryChangeIsCompatible(t *testing.T) {
	oldDir := release(t, "func A() {}\n", "", "")
	newDir := release(t, "func A() {}\n\n// B is new.\nfunc B() {}\n", "", "")

	report, code, stderr := compareDirs(t, filepath.Join(oldDir, "m"), filepath.Join(newDir, "m"))

	assert.Equal(t, exitCompatible, code, stderr)
	assert.Empty(t, report.Incompatible)
	assert.Equal(t, []string{"B: added"}, report.Compatible)
}

func TestCompare_LoadsAModuleItsWorkspaceLeavesOutAlone(t *testing.T) {
	files := func(body string) map[string]string {
		return map[string]string{
			"go.work":       "go 1.27.0\n\nuse ./other\n",
			"other/go.mod":  "module example.com/other\n\ngo 1.27.0\n",
			"other/o.go":    "package other\n",
			"tool/go.mod":   "module example.com/tool\n\ngo 1.27.0\n",
			"tool/tool.go":  "package tool\n\n" + body,
			"tool/x/x.go":   "package x\n",
			"tool/x/doc.go": "// Package x is a second package.\npackage x\n",
		}
	}
	oldDir := checkout(t, files("func T() {}\n"))
	newDir := checkout(t, files("func T(int) {}\n"))

	report, code, stderr := compareDirs(t, filepath.Join(oldDir, "tool"), filepath.Join(newDir, "tool"))

	assert.Equal(t, exitIncompatible, code, stderr)
	assert.Empty(t, report.Old.Workspace)
	assert.Empty(t, report.New.Workspace)
	assert.Equal(t, []string{"example.com/tool", "example.com/tool/x"}, report.New.Packages)
	assert.Equal(t, []string{"T: changed from func() to func(int)"}, report.Incompatible)
}

func TestCompare_IgnoresTheCallersWorkspace(t *testing.T) {
	oldDir := release(t, "func A() {}\n", "", "")
	newDir := release(t, "func A() {}\n", "", "")
	t.Setenv("GOWORK", "off")

	report, code, stderr := compareDirs(t, filepath.Join(oldDir, "m"), filepath.Join(newDir, "m"))

	assert.Equal(t, exitCompatible, code, stderr)
	assert.NotEmpty(t, report.Old.Workspace)
	assert.NotEmpty(t, report.New.Workspace)
}

func TestCompare_FailsOnAPackageThatDoesNotTypeCheck(t *testing.T) {
	oldDir := release(t, "func A() {}\n", "", "")
	newDir := release(t, "func A() { undefined() }\n", "", "")

	_, code, stderr := compareDirs(t, filepath.Join(oldDir, "m"), filepath.Join(newDir, "m"))

	assert.Equal(t, exitFailed, code)
	assert.Contains(t, stderr, "example.com/m:")
	assert.Contains(t, stderr, "undefined")
}

func TestCompare_FailsWithoutAModule(t *testing.T) {
	dir := checkout(t, map[string]string{"a.go": "package a\n"})

	_, code, stderr := compareDirs(t, dir, dir)

	assert.Equal(t, exitFailed, code)
	assert.Contains(t, stderr, "go.mod")
}
