// Package cfgerr holds the category sentinels that config's internal packages
// return. The root package declares each under the same name, with its
// documentation, as the same value.
//
// It imports no other package of config.
package cfgerr

import "errors"

var (
	// ErrValidation is config.ErrValidation.
	ErrValidation = errors.New("configuration validation failed")
	// ErrSchema is config.ErrSchema.
	ErrSchema = errors.New("invalid configuration schema")
	// ErrKey is config.ErrKey.
	ErrKey = errors.New("invalid configuration key")
)
