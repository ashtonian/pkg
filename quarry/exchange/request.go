package exchange

import (
	"fmt"
	"io"
	"iter"
	"net/url"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// Header is a request's header fields, read by name whatever its case:
// every value of the fields of that name, in the order they arrived.
// net/http's Header is one.
type Header interface {
	Values(name string) []string
}

// Request is what a binding read from one HTTP request, as exchange reads
// it: nothing here is trusted.
type Request struct {
	// Method is the request's method: GET, QUERY, POST, PUT, PATCH or DELETE.
	Method string
	// Collection is the path the client addressed the resource's collection
	// by, the path a created row's Location starts from: "/api/devices".
	Collection string
	// Params are the route's path parameters, unescaped, in the order
	// Route.Params names them: an item's key texts, one per key column, or
	// the name of the resource a schema route serves.
	Params []string
	// Query is the decoded query string (ParseQuery).
	Query url.Values
	// Header reads the request's header fields; nil holds none.
	Header Header
	// Media is the body's media type as its Content-Type names it, once the
	// binding has carried the body to JSON text: application/json, or a
	// patch's application/merge-patch+json or application/json-patch+json.
	Media string
	// Body is the request's body as JSON text; nil for none.
	Body io.Reader
	// EncodeQuery selects and encodes a QUERY result for its validator.
	// A zero QueryResult refuses negotiation (406). Nil uses JSON and
	// leaves the page in Response.Body for the binding to encode.
	EncodeQuery func(page any) (QueryResult, error)
}

// QueryResult is the selected representation of a QUERY page. A binding
// providing Request.EncodeQuery sends these bytes unchanged.
type QueryResult struct {
	Media string
	Data  []byte
}

// header is every value of the request's header fields named name.
func (r Request) header(name string) []string {
	if r.Header == nil {
		return nil
	}
	values := r.Header.Values(name)
	return values
}

// Response is what a binding sends: a status, the header fields of the
// contract, and the answer, a value whose encoding/json form is the
// document a client reads, a QueryResult, or nil for no body. The
// binding owns the bytes: it encodes Body in the encoding the client
// accepts, and sets every other field, the Content-Type and Content-Length
// among them.
type Response struct {
	Status int
	Header ResponseHeader
	Body   any
}

// ResponseHeader is the header fields an answer sets, the contract's own;
// a field left empty is not sent. A binding sends them as All names them.
type ResponseHeader struct {
	// ETag is the answer's entity-tag: a QUERY result, a row or a schema
	// document's revision, quoted.
	ETag string
	// Location is a created row's path.
	Location string
	// PreferenceApplied names the preferences the answer honoured (RFC 7240
	// §3).
	PreferenceApplied string
	// CacheControl is how a cache may hold the answer. A binding sends it
	// unless the application set its own, since it knows how long its
	// answers hold.
	CacheControl string
	// Vary names the request fields the answer depends on, beside those a
	// binding adds (Accept, when it speaks several encodings). It is read,
	// never written, since answers share it.
	Vary []string
	// Accepted is what a 415 (E2123) names: the media types the route
	// reads the refused body in.
	Accepted Accepted
	// AcceptQuery lists query document types supported at this target.
	AcceptQuery []string
}

// Accepted is the media types a route reads a request's body in, which
// a 415 (E2123) names, sent as Accept (RFC 9110 §15.5.16) and as the
// refused request's method's own field: Accept-Patch (RFC 5789 §2.2) for
// PATCH, Accept-Post for POST and Accept-Query for QUERY. A binding that carries other encodings to
// JSON adds the types it reads to Media before it sends them.
type Accepted struct {
	// Method is the refused request's method.
	Method string
	// Media are the types, in the order the route prefers them.
	Media []string
}

// field is the field that names a's types beside Accept, for a's method;
// "" for a method that has none.
func (a Accepted) field() string {
	switch a.Method {
	case "PATCH":
		return "Accept-Patch"
	case "POST":
		return "Accept-Post"
	case "QUERY":
		return "Accept-Query"
	}
	return ""
}

// RFC 10008 §3 uses structured fields. A media type starting with
// a digit, for example, must be a string instead of a token.
func queryTypes(media []string) string {
	entries := make([]string, len(media))
	for i, name := range media {
		entries[i] = name
		if name == "" {
			continue
		}
		letter := name[0] >= 'a' && name[0] <= 'z' || name[0] >= 'A' && name[0] <= 'Z'
		if !letter {
			entries[i] = strconv.Quote(name)
		}
	}
	list := strings.Join(entries, ", ")
	return list
}

// All is each field h sends, by its name in HTTP, and its value: Vary once
// per member, in order.
func (h ResponseHeader) All() iter.Seq2[string, string] {
	all := func(yield func(name, value string) bool) {
		for _, field := range [...]struct{ name, value string }{
			{"ETag", h.ETag},
			{"Location", h.Location},
			{"Preference-Applied", h.PreferenceApplied},
			{"Cache-Control", h.CacheControl},
		} {
			if field.value != "" && !yield(field.name, field.value) {
				return
			}
		}
		query := h.AcceptQuery
		if len(h.Accepted.Media) > 0 {
			listed := strings.Join(h.Accepted.Media, ", ")
			if !yield("Accept", listed) {
				return
			}
			field := h.Accepted.field()
			if field == "Accept-Query" {
				query = h.Accepted.Media
			} else if field != "" && !yield(field, listed) {
				return
			}
		}
		if len(query) > 0 {
			types := queryTypes(query)
			if !yield("Accept-Query", types) {
				return
			}
		}
		for _, member := range h.Vary {
			if !yield("Vary", member) {
				return
			}
		}
	}
	return all
}

// ParseQuery decodes raw, a request's query string, refusing it whole as
// E2067 when any of it does not decode: an invalid percent-escape or a
// semicolon. url.URL.Query drops such a pair and keeps the rest, so a
// filter the request named would vanish and the list widen, or a batch
// write reach rows the client did not name. A binding reads Request.Query
// through it.
func ParseQuery(raw string) (url.Values, error) {
	q, err := url.ParseQuery(raw)
	if err != nil {
		err = core.NewError(filter.ECodeInvalidListParam, fmt.Sprintf("the query string does not decode: %v", err),
			core.WithCause(err))
		return nil, err
	}
	return q, nil
}
