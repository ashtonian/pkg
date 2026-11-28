package parsehttp

import (
	"errors"
	"fmt"
	"iter"
	"net/http"
	"strings"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/internal/httpjson"
)

type resourceList struct {
	Resources []string `json:"resources"`
}

type schemaList struct {
	Schemas []*parse.SchemaResponse `json:"schemas"`
}

// SchemaHandler returns a handler that serves the schema document of the
// resource its {resource} path value names, as the request sees it
// (parse.SchemaRegistry.SchemaForContext), or {"resources": [...]}, reg's
// names, on a route without {resource}. The document's revision is its
// ETag, and a request whose If-None-Match names it is answered 304 with no
// body. A resource reg has not registered is 404/E2078; a view function's
// parse error is answered as WriteError answers it, and any other error
// 500/E2121, the error going to the WithErrorHandler hook alone.
func SchemaHandler(reg *parse.SchemaRegistry, opts ...Option) http.HandlerFunc {
	o := newOptions(opts)
	return func(w http.ResponseWriter, r *http.Request) {
		resource := r.PathValue("resource")
		if resource == "" {
			o.serveSchema(w, r, http.StatusOK, resourceList{Resources: reg.ResourceNames()})
			return
		}
		doc, err := reg.SchemaForContext(r.Context(), resource)
		if err != nil {
			o.schemaFailed(w, r, err)
			return
		}
		etag := entityTag(doc.Revision)
		if etag != "" {
			w.Header().Set("ETag", etag)
			if noneMatch(r, etag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		o.serveSchema(w, r, http.StatusOK, doc)
	}
}

// SchemaListHandler returns a handler that serves {"schemas": [...]}, the
// schema document of every resource reg has registered, as the request sees
// each (parse.SchemaRegistry.SchemaForContext); each carries its revision.
// A view function's error fails the list, as SchemaHandler answers it.
func SchemaListHandler(reg *parse.SchemaRegistry, opts ...Option) http.HandlerFunc {
	o := newOptions(opts)
	return func(w http.ResponseWriter, r *http.Request) {
		names := reg.ResourceNames()
		schemas := make([]*parse.SchemaResponse, 0, len(names))
		for _, name := range names {
			doc, err := reg.SchemaForContext(r.Context(), name)
			if err != nil {
				o.schemaFailed(w, r, err)
				return
			}
			schemas = append(schemas, doc)
		}
		o.serveSchema(w, r, http.StatusOK, schemaList{Schemas: schemas})
	}
}

// schemaFailed answers a document SchemaForContext did not give: a parse
// error (E2078, or one a view function returned) as WriteError answers it,
// any other error 500/E2121 with the catalog message only, since the error
// is the application's and may name what a client should not learn.
func (o options) schemaFailed(w http.ResponseWriter, r *http.Request, err error) {
	pe, ok := errors.AsType[*core.ParseError](err)
	if ok {
		o.writeError(w, r, pe)
		return
	}
	code := parse.ECodeSchemaViewFailed
	o.report(r, fmt.Errorf("parsehttp: %w: %w", code, err))
	o.send(w, r, code.ErrorHTTPStatus(), mustEncode(Body{Code: code.String(), Message: code.ErrorMessage()}))
}

// entityTag is revision as a strong entity tag; none for a document without
// a revision, one that does not encode.
func entityTag(revision string) string {
	if revision == "" {
		return ""
	}
	return `"` + revision + `"`
}

// noneMatch reports whether r's If-None-Match names etag: "*", or a tag
// equal to it by the weak comparison a GET's If-None-Match uses (RFC 9110
// §13.1.2), so W/"…" matches too.
func noneMatch(r *http.Request, etag string) bool {
	for _, header := range r.Header.Values("If-None-Match") {
		if strings.TrimSpace(header) == "*" {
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
	return func(yield func(string) bool) {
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
}

// serveSchema answers doc, or 500/E2120 with the catalog message only when
// doc cannot be encoded: the encoding error names Go types, so it goes to the
// hook alone.
func (o options) serveSchema(w http.ResponseWriter, r *http.Request, status int, doc any) {
	body, err := httpjson.Encode(doc)
	if err != nil {
		code := parse.ECodeSchemaEncodingFailed
		o.report(r, fmt.Errorf("parsehttp: encoding schema document: %w: %w", code, err))
		status, body = code.ErrorHTTPStatus(), mustEncode(Body{Code: code.String(), Message: code.ErrorMessage()})
	}
	o.send(w, r, status, body)
}
