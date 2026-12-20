// Package limit holds the bounds the JSON-model codec and the native decoder
// share: how deep arrays and maps nest, and how much their lengths claim.
package limit

// MaxDepth is how many arrays and maps may nest, encoding/json's bound.
const MaxDepth = 10000
