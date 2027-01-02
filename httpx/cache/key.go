package cache

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/credname"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/semantics"
)

// targetKey is the store key of req's URI and caller. GET and QUERY share it,
// so that one invalidation reaches both.
func (t *Transport) targetKey(req *http.Request) string {
	detected := t.detectedCredentials(req.Header)
	key := t.partitionKey(req, detected)
	return key
}

// invalidationKeys are the target keys under which the caller of req, an
// unsafe request, may have stored its URI. A write can carry a credential the
// reads did not, a CSRF token above all, so besides the write's own partition
// they name the one without each detected credential and the one without any.
func (t *Transport) invalidationKeys(req *http.Request) []string {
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
func (t *Transport) detectedCredentials(h http.Header) []string {
	var names []string
	for key := range h {
		name := http.CanonicalHeaderKey(key)
		if slices.Contains(t.identityHeaders, name) {
			continue
		}
		if t.credentialHeaders.IsCredentialHeader(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	return names
}

// partitionKey is the store key of req's URI for the caller its identity
// headers and the detected ones name. A store may write its keys to disk or to
// a log, so the credentials of the URL are in the digest with the headers' and
// not in what the key shows.
func (t *Transport) partitionKey(req *http.Request, detected []string) string {
	var short [256]byte // holds a caller's identity unless a credential is long
	id := short[:0]
	target := *req.URL
	target.Host = effectiveHost(req)
	target.Fragment, target.RawFragment = "", ""
	if target.User != nil {
		id = appendSecret(id, "userinfo", target.User.String())
		target.User = nil
	}
	shown := t.withoutCredentials(target.RawQuery)
	if shown != target.RawQuery {
		id = appendSecret(id, "query", target.RawQuery)
		target.RawQuery = shown
	}
	var few [8]identityHeader
	held := appendIdentityHeaders(few[:0], req.Header, t.identityHeaders, detected)
	for _, header := range held {
		for _, value := range req.Header[header.key] {
			id = append(id, header.name...)
			id = append(id, ':')
			id = append(id, value...)
			id = append(id, '\n')
		}
	}
	shownTarget := target.String()
	if len(id) == 0 {
		key := http.MethodGet + " " + shownTarget
		return key
	}
	sum := sha256.Sum256(id)
	var digest [2 * sha256.Size]byte
	hex.Encode(digest[:], sum[:])
	key := http.MethodGet + " " + shownTarget + " id:" + string(digest[:])
	return key
}

// identityHeader is a header of a request that a key's digest covers.
type identityHeader struct {
	name string // as the digest names it
	rank int    // the name's place among the names
	key  string // as the request spells it
}

// appendIdentityHeaders adds the headers of h that the names in lists select,
// in the order of the names and, for a name h spells twice, of the spellings.
// It reads h once, however many names there are.
func appendIdentityHeaders(held []identityHeader, h http.Header, lists ...[]string) []identityHeader {
	for key := range h {
		rank := 0
		for _, names := range lists {
			for _, name := range names {
				if strings.EqualFold(key, name) {
					held = append(held, identityHeader{name: name, rank: rank, key: key})
				}
				rank++
			}
		}
	}
	if len(held) < 2 {
		return held
	}
	slices.SortFunc(held, func(a, b identityHeader) int {
		order := cmp.Or(cmp.Compare(a.rank, b.rank), strings.Compare(a.key, b.key))
		return order
	})
	return held
}

// appendSecret adds the part of the URL called part to a key's digest. The space
// keeps it apart from a header, whose name has none.
func appendSecret(id []byte, part, value string) []byte {
	id = append(id, "url "...)
	id = append(id, part...)
	id = append(id, ':')
	id = strconv.AppendQuote(id, value)
	id = append(id, '\n')
	return id
}

// withoutCredentials is a raw query with the value of each parameter that holds
// a credential replaced, or the query itself when none does.
func (t *Transport) withoutCredentials(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	replaced := false
	for pair := range strings.SplitSeq(rawQuery, "&") {
		_, replaced = t.withoutCredential(pair)
		if replaced {
			break
		}
	}
	if !replaced {
		return rawQuery
	}
	pairs := strings.Split(rawQuery, "&")
	for i, pair := range pairs {
		pairs[i], _ = t.withoutCredential(pair)
	}
	shown := strings.Join(pairs, "&")
	return shown
}

// withoutCredential is one parameter of a raw query as a key shows it, and
// whether that differs from pair.
func (t *Transport) withoutCredential(pair string) (shown string, replaced bool) {
	rawName, _, _ := strings.Cut(pair, "=")
	name, err := url.QueryUnescape(rawName)
	// An origin may split at a semicolon, which starts a parameter whose
	// name is not judged here.
	if err != nil || strings.Contains(pair, ";") {
		return credname.Redacted, true
	}
	if t.isSensitiveParam(name) {
		shown = rawName + "=" + credname.Redacted
		return shown, true
	}
	return pair, false
}

func (t *Transport) isSensitiveParam(name string) bool {
	if t.credentialParams.IsCredentialParam(name) {
		return true
	}
	if len(t.sensitiveParams) == 0 {
		return false
	}
	sensitive := slices.Contains(t.sensitiveParams, strings.ToLower(name))
	return sensitive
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

// QueryStore stores and indexes each opaque key atomically by target.
// DeleteEntry removes one key. Delete atomically removes the entire target.
// Eviction must also remove index entries.
//
// Values given to SetQuery are opaque as those given to Set are: see [Store].
// They include indexes of Vary variants, which are not HTTP responses.
type QueryStore interface {
	Store
	SetQuery(ctx context.Context, target, key string, value *Response, ttl time.Duration) error
	DeleteEntry(ctx context.Context, key string) error
}

// WithQuery enables QUERY caching up to maxRequestBytes. Zero disables it.
// Use a [QueryStore] and partition tenant and policy headers with
// [WithIdentityHeaders].
func WithQuery(maxRequestBytes int64) Option {
	option := func(t *Transport) { t.maxQueryBytes = maxRequestBytes }
	return option
}

// Hash Body itself. GetBody can still point to a previous payload.
func (t *Transport) prepareQuery(req *http.Request) (*http.Request, []byte, error) {
	if t.maxQueryBytes == 0 || req.Body == nil || req.Body == http.NoBody || req.GetBody == nil ||
		req.ContentLength > t.maxQueryBytes {
		return req, nil, nil
	}
	types := semantics.HeaderValuesFold(req.Header, "Content-Type")
	if len(types) != 1 || req.URL.Opaque != "" {
		return req, nil, nil
	}
	media, typeErr := semantics.MediaTypeKey(types[0])
	if typeErr != nil || strings.Contains(media, "*") {
		return req, nil, nil
	}

	ctx := req.Context()
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		httpbody.CloseRequestBody(req)
		close(closed)
	})
	data, complete, readErr := httpbody.ReadUpTo(req.Body, req.ContentLength, t.maxQueryBytes)
	if !stop() {
		<-closed
		err := ctx.Err()
		return nil, nil, err
	}
	err := ctx.Err()
	if err != nil {
		httpbody.CloseRequestBody(req)
		return nil, nil, err
	}

	out := req.Clone(ctx)
	lengthMismatch := req.ContentLength > 0 && req.ContentLength != int64(len(data))
	if !complete || lengthMismatch || len(data) == 0 {
		var rest io.Reader = req.Body
		if readErr != nil {
			rest = httpbody.ErrReader{Err: readErr}
		}
		out.Body = httpbody.Prefixed{Reader: io.MultiReader(bytes.NewReader(data), rest), Closer: req.Body}
		return out, nil, nil
	}
	httpbody.CloseRequestBody(req)
	out.GetBody = func() (io.ReadCloser, error) {
		body := io.NopCloser(bytes.NewReader(data))
		return body, nil
	}
	out.Body, _ = out.GetBody()
	return out, data, nil
}

// Length prefixes separate repeated fields from arbitrary body bytes.
func queryEntryKey(target string, h http.Header, data []byte) string {
	digest := sha256.New()
	write := func(value string) {
		size := binary.BigEndian.AppendUint64(nil, uint64(len(value)))
		_, _ = digest.Write(size)
		_, _ = io.WriteString(digest, value)
	}
	write(target)
	for _, name := range semantics.QueryContentHeaders() {
		values := semantics.HeaderValuesFold(h, name)
		count := binary.BigEndian.AppendUint64(nil, uint64(len(values)))
		_, _ = digest.Write(count)
		for _, value := range values {
			write(value)
		}
	}
	_, _ = digest.Write(data)
	key := semantics.MethodQuery + " v1 " + hex.EncodeToString(digest.Sum(nil))
	return key
}
