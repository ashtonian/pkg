// Package quarryclient sends quarry's requests to a quarry server and decodes its
// answers: a resource client over the request builders and answer types of
// github.com/ashtonian/pkg/quarry/client, on an *http.Client the caller builds
// with github.com/ashtonian/pkg/httpx, whose transports carry
// authentication, token refresh, retries and timeouts. A generated SDK
// emits the row, create, merge-patch and catalog types and binds each
// resource to a Client.
//
//	api, err := quarryclient.NewAPI(quarryclient.Config{BaseURL: "https://api.example.com/api"}, httpClient)
//	devices, err := quarryclient.NewClient[Device, DeviceCreate, DevicePatch](api, "devices")
//	for page, err := range devices.Pages(ctx, client.ListParams[Device]{Filter: Devices.Name.Like("pump-%")}) {
//		...
//	}
//	d, err := devices.Get(ctx, quarryclient.Key{"d1"}, client.GetParams{})
//	d.Item.Name = "pump-7"
//	put, err := devices.Replace(ctx, quarryclient.Key{"d1"}, d.Item, quarryclient.IfMatch(d.ETag))
//
// A Client sends a list (a GET of the collection, or, when the URL would
// pass Config.MaxURLLength, its body by Config.ListBodyMethod: a POST to
// {collection}/query or a QUERY of the collection), its pages, its facets
// (the list for no rows), a get of one row, a create of one row or of
// several, a replace, a merge patch or JSON Patch of one row or of several,
// a delete of one row or of several, a restore, and the schema document. A
// write of one row holds to the IfMatch it is given. Do sends any other
// request, to a route the application serves beside quarry's or to one of
// quarry's with a header field the methods do not
// send (a Prefer), through the same transport and error decoding.
//
// A refused request is a *client.Error, matched with errors.As and its code
// with errors.Is (client.CodeNotFound, client.CodeConflict,
// client.CodePreconditionFailed); a 2xx that is not the answer the call
// reads is a *ResponseError.
package quarryclient
