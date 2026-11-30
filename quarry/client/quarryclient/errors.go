package quarryclient

import (
	"fmt"
	"strings"
)

// ResponseError is a 2xx answer the call cannot read: no body where the call
// reads one (a 204 included), a body that is no JSON, a JSON document
// without the members the call reads (a page's items and
// page_info.has_next_page, a patch answer's updated, a schema list's
// schemas), one that does not decode into the call's type, or a page walk
// the server's cursors would not advance. It usually means the URL reached
// something other than a quarry route: a proxy, another application's
// handler, a misconfigured BaseURL or SchemaPrefix.
type ResponseError struct {
	Method string
	// URL is the request's URL without its query.
	URL    string
	Status int
	Reason string
	// Err is the cause, when there is one: httpx.ErrResponseTooLarge, a
	// *json.SyntaxError, a *client.SchemaVersionError.
	Err error
}

func (e *ResponseError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "resource: %s %s: HTTP %d: %s", e.Method, e.URL, e.Status, e.Reason)
	if e.Err != nil {
		b.WriteString(": ")
		b.WriteString(e.Err.Error())
	}
	msg := b.String()
	return msg
}

// Unwrap is the cause.
func (e *ResponseError) Unwrap() error { return e.Err }

// SchemaResourceError is a schema route that answered another resource's
// document than the one requested: the client's schema name
// (WithSchemaName) or Config.SchemaPrefix points at another route.
type SchemaResourceError struct {
	// Requested is the schema name the client asked for, Resource the one
	// the document names.
	Requested string
	Resource  string
}

func (e *SchemaResourceError) Error() string {
	msg := fmt.Sprintf("resource: asked for the schema of %q, the server answered the schema of %q", e.Requested, e.Resource)
	return msg
}
