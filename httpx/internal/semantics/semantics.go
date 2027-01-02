// Package semantics holds the HTTP rules more than one layer applies: safe
// methods, header folding, media type keys and Retry-After.
package semantics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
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
//
// The values can be h's own slice: read them, and clone what outlives h or
// goes into another header.
func HeaderValuesFold(h http.Header, name string) []string {
	found, spellings := "", 0
	for key := range h {
		if strings.EqualFold(key, name) {
			found = key
			spellings++
		}
	}
	switch spellings {
	case 0:
		return nil
	case 1:
		values := slices.Clip(h[found])
		return values
	}
	keys := make([]string, 0, spellings)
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

// HasHeaderValueFold reports whether h has a value under one of names, in any
// spelling. It reads h once, however many names there are.
func HasHeaderValueFold(h http.Header, names []string) bool {
	for key, values := range h {
		if len(values) == 0 {
			continue
		}
		for _, name := range names {
			if strings.EqualFold(key, name) {
				return true
			}
		}
	}
	return false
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

// RetryAfter returns how long a response's Retry-After header asks the client
// to wait, given as delay-seconds or an HTTP-date (RFC 9110 section 10.2.3).
// A date in the past asks for no wait, and a delay too long for a
// time.Duration is the longest one. It reports false when the header is
// missing or is neither form.
func RetryAfter(h http.Header) (time.Duration, bool) {
	v := h.Get("Retry-After")
	if v == "" {
		return 0, false
	}
	seconds, err := strconv.ParseInt(v, 10, 64)
	switch {
	case err == nil && seconds < 0:
		return 0, false
	case err == nil && seconds > int64(math.MaxInt64/time.Second),
		errors.Is(err, strconv.ErrRange) && v[0] >= '0' && v[0] <= '9':
		return time.Duration(math.MaxInt64), true
	case err == nil:
		delay := time.Duration(seconds) * time.Second
		return delay, true
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return 0, false
	}
	delay := max(time.Until(at), 0)
	return delay, true
}

// encodedKey is the context key of compress.WithoutDecoding's declaration.
type encodedKey struct{}

// DeclareEncoded is ctx with compress.WithoutDecoding's declaration.
func DeclareEncoded(ctx context.Context) context.Context {
	declared := context.WithValue(ctx, encodedKey{}, true)
	return declared
}

// DeclaredEncoded reports whether ctx carries compress.WithoutDecoding's
// declaration.
func DeclaredEncoded(ctx context.Context) bool {
	declared, _ := ctx.Value(encodedKey{}).(bool)
	return declared
}
