package httpx

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
)

// targetKey is the store key of req's URI and caller. GET and QUERY share it,
// so that one invalidation reaches both.
func (t *CacheTransport) targetKey(req *http.Request) string {
	detected := t.detectedCredentials(req.Header)
	key := t.partitionKey(req, detected)
	return key
}

// invalidationKeys are the target keys under which the caller of req, an
// unsafe request, may have stored its URI. A write can carry a credential the
// reads did not, a CSRF token above all, so besides the write's own partition
// they name the one without each detected credential and the one without any.
func (t *CacheTransport) invalidationKeys(req *http.Request) []string {
	detected := t.detectedCredentials(req.Header)
	keys := []string{t.partitionKey(req, detected)}
	for i := range detected {
		others := slices.Concat(detected[:i], detected[i+1:])
		keys = append(keys, t.partitionKey(req, others))
	}
	if len(detected) > 1 {
		keys = append(keys, t.partitionKey(req, nil))
	}
	return keys
}

// detectedCredentials returns the canonical names, sorted, of the headers in h
// that hold a credential by their name and are not identity headers already.
func (t *CacheTransport) detectedCredentials(h http.Header) []string {
	var names []string
	for key := range h {
		name := http.CanonicalHeaderKey(key)
		if slices.Contains(t.identityHeaders, name) {
			continue
		}
		if t.credentialHeaders.isCredentialHeader(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	return names
}

// partitionKey is the store key of req's URI for the caller its identity
// headers and the detected ones name.
func (t *CacheTransport) partitionKey(req *http.Request, detected []string) string {
	var id strings.Builder
	for _, names := range [...][]string{t.identityHeaders, detected} {
		for _, name := range names {
			for _, value := range headerValuesFold(req.Header, name) {
				id.WriteString(name)
				id.WriteByte(':')
				id.WriteString(value)
				id.WriteByte('\n')
			}
		}
	}
	target := *req.URL
	target.Host = effectiveHost(req)
	target.Fragment, target.RawFragment = "", ""
	key := http.MethodGet + " " + target.String()
	idLen := id.Len()
	if idLen > 0 {
		sum := sha256.Sum256([]byte(id.String()))
		key += " id:" + hex.EncodeToString(sum[:])
	}
	return key
}

// isSetCookieHeader reports whether name is a response header that sets a
// cookie, which belongs to the one caller whose request reached the origin.
func isSetCookieHeader(name string) bool {
	canonical := http.CanonicalHeaderKey(name)
	ok := canonical == "Set-Cookie" || canonical == "Set-Cookie2"
	return ok
}

func deleteSetCookies(h http.Header) {
	for name := range h {
		if isSetCookieHeader(name) {
			delete(h, name)
		}
	}
}

func copySetCookies(to, from http.Header) {
	for name, values := range from {
		if isSetCookieHeader(name) {
			to[name] = slices.Clone(values)
		}
	}
}
