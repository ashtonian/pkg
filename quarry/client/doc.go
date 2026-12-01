// Package client builds requests in quarry's grammar from Go: filters, sort
// orders, list and get parameters, a row's item path (ItemPath),
// merge-patch members and JSON Patch operations. It decodes the answers: a
// list's Page, a FacetsAnswer, a get's Row, a CreateAnswer, PatchAnswer or
// DeleteAnswer, a refused request's Error with its Code, and the Schema
// document. The module requires nothing beyond the standard
// library, so an SDK built on it depends on no server code.
//
// A catalog of typed fields per resource, usually generated, names the
// fields and fixes their operand types, so a misspelt field or an operand of
// the wrong type does not compile:
//
//	var Devices = struct {
//		Name     client.SortableText
//		Enabled  client.Field[bool]
//		LastSeen client.SortableTime
//	}{client.NewSortableText("name"), client.NewField[bool]("enabled"), client.NewSortableTime("last_seen")}
//
//	q, err := client.ListParams{
//		Filter: client.And(Devices.Name.Like("pump-%"), Devices.LastSeen.Gte(client.Ago(24*time.Hour))),
//		Sort:   client.Sort{Devices.LastSeen.Desc()},
//	}.Values()
//
// The field types follow the operators each value type can declare; the
// server still refuses an operator a field does not allow. The client
// refuses only what the grammar cannot express, where the filter is built:
// an Or of nothing, Not of the empty filter, an array element's condition
// outside its array, and an operand with no spelling (a non-finite number, a
// distance that is not positive, a relative time finer than a second).
//
// The routes are those quarry/exchange builds (exchange.Routes): a list is a
// GET of the collection's path or a POST of its "/query", its facets a list
// with page_size=0, a create a POST of the collection's path, and a get,
// replace, patch or delete a GET, PUT, PATCH or DELETE of the item's path
// (the collection's, a slash and ItemPath). A refused request's body reads with DecodeError:
//
//	var page client.Page[Device]
//	if resp.StatusCode != http.StatusOK {
//		return client.DecodeError(resp.StatusCode, body)
//	}
//	err := json.Unmarshal(body, &page)
package client
