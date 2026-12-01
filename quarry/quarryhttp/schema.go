package quarryhttp

import (
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/httpjson"
)

// perRequestCaching is the Cache-Control of an answer that depends on the
// request (quarry.SchemaRegistry.HasViews). private keeps it out of shared
// caches, which cannot know what picks the view, and no-cache has a private
// cache revalidate it on every use, by its ETag where it has one, so a
// client whose user or tenant changed is not served the last one's answer.
const perRequestCaching = "private, no-cache"

// cachePerRequest gives an answer that depends on the request
// perRequestCaching, unless the application set a Cache-Control of its own
// before the handler, which knows what picks the view and how long it
// holds.
func cachePerRequest(h http.Header) {
	values := h.Values("Cache-Control")
	if len(values) == 0 {
		h.Set("Cache-Control", perRequestCaching)
	}
}

type resourceList struct {
	Resources []string `json:"resources"`
}

// SchemaHandler returns a handler that serves the schema document of the
// resource its {resource} path value names, as the request sees it
// (quarry.SchemaRegistry.SchemaForContext), or {"resources": [...]}, reg's
// names, on a route without {resource}. It writes the document the
// registry encoded once (quarry.SchemaRegistry.EncodedSchemaForContext), so
// a request costs the view function and the write. The document's revision
// is its ETag, and a request whose If-None-Match names it is answered 304
// with no body. Every answer for a resource registered with views
// (quarry.SchemaRegistry.HasViews) carries Cache-Control: private, no-cache,
// unless the application set a Cache-Control before the handler, which it
// keeps; the handler sets none for any other resource. A resource reg has
// not registered is 404/E2078; a view function's parse error is answered
// as WriteError answers it, and any other error 500/E2121, the error going
// to the WithErrorHandler hook alone.
func SchemaHandler(reg *quarry.SchemaRegistry, opts ...Option) http.HandlerFunc {
	o := newOptions(opts)
	schemaHandler := func(w http.ResponseWriter, r *http.Request) {
		resource := r.PathValue("resource")
		if resource == "" {
			o.serveSchema(w, r, http.StatusOK, resourceList{Resources: reg.ResourceNames()})
			return
		}
		if reg.HasViews(resource) {
			cachePerRequest(w.Header())
		}
		doc, err := reg.EncodedSchemaForContext(r.Context(), resource)
		if err != nil {
			o.schemaFailed(w, r, err)
			return
		}
		etag := doc.ETag()
		w.Header().Set("ETag", etag)
		if noneMatch(r, etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		o.sendDocuments(w, r, "", []quarry.EncodedSchema{doc}, "\n")
	}
	return schemaHandler
}

// SchemaListHandler returns a handler that serves {"schemas": [...]}, the
// schema document of every resource reg has registered, as the request sees
// each (quarry.SchemaRegistry.SchemaForContext); each carries its revision.
// It writes the documents the registry encoded once, as SchemaHandler does,
// and carries SchemaHandler's Cache-Control when any resource is registered
// with views. A view function's error fails the list, as SchemaHandler
// answers it.
func SchemaListHandler(reg *quarry.SchemaRegistry, opts ...Option) http.HandlerFunc {
	o := newOptions(opts)
	schemaListHandler := func(w http.ResponseWriter, r *http.Request) {
		names := reg.ResourceNames()
		if slices.ContainsFunc(names, reg.HasViews) {
			cachePerRequest(w.Header())
		}
		docs := make([]quarry.EncodedSchema, len(names))
		for i, name := range names {
			doc, err := reg.EncodedSchemaForContext(r.Context(), name)
			if err != nil {
				o.schemaFailed(w, r, err)
				return
			}
			docs[i] = doc
		}
		o.sendDocuments(w, r, `{"schemas":[`, docs, "]}\n")
	}
	return schemaListHandler
}

// sendDocuments answers 200 with docs between prefix and suffix, separated
// by commas. The callers' suffixes end with the newline json.Encoder ends a
// value with, so the body is what httpjson.Encode gives for the document,
// or for {"schemas": [...]}.
func (o options) sendDocuments(w http.ResponseWriter, r *http.Request, prefix string, docs []quarry.EncodedSchema, suffix string) {
	n := len(prefix) + len(suffix) + max(len(docs)-1, 0)
	for _, doc := range docs {
		n += doc.Len()
	}
	w.Header().Set("Content-Type", httpjson.MediaType)
	w.Header().Set("Content-Length", strconv.Itoa(n))
	w.WriteHeader(http.StatusOK)
	bw := bodyWriter{w: w}
	bw.writeString(prefix)
	for i, doc := range docs {
		if i > 0 {
			bw.writeString(",")
		}
		bw.writeDocument(doc)
	}
	bw.writeString(suffix)
	if bw.err != nil {
		o.report(r, fmt.Errorf("quarryhttp: writing %d response: %w", http.StatusOK, bw.err))
	}
}

// bodyWriter writes a response body in pieces and keeps the first error,
// past which it writes nothing.
type bodyWriter struct {
	w   io.Writer
	err error
}

func (b *bodyWriter) writeString(s string) {
	if b.err == nil && s != "" {
		_, b.err = io.WriteString(b.w, s)
	}
}

func (b *bodyWriter) writeDocument(doc quarry.EncodedSchema) {
	if b.err == nil {
		_, b.err = doc.WriteTo(b.w)
	}
}

// schemaFailed answers a document EncodedSchemaForContext did not give: a
// parse error (E2078, or one a view function returned) as WriteError
// answers it, a document that does not encode as serveSchema answers one,
// and any other error 500/E2121 with the catalog message only, since the
// error is the application's and may name what a client should not learn.
func (o options) schemaFailed(w http.ResponseWriter, r *http.Request, err error) {
	pe, ok := errors.AsType[*core.ParseError](err)
	if ok {
		o.writeError(w, r, pe)
		return
	}
	if errors.Is(err, quarry.ECodeSchemaEncodingFailed) {
		o.encodingFailed(w, r, fmt.Errorf("quarryhttp: %w", err))
		return
	}
	code := quarry.ECodeSchemaViewFailed
	o.report(r, fmt.Errorf("quarryhttp: %w: %w", code, err))
	status := Status(code)
	o.send(w, r, status, mustEncode(Body{Code: code.String(), Message: code.ErrorMessage()}))
}

// noneMatch reports whether r's If-None-Match names etag: "*", or a tag
// equal to it by the weak comparison a GET's If-None-Match uses (RFC 9110
// §13.1.2), so W/"…" matches too.
func noneMatch(r *http.Request, etag string) bool {
	for _, header := range r.Header.Values("If-None-Match") {
		trimmed := strings.TrimSpace(header)
		if trimmed == "*" {
			return true
		}
		for tag := range entityTags(header) {
			if tag == etag {
				return true
			}
		}
	}
	return false
}

// entityTags are the opaque tags of an If-None-Match list, each with its
// quotes and without a W/ prefix. A quoted tag may hold a comma, so the
// list is read tag by tag rather than split; reading stops at text that is
// no tag.
func entityTags(header string) iter.Seq[string] {
	tags := func(yield func(string) bool) {
		rest := header
		for {
			rest = strings.TrimLeft(rest, " \t,")
			rest = strings.TrimPrefix(rest, "W/")
			if !strings.HasPrefix(rest, `"`) {
				return
			}
			end := strings.IndexByte(rest[1:], '"')
			if end < 0 {
				return
			}
			if !yield(rest[:end+2]) {
				return
			}
			rest = rest[end+2:]
		}
	}
	return tags
}

// serveSchema answers doc, or encodingFailed when doc cannot be encoded.
func (o options) serveSchema(w http.ResponseWriter, r *http.Request, status int, doc any) {
	body, err := httpjson.Encode(doc)
	if err != nil {
		o.encodingFailed(w, r, fmt.Errorf("quarryhttp: encoding schema document: %w: %w", quarry.ECodeSchemaEncodingFailed, err))
		return
	}
	o.send(w, r, status, body)
}

// encodingFailed answers 500/E2120 with the catalog message only: err, a
// schema document's encoding error, names Go types, so it goes to the hook
// alone.
func (o options) encodingFailed(w http.ResponseWriter, r *http.Request, err error) {
	code := quarry.ECodeSchemaEncodingFailed
	o.report(r, err)
	status := Status(code)
	o.send(w, r, status, mustEncode(Body{Code: code.String(), Message: code.ErrorMessage()}))
}
