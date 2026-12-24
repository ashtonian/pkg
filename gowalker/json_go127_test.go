//go:build !go1.28

package gowalker_test

// stoppedEarly is the name Go 1.27's encoding/json gives a field whose tag
// name a backslash or quote ends: the name's leading identifier.
func stoppedEarly(identifier, _ string) string {
	return identifier
}
