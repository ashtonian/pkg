// Package semantics holds the HTTP rules more than one layer applies: safe
// methods, header folding and media type keys.
package semantics

import (
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strings"
)

// MethodQuery is the QUERY method's name.
const MethodQuery = "QUERY"

// IdempotencyKeyHeader is the request header that names a write's
// idempotency key.
const IdempotencyKeyHeader = "Idempotency-Key"

// IsSafeMethod reports whether method only reads (RFC 9110 section 9.2.1),
// QUERY included.
func IsSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, MethodQuery:
		return true
	}
	return false
}

// HeaderValuesFold includes non-canonical keys written directly into a
// Header map. They reach the wire too, so identity and cache restrictions
// must not silently omit them. Sorting makes duplicate spellings stable.
func HeaderValuesFold(h http.Header, name string) []string {
	var keys []string
	for key := range h {
		if strings.EqualFold(key, name) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var values []string
	for _, key := range keys {
		values = append(values, h[key]...)
	}
	return values
}

// MediaTypeKey returns a media type's type/subtype, lowercase and without
// parameters, the form HTTP compares case-insensitively (RFC 9110 §8.3.1).
// A value mime.ParseMediaType rejects, malformed parameters included, or
// one without a subtype has no key: a header two parsers could read
// differently never selects a decoder.
func MediaTypeKey(value string) (string, error) {
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		return "", err
	}
	_, subtype, ok := strings.Cut(mediaType, "/")
	if !ok || subtype == "" {
		err = fmt.Errorf("media type %q has no subtype", value)
		return "", err
	}
	return mediaType, nil
}

// Redirects and cache keys must preserve the same representation fields.
func QueryContentHeaders() [4]string {
	names := [4]string{"Content-Type", "Content-Encoding", "Content-Language", "Content-Location"}
	return names
}
