// Package productsapi is a client of the example's API that oapi-codegen
// generates from the OpenAPI document the server serves (openapi.json):
// what a client in any language a generator writes gets from quarry's
// document, without quarry's own SDKs. Regenerate it with go generate
// after the document changes.
package productsapi

//go:generate go tool oapi-codegen -config oapi-codegen.yaml -o client.gen.go ../../openapi.json
