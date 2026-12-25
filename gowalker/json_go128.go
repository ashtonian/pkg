//go:build go1.28

package gowalker

// encoding/json from Go 1.28, where Go 1.27 differs: json_go127.go states
// the same rules for that release, and the build takes the file of the Go
// that compiles it.
const (
	// jsonNamesLeadingIdentifier: a tag name that a backslash, quote or
	// backtick ends names nothing, so json:"a\"b" leaves the field its Go
	// name.
	jsonNamesLeadingIdentifier = false
	// jsonReadsNullIntegerKey: the member name "null" reads into no integer
	// map key.
	jsonReadsNullIntegerKey = false
)
