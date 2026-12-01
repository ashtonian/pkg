// Package quarryclient sends quarry's requests to a quarry server and decodes its
// answers: a resource client over the request builders and answer types of
// github.com/ashtonian/pkg/quarry/client, on an *http.Client the caller builds
// with github.com/ashtonian/pkg/httpx, whose transports carry
// authentication, token refresh, retries and timeouts. A generated SDK
// emits the row, merge-patch and catalog types and binds each resource to a
// Client.
//
//	api, err := quarryclient.NewAPI(quarryclient.Config{BaseURL: "https://api.example.com/api"}, httpClient)
//	devices, err := quarryclient.NewClient[Device, DevicePatch](api, "devices")
//	for page, err := range devices.Pages(ctx, client.ListParams{Filter: Devices.Name.Like("pump-%")}) {
//		...
//	}
//	answer, err := devices.Patch(ctx, quarryclient.Key{"d1"}, DevicePatch{Name: client.Set("pump-7")})
//
// A Client sends a list (a GET of the collection, or a POST of its body to
// {collection}/query when the URL would pass Config.MaxURLLength), its
// pages, its facets (the list for no rows), a merge patch or JSON Patch of
// one row or of several, and the schema document. Do sends any other
// request, to one of quarry's routes (a create, a get, a replace, a delete
// or a restore) or to a route the application serves beside them, through
// the same transport and error decoding.
//
// A refused request is a *client.Error, matched with errors.As and its code
// with errors.Is (client.CodeUnknownField); a 2xx that is not the answer the
// call reads is a *ResponseError.
package quarryclient
