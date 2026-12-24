//go:build !go1.28

package gowalker

// encoding/json on Go 1.27, where Go 1.28 differs: json_go128.go states the
// same rules for that release, and the build takes the file of the Go that
// compiles it.
const (
	// jsonNamesLeadingIdentifier: a tag name that a backslash, quote or
	// backtick ends names the field by its leading Go identifier, so
	// json:"a\"b" names "a".
	jsonNamesLeadingIdentifier = true
	// jsonReadsNullIntegerKey: the member name "null" reads into an integer
	// map key as zero.
	jsonReadsNullIntegerKey = true
)
