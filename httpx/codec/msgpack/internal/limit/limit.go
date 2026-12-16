// Package limit holds the nesting bound the JSON-model codec and the native
// decoder share.
package limit

// MaxDepth is how many arrays and maps may nest, encoding/json's bound.
const MaxDepth = 10000
