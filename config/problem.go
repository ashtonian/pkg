package config

import (
	"errors"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
)

// Problem is an error as data, for a status endpoint or a stats snapshot: its
// category and its message.
type Problem struct {
	// Kind is the error's category: one of the Kind* constants.
	Kind string `json:"kind"`
	// Message is the error's text. The package's own text quotes no value
	// meant for a sensitive field; text from your providers, secret
	// populator, hooks and validator is yours, as written.
	Message string `json:"message"`
}

// Problem kinds: the category sentinel an error wraps.
const (
	KindApply          = "apply"           // ErrApply
	KindValidation     = "validation"      // ErrValidation
	KindFileRead       = "file_read"       // ErrFileRead
	KindFileParse      = "file_parse"      // ErrFileParse
	KindSource         = "source"          // ErrSource
	KindSecretProvider = "secret_provider" // ErrSecretProvider
	KindPostLoad       = "post_load"       // ErrPostLoad
	KindSchema         = "schema"          // ErrSchema
	KindKey            = "key"             // ErrKey
	KindOption         = "option"          // ErrOption
	// KindUnknown is any other error: an ended context, a reloader that is
	// stopped or busy, and the own error of the load given to reload.NewFunc.
	// Match those with errors.Is.
	KindUnknown = "unknown"
)

// Diagnose returns err as a [Problem]: the category of the sentinel it wraps
// and its message. A reload's error is categorized by what failed beneath
// reload.ErrFailed, and a reload.ApplyError is KindApply whatever its causes
// wrap. A nil error has no problem.
func Diagnose(err error) *Problem {
	if err == nil {
		return nil
	}
	kind := KindUnknown
	for _, c := range []struct {
		sentinel error
		kind     string
	}{
		{cfgerr.ErrApply, KindApply},
		{ErrValidation, KindValidation},
		{ErrFileParse, KindFileParse},
		{ErrFileRead, KindFileRead},
		{ErrSource, KindSource},
		{ErrSecretProvider, KindSecretProvider},
		{ErrPostLoad, KindPostLoad},
		{ErrSchema, KindSchema},
		{ErrKey, KindKey},
		{ErrOption, KindOption},
	} {
		if errors.Is(err, c.sentinel) {
			kind = c.kind
			break
		}
	}
	diagnose := &Problem{Kind: kind, Message: err.Error()}
	return diagnose
}
