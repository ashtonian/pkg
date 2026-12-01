package exchange

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
)

// JSONText is a Body that is JSON text already: a binding's JSON encoding
// writes it as it is, its Len bytes through WriteTo, and another encoding
// reads it through MarshalJSON. The schema routes answer with one, so a
// document the registry encoded once is written without being encoded
// again.
type JSONText interface {
	json.Marshaler
	io.WriterTo
	Len() int
}

// perRequestCaching is the Cache-Control of an answer that depends on the
// request (quarry.SchemaRegistry.HasViews). private keeps it out of shared
// caches, which cannot know what picks the view, and no-cache has a private
// cache revalidate it on every use, by its ETag where it has one, so a
// client whose user or tenant changed is not served the last one's answer.
const perRequestCaching = "private, no-cache"

// SchemaRoutes are the routes of reg's schema documents, below where they
// are mounted:
//
//   - GET schemas/{resource}: the document of the resource named, as the
//     request sees it (quarry.SchemaRegistry.SchemaForContext), its
//     revision its ETag, and 304 for an If-None-Match that names it.
//   - GET schemas: {"schemas": [...]}, every resource's document.
//
// They sit apart from a resource's collection, as "schemas/…", so no
// schema path is an item path. Each answers the document the registry
// encoded once (quarry.SchemaRegistry.EncodedSchemaForContext). An answer
// for a resource registered with views (quarry.SchemaRegistry.HasViews)
// carries Cache-Control: private, no-cache, which a binding sends unless
// the application set its own. A resource reg has not registered is 404
// E2078; a view function's parse error is its problem; a document that
// does not encode is 500 E2120 and a view function's other error 500
// E2121, each with the catalog message alone, the error coming back beside
// the answer for the binding to report.
func SchemaRoutes(reg *quarry.SchemaRegistry) ([]Route, error) {
	if reg == nil {
		err := errors.New("exchange: schema routes need a registry")
		return nil, err
	}
	s := schemaRoutes{reg: reg}
	routes := []Route{
		{Method: "GET", Path: "schemas/{resource}", Params: []string{"resource"}, Serve: s.serve(s.document)},
		{Method: "GET", Path: "schemas", Serve: s.serve(s.documents)},
	}
	return routes, nil
}

type schemaRoutes struct {
	reg *quarry.SchemaRegistry
}

// serve is a schema route's Serve: the request's preferences held to
// handling=strict, then h, with what the preferences set on every
// response.
func (s schemaRoutes) serve(h func(ctx context.Context, req Request, header ResponseHeader) (Response, error)) func(ctx context.Context, req Request) (Response, error) {
	serve := func(ctx context.Context, req Request) (Response, error) {
		header, p := answerHeader(req, false)
		err := p.check()
		if err != nil {
			problem, failure := problemFor(header, err)
			return problem, failure
		}
		res, err := h(ctx, req, header)
		return res, err
	}
	return serve
}

// document answers the document of the resource req names: the
// registry's encoded document as it is, JSON text a binding writes without
// encoding it again (JSONText).
func (s schemaRoutes) document(ctx context.Context, req Request, header ResponseHeader) (Response, error) {
	resource := req.Params[0]
	if s.reg.HasViews(resource) {
		header.CacheControl = perRequestCaching
	}
	doc, err := s.reg.EncodedSchemaForContext(ctx, resource)
	if err != nil {
		res, failure := schemaFailed(header, err)
		return res, failure
	}
	header.ETag = doc.ETag()
	res := evaluated(req, header, header.ETag, Response{Status: statusOK, Header: header, Body: doc})
	return res, nil
}

func (s schemaRoutes) documents(ctx context.Context, req Request, header ResponseHeader) (Response, error) {
	names := s.reg.ResourceNames()
	if slices.ContainsFunc(names, s.reg.HasViews) {
		header.CacheControl = perRequestCaching
	}
	docs := make([]quarry.EncodedSchema, len(names))
	for i, name := range names {
		doc, err := s.reg.EncodedSchemaForContext(ctx, name)
		if err != nil {
			res, failure := schemaFailed(header, err)
			return res, failure
		}
		docs[i] = doc
	}
	body := &documents{prefix: `{"schemas":[`, docs: docs, suffix: "]}"}
	res := Response{Status: statusOK, Header: header, Body: body}
	return res, nil
}

// schemaFailed answers a document EncodedSchemaForContext did not give: a
// parse error (E2078, or one a view function returned) as its problem, and
// a document that does not encode (E2120) or a view function's other
// error (E2121) as 500 with the catalog message alone, since the error is
// the server's or the application's and may name what a client should not
// learn. A 500 comes back with err, for the binding to report.
func schemaFailed(header ResponseHeader, err error) (Response, error) {
	pe, ok := errors.AsType[*core.ParseError](err)
	if ok {
		problem := problemWith(header, pe)
		return problem, nil
	}
	code := quarry.ECodeSchemaViewFailed
	if errors.Is(err, quarry.ECodeSchemaEncodingFailed) {
		code = quarry.ECodeSchemaEncodingFailed
	}
	failed := core.NewError(code, code.ErrorMessage())
	problem := problemWith(header, failed)
	err = fmt.Errorf("exchange: serving schema documents: %w: %w", code, err)
	return problem, err
}

// documents is the document list's body: docs, the registry's encoded
// documents, separated by commas, between prefix and suffix.
type documents struct {
	prefix string
	docs   []quarry.EncodedSchema
	suffix string
}

// Len is the body's length in bytes.
func (d *documents) Len() int {
	n := len(d.prefix) + len(d.suffix) + max(len(d.docs)-1, 0)
	for _, doc := range d.docs {
		n += doc.Len()
	}
	return n
}

// WriteTo writes the body to w.
func (d *documents) WriteTo(w io.Writer) (int64, error) {
	pw := pieceWriter{w: w}
	pw.writeString(d.prefix)
	for i, doc := range d.docs {
		if i > 0 {
			pw.writeString(",")
		}
		pw.writeDocument(doc)
	}
	pw.writeString(d.suffix)
	return pw.n, pw.err
}

// MarshalJSON is the body's JSON text.
func (d *documents) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.Grow(d.Len())
	_, err := d.WriteTo(&b)
	if err != nil {
		return nil, err
	}
	text := b.Bytes()
	return text, nil
}

// pieceWriter writes a body in pieces, counting what it wrote, and keeps
// the first error, past which it writes nothing.
type pieceWriter struct {
	w   io.Writer
	n   int64
	err error
}

func (p *pieceWriter) writeString(s string) {
	if p.err != nil || s == "" {
		return
	}
	n, err := io.WriteString(p.w, s)
	p.n += int64(n)
	p.err = err
}

func (p *pieceWriter) writeDocument(doc quarry.EncodedSchema) {
	if p.err != nil {
		return
	}
	n, err := doc.WriteTo(p.w)
	p.n += n
	p.err = err
}
