package quarryhttp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/httpjson"
	"github.com/ashtonian/pkg/quarry/internal/reqbody"
)

// ErrNoPathValue is a request whose route holds no value for one of the
// route's parameters: a handler registered on a pattern without the
// route's wildcards, or a router that matched an empty segment. Behind
// Mount it never happens, so there it is a server defect.
var ErrNoPathValue = errors.New("no path value")

// Read reads r, a request route serves, into exchange's values: its
// method; its collection's path, r's escaped path less the route's own
// segments, which a created row's Location starts from; the route's path
// parameters (r.PathValue), as ServeMux unescaped them; its query string,
// refused whole as E2067 when any of it does not decode
// (exchange.ParseQuery); its header fields; and, for a route that reads a
// body, the body as JSON text with the media type it names, an empty body
// included. A body in a codec's media type is read whole, to one byte past
// the route's BodyLimit (E2063 past it), and carried to JSON text, E2086
// when it does not decode; any other body is passed as it is, for the
// route to read in the media type it names or to refuse (E2123). A codec's
// body that could not be read to its end reaches the route as a body whose
// read fails with the same error, so the route reports it as it reports a
// JSON body's (*quarry.BodyReadError).
func (b *Binding) Read(r *http.Request, route exchange.Route) (exchange.Request, error) {
	params := make([]string, len(route.Params))
	for i, name := range route.Params {
		value := r.PathValue(name)
		if value == "" {
			err := fmt.Errorf("quarryhttp: %s %s: path parameter %s: %w", route.Method, route.Path, name, ErrNoPathValue)
			return exchange.Request{}, err
		}
		params[i] = value
	}
	query, err := exchange.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return exchange.Request{}, err
	}
	req := exchange.Request{
		Method:     r.Method,
		Collection: collectionPath(r.URL.EscapedPath(), route.Path),
		Params:     params,
		Query:      query,
		Header:     r.Header,
	}
	if req.Method == "QUERY" {
		req.EncodeQuery = b.queryEncoder(r)
		types := r.Header.Values("Content-Type")
		codings := r.Header.Values("Content-Encoding")
		if len(types) != 1 || len(codings) != 0 {
			// Leave Media empty for the route's normal 415 after authorization.
			return req, nil
		}
	}
	if route.BodyLimit == 0 {
		return req, nil
	}
	// An empty body keeps its media type, so the route refuses it in the
	// grammar the client named rather than as a type it does not read.
	contentType := r.Header.Get("Content-Type")
	empty := r.Body == nil || r.Body == http.NoBody
	carried, jsonMedia, ok := b.codecReading(contentType)
	if !ok || req.Method == "QUERY" && jsonMedia != httpjson.MediaType {
		req.Media = contentType
		if !empty {
			req.Body = r.Body
		}
		return req, nil
	}
	req.Media = jsonMedia
	if empty {
		return req, nil
	}
	data, err := reqbody.Read(r.Body, route.BodyLimit)
	if errors.Is(err, reqbody.ErrTooLarge) {
		err = core.NewError(filter.ECodeInputTooLarge, fmt.Sprintf("the body exceeds maximum %d bytes", route.BodyLimit))
		return exchange.Request{}, err
	}
	if err != nil {
		req.Body = failedBody{err: fmt.Errorf("reading a %s body: %w", carried.media, err)}
		return req, nil
	}
	text, err := transcode(data, carried)
	if err != nil {
		return exchange.Request{}, err
	}
	req.Body = bytes.NewReader(text)
	return req, nil
}

// failedBody is a body whose read failed: every Read returns err.
type failedBody struct{ err error }

func (f failedBody) Read([]byte) (int, error) { return 0, f.err }

// collectionPath is path, a request's escaped path, less the segments of
// routePath, the route's path below its collection.
func collectionPath(path, routePath string) string {
	if routePath == "" {
		return path
	}
	segments := strings.Count(routePath, "/") + 1
	collection := path
	for range segments {
		cut := strings.LastIndexByte(collection, '/')
		if cut < 0 {
			return ""
		}
		collection = collection[:cut]
	}
	return collection
}

// codecReading is the codec that reads a body of contentType, and the JSON
// media type the route reads its text as; false for a type no codec
// carries, JSON's among them.
func (b *Binding) codecReading(contentType string) (codec, string, bool) {
	if len(b.codecs) == 0 || contentType == "" {
		return codec{}, "", false
	}
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return codec{}, "", false
	}
	for _, c := range b.codecs {
		jsonMedia, ok := c.reads[media]
		if ok {
			return c, jsonMedia, true
		}
	}
	return codec{}, "", false
}

// transcode is the JSON text of data, a document in c's encoding.
func transcode(data []byte, c codec) ([]byte, error) {
	var text json.RawMessage
	err := c.Decode(data, &text)
	if err != nil {
		err = core.NewError(filter.ECodeInvalidJSON, fmt.Sprintf("the body is not one %s document", c.media),
			core.WithCause(err))
		return nil, err
	}
	return text, nil
}
