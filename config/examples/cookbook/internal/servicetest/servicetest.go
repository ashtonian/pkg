// Package servicetest finds the servers the cookbook's integration tests run
// against: PostgreSQL, Vault and an AWS emulator. `make cookbook-services-up`
// starts them and prints the variables that name them.
package servicetest

import (
	"os"
	"testing"
)

// RequireEnv set to 1 makes an unset variable fail the test that asks for it
// instead of skipping it: a CI job whose coverage is the servers' cannot pass
// without reaching one.
const RequireEnv = "COOKBOOK_REQUIRE_SERVICES"

// Variable is the value of the environment variable name, which says where a
// server is or how to log in to it. Unset, the test skips, unless RequireEnv
// is 1.
func Variable(t testing.TB, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value != "" {
		return value
	}
	required := os.Getenv(RequireEnv)
	if required == "1" {
		t.Fatalf("servicetest: %s is unset and %s=1 requires its server", name, RequireEnv)
	}
	t.Skipf("servicetest: set %s to run this test against its server", name)
	return ""
}
