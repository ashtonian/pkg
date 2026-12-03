//go:build unit || integration

package quarrytest

import (
	"slices"
	"strings"
	"testing"
)

// RequireNoImport fails t when one of pkgs links forbidden, directly or
// through another package, as go list -deps reports it. A test that calls
// it links pkgs too, so a change to what they import changes the test
// binary: go test's cache does not see what the go list subprocess reads.
func RequireNoImport(t *testing.T, forbidden string, pkgs ...string) {
	t.Helper()
	for _, pkg := range pkgs {
		out := GoOutput(t, "list", "-deps", pkg)
		deps := strings.Fields(string(out))
		if !slices.Contains(deps, pkg) {
			t.Fatalf("go list -deps %s did not name the package", pkg)
		}
		if slices.Contains(deps, forbidden) {
			t.Errorf("%s links %s", pkg, forbidden)
		}
	}
}
