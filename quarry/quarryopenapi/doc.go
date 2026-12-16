// Package quarryopenapi describes quarry's HTTP routes as an OpenAPI 3.1
// or 3.2 document, so a client generator, a gateway or a validator reads the
// contract quarry/exchange serves without quarry's SDKs.
//
// Build reads the route tables an application mounts (exchange.Routes,
// exchange.SchemaRoutes) and the schema documents its registry holds, and
// returns a Document: an operation per route, with its parameters, bodies,
// answers and the problem codes each status answers, and a component per
// resource for its row, filter, bodies and answer envelopes. The
// application adds its own paths, servers, security and refusals before
// serving it with Handler, which answers GET and HEAD with an ETag of the
// document's encoding.
//
// The document describes the JSON encoding. A Schema Object is JSON Schema
// draft 2020-12, OpenAPI 3.1's dialect; what JSON Schema cannot state, a
// field's filter operators or a relation's target, rides in each read
// shape's x-quarry extension.
package quarryopenapi
