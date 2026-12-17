// Package client builds requests in quarry's grammar from Go: filters, sort
// orders, list and get parameters, a row's item path (ItemPath),
// merge-patch members and JSON Patch operations. It decodes the answers: a
// list's Page, a FacetsAnswer, a get's Row, a CreateAnswer, PatchAnswer or
// DeleteAnswer, a refused request's Error with its Code (from quarry's
// error body or an RFC 9457 problem document), and the Schema
// document. The module requires nothing beyond the standard
// library, so an SDK built on it depends on no server code.
//
// A catalog of typed fields per resource, usually generated, names the
// fields and fixes their operand types and the row type they belong to, so
// a misspelt field, an operand of the wrong type and a condition on another
// resource's field do not compile:
//
//	var Devices = struct {
//		Name     client.SortableText[Device]
//		Enabled  client.Field[Device, bool]
//		LastSeen client.SortableTime[Device]
//	}{client.NewSortableText[Device]("name"), client.NewField[Device, bool]("enabled"), client.NewSortableTime[Device]("last_seen")}
//
//	q, err := client.ListParams[Device]{
//		Filter: client.And(Devices.Name.Like("pump-%"), Devices.LastSeen.Gte(client.Ago(24*time.Hour))),
//		Sort:   client.Sort[Device]{Devices.LastSeen.Desc()},
//	}.Values()
//
// The field types follow the operators each value type can declare; the
// server still refuses an operator a field does not allow. An array
// element's conditions are of their own row type (ArrayElement), which only
// the array's Some and None take. The client refuses only what the grammar
// cannot express, where the filter is built: an Or of nothing, Not of the
// empty filter, and an operand with no spelling (a non-finite number, a
// distance that is not positive, a relative time finer than a second).
//
// The routes are those quarry/exchange builds (exchange.Routes): a list is a
// GET of the collection's path, or its body in a QUERY of that path or a
// POST of its "/query", its facets a list with page_size=0, a create a POST
// of the collection's path, and a get, replace, patch or delete a GET, PUT,
// PATCH or DELETE of the item's path
// (the collection's, a slash and ItemPath). A refused request's answer,
// quarry's error body or an RFC 9457 problem document, reads with
// DecodeErrorResponse:
//
//	var page client.Page[Device]
//	if resp.StatusCode != http.StatusOK {
//		return client.DecodeErrorResponse(client.ErrorResponse{
//			Status:      resp.StatusCode,
//			ContentType: resp.Header.Get("Content-Type"),
//			URL:         requestURL, // without its query
//			Body:        body,
//		})
//	}
//	err := json.Unmarshal(body, &page)
//
// A number an any receives, in a map[string]any of the row, is a json.Number
// of the digits sent. Unmarshal decodes a value of any other type so.
package client
