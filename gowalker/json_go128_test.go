//go:build go1.28

package gowalker_test

// stoppedEarly is the name encoding/json gives, from Go 1.28, a field whose
// tag name a backslash or quote ends: its Go name, the tag naming nothing.
func stoppedEarly(_, goName string) string {
	return goName
}
