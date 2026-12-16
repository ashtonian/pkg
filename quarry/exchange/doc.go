// Package exchange is quarry's HTTP contract without an HTTP stack: the
// routes a resource serves (Routes, SchemaRoutes), each a method, a path
// below where it is mounted and a function from a Request to a Response,
// and the answers they give; Found and Problem answer a read and an error
// quarry codes for a route of a binding's own. A binding
// (quarry/quarryhttp for net/http) registers the routes on its router,
// reads each request into a Request and sends the Response in the encoding
// the client accepts; exchange owns what the answer says, the binding the
// bytes it travels as.
//
// The contract covers the status of every error code (Status), the
// problem body (client.Error), entity-tags and conditional requests
// (Tagger, Conditional; RFC 9110 §13), preferences (Prefer, RFC 7240), the
// choice of an answer's media type (Negotiate; RFC 9110 §12.5.1) and the
// query string's decoding (ParseQuery). It imports no net/http.
package exchange
