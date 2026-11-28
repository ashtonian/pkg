// Package resource sends parse's requests to a parse server and decodes its
// answers: a resource client over the request builders and answer types of
// github.com/ashtonian/pkg/parse/client, on an *http.Client the caller builds
// with github.com/ashtonian/pkg/httpx, whose transports carry
// authentication, token refresh, retries and timeouts. A generated SDK
// emits the row, merge-patch and catalog types and binds each resource to a
// Client.
//
//	api, err := resource.NewAPI(resource.Config{BaseURL: "https://api.example.com/api"}, httpClient)
//	devices, err := resource.NewClient[Device, DevicePatch](api, "devices")
//	for page, err := range devices.Pages(ctx, client.ListParams{Filter: Devices.Name.Like("pump-%")}) {
//		...
//	}
//	answer, err := devices.Patch(ctx, resource.Key{"d1"}, DevicePatch{Name: client.Set("pump-7")})
//
// A Client serves the routes parse defines: a list (a GET of the
// collection, or a POST of its body when the URL would pass
// Config.MaxURLLength), its pages, its facets (an OPTIONS), a merge patch or
// JSON Patch of one row or of several, and the schema document. Do sends any
// other request, a create, a get or a delete the application serves beside
// parse's, through the same transport and error decoding, so parse defines no
// route it does not serve.
//
// A refused request is a *client.Error, matched with errors.As and its code
// with errors.Is (client.CodeUnknownField); a 2xx that is not the answer the
// call reads is a *ResponseError.
package resource
