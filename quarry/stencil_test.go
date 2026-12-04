//go:build unit

package quarry_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// maxStencilsPerRowType bounds the functions the compiler stencils for each
// row type an application binds: every method in the method set of
// *Resource[T], Query[T] and the other generic types they return, and
// every generic function those methods reach, is compiled again for each
// row type, so their number sets what each row type costs to compile.
// Work that does not need T belongs to resourceCore, which is compiled
// once. The bound is the count, the same on darwin/arm64, linux/amd64 and
// linux/arm64, so a change that adds to it raises it here, deliberately.
const maxStencilsPerRowType = 419

// One more row type costs the functions stenciled for it alone: the
// difference between the archives of the probe packages that bind one and
// two row types (internal/stencilprobe).
func TestStencilsPerRowType(t *testing.T) {
	// The probes reach the test only through the go commands it runs, so it
	// reads their sources: go test caches its result keyed on the files it
	// reads, and quarry's own are in its binary.
	for _, dir := range []string{"internal/stencilprobe", "internal/stencilprobe/one", "internal/stencilprobe/two"} {
		sources, err := filepath.Glob(filepath.Join(dir, "*.go"))
		require.NoError(t, err)
		require.NotEmpty(t, sources, dir)
		for _, source := range sources {
			_, err = os.ReadFile(source)
			require.NoError(t, err)
		}
	}
	one := stencilsIn(t, "./internal/stencilprobe/one")
	two := stencilsIn(t, "./internal/stencilprobe/two")
	perType := len(two) - len(one)
	if perType > maxStencilsPerRowType {
		t.Logf("functions stenciled for each of two row types:\n%s", strings.Join(two, "\n"))
	}
	assert.LessOrEqual(t, perType, maxStencilsPerRowType, "functions stenciled per row type: %d for one row type, %d for two", len(one), len(two))
}

// stencilsIn are the instantiated quarry functions in pkg's compiled
// archive: the text symbols of a quarry package, the probe's own excluded,
// that carry type arguments.
func stencilsIn(t *testing.T, pkg string) []string {
	t.Helper()
	listed := quarrytest.GoOutput(t, "list", "-export", "-f", "{{.Export}}", pkg)
	archive := strings.TrimSpace(string(listed))
	require.NotEmpty(t, archive, "go list -export %s names no archive", pkg)
	nm := exec.CommandContext(t.Context(), "go", "tool", "nm", archive)
	symbols, err := nm.Output()
	exitErr, exited := errors.AsType[*exec.ExitError](err)
	if exited {
		t.Fatalf("go tool nm %s: %v: %s", archive, err, exitErr.Stderr)
	}
	require.NoError(t, err, "go tool nm %s", archive)
	const module = "github.com/ashtonian/pkg/quarry"
	const probe = module + "/internal/stencilprobe"
	var stencils []string
	for line := range strings.Lines(string(symbols)) {
		// address, kind, name; a name can hold spaces (a struct's shape).
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		kind := fields[1]
		name := strings.Join(fields[2:], " ")
		text := kind == "T" || kind == "t"
		ours := strings.HasPrefix(name, module) && !strings.HasPrefix(name, probe)
		if !text || !ours || !strings.Contains(name, "[") {
			continue
		}
		stencils = append(stencils, name)
	}
	slices.Sort(stencils)
	return stencils
}
