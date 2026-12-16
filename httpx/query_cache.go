package httpx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"time"
)

// QueryCacheStore stores and indexes each opaque key atomically by target.
// DeleteEntry removes one key. Delete atomically removes the entire target.
// Eviction must also remove index entries.
type QueryCacheStore interface {
	CacheStore
	SetQuery(ctx context.Context, target, key string, value *CachedResponse, ttl time.Duration) error
	DeleteEntry(ctx context.Context, key string) error
}

// WithQueryCache enables QUERY caching up to maxRequestBytes. Zero disables it.
// Use a [QueryCacheStore] and partition tenant and policy headers with
// [WithCacheIdentityHeaders].
func WithQueryCache(maxRequestBytes int64) CacheOption {
	option := func(t *CacheTransport) { t.maxQueryBytes = maxRequestBytes }
	return option
}

// Hash Body itself. GetBody can still point to a previous payload.
func (t *CacheTransport) prepareQuery(req *http.Request) (*http.Request, []byte, error) {
	if t.maxQueryBytes == 0 || req.Body == nil || req.Body == http.NoBody || req.GetBody == nil ||
		req.ContentLength > t.maxQueryBytes || len(req.Trailer) != 0 {
		return req, nil, nil
	}
	types := headerValuesFold(req.Header, "Content-Type")
	if len(types) != 1 || req.URL.Opaque != "" {
		return req, nil, nil
	}
	media, typeErr := mediaTypeKey(types[0])
	if typeErr != nil || strings.Contains(media, "*") {
		return req, nil, nil
	}

	ctx := req.Context()
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		closeRequestBody(req)
		close(closed)
	})
	data, complete, readErr := readUpTo(req.Body, t.maxQueryBytes)
	if !stop() {
		<-closed
		err := ctx.Err()
		return nil, nil, err
	}
	err := ctx.Err()
	if err != nil {
		closeRequestBody(req)
		return nil, nil, err
	}

	out := req.Clone(ctx)
	lengthMismatch := req.ContentLength > 0 && req.ContentLength != int64(len(data))
	if !complete || lengthMismatch || len(data) == 0 {
		var rest io.Reader = req.Body
		if readErr != nil {
			rest = errReader{readErr}
		}
		out.Body = prefixedBody{Reader: io.MultiReader(bytes.NewReader(data), rest), Closer: req.Body}
		return out, nil, nil
	}
	closeRequestBody(req)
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
	for _, name := range queryContentHeaders() {
		values := headerValuesFold(h, name)
		count := binary.BigEndian.AppendUint64(nil, uint64(len(values)))
		_, _ = digest.Write(count)
		for _, value := range values {
			write(value)
		}
	}
	_, _ = digest.Write(data)
	key := MethodQuery + " v1 " + hex.EncodeToString(digest.Sum(nil))
	return key
}
