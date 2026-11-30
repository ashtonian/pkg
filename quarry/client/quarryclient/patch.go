package quarryclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/ashtonian/pkg/quarry/client"
)

// Key names one row: a value per key column, in key order (the schema
// document's key), each written as client.ItemPath writes it, so
// Key{"w1", "a/b"} is the row below the collection at w1/a%2Fb.
type Key []any

// idsParam is the query parameter a batch patch names its rows in: the
// server application's, as quarry's TypeScript SDK and example server spell it.
const idsParam = "id[]"

// Patch applies the merge patch (RFC 7396) patch to the row key names: a
// PATCH of the row's path with patch as its JSON body. Its answer holds the
// row as the update left it, or no row when none has the key; a server
// that answers a missing row with an error status, as quarry's example
// server does with its own code, is a *client.Error.
func (c *Client[T, P]) Patch(ctx context.Context, key Key, patch P) (client.PatchAnswer[T], error) {
	body, err := json.Marshal(patch)
	if err != nil {
		err = fmt.Errorf("resource: patching %s: encoding the merge patch: %w", c.collection, err)
		return client.PatchAnswer[T]{}, err
	}
	patchRow, err := c.patchRow(ctx, key, body, jsonMediaType)
	return patchRow, err
}

// PatchOps applies the JSON Patch (RFC 6902) document ops to the row key
// names, sent as application/json-patch+json: the operations client builds
// (client.Replace, client.Append, a client.Relation's membership
// operations). An operation's build error (client.Operation.Err) fails the
// call before anything is sent.
func (c *Client[T, P]) PatchOps(ctx context.Context, key Key, ops []client.Operation) (client.PatchAnswer[T], error) {
	body, err := encodeOps(ops)
	if err != nil {
		err = fmt.Errorf("resource: patching %s: %w", c.collection, err)
		return client.PatchAnswer[T]{}, err
	}
	patchOps, err := c.patchRow(ctx, key, body, jsonPatchMediaType)
	return patchOps, err
}

// PatchMany applies the merge patch patch to the rows ids name: a PATCH of
// the collection with an id[] parameter per id, each the one value of a key
// of one column, written as Patch writes a key value. The answer's Updated
// holds the rows the patch matched and its Failed the ids the server
// reports updated no row. The ids travel in the URL whatever
// Config.MaxURLLength says: the route has no body form for them.
func (c *Client[T, P]) PatchMany(ctx context.Context, ids []any, patch P) (client.PatchAnswer[T], error) {
	body, err := json.Marshal(patch)
	if err != nil {
		err = fmt.Errorf("resource: patching %s: encoding the merge patch: %w", c.collection, err)
		return client.PatchAnswer[T]{}, err
	}
	patchMany, err := c.patchRows(ctx, ids, body, jsonMediaType)
	return patchMany, err
}

// PatchManyOps applies the JSON Patch document ops to the rows ids name, as
// PatchMany applies a merge patch.
func (c *Client[T, P]) PatchManyOps(ctx context.Context, ids []any, ops []client.Operation) (client.PatchAnswer[T], error) {
	body, err := encodeOps(ops)
	if err != nil {
		err = fmt.Errorf("resource: patching %s: %w", c.collection, err)
		return client.PatchAnswer[T]{}, err
	}
	patchManyOps, err := c.patchRows(ctx, ids, body, jsonPatchMediaType)
	return patchManyOps, err
}

// encodeOps is the JSON Patch document of ops: [] for none, which the
// server reads as a patch that changes nothing.
func encodeOps(ops []client.Operation) ([]byte, error) {
	if ops == nil {
		ops = []client.Operation{}
	}
	body, err := json.Marshal(ops)
	if err != nil {
		err = fmt.Errorf("encoding the JSON Patch document: %w", err)
		return nil, err
	}
	return body, nil
}

func (c *Client[T, P]) patchRow(ctx context.Context, key Key, body []byte, contentType string) (client.PatchAnswer[T], error) {
	item, err := client.ItemPath(key...)
	if err != nil {
		err = fmt.Errorf("resource: patching %s: %w", c.collection, err)
		return client.PatchAnswer[T]{}, err
	}
	patchRow, err := c.patch(ctx, request{method: http.MethodPatch, url: joinURL(c.url, item), body: body, contentType: contentType})
	return patchRow, err
}

func (c *Client[T, P]) patchRows(ctx context.Context, ids []any, body []byte, contentType string) (client.PatchAnswer[T], error) {
	if len(ids) == 0 {
		err := fmt.Errorf("resource: patching %s: a batch patch names at least one id; one of none would PATCH the collection itself", c.collection)
		return client.PatchAnswer[T]{}, err
	}
	texts := make([]string, len(ids))
	for i, id := range ids {
		text, err := idText(id)
		if err != nil {
			err = fmt.Errorf("resource: patching %s: id %d: %w", c.collection, i, err)
			return client.PatchAnswer[T]{}, err
		}
		texts[i] = text
	}
	q := url.Values{idsParam: texts}
	patchRows, err := c.patch(ctx, request{method: http.MethodPatch, url: withQuery(c.url, q), body: body, contentType: contentType})
	return patchRows, err
}

// idText is a batch id's text: the key text client.ItemPath writes, which
// it escapes as one path segment and refuses where no segment carries it.
func idText(id any) (string, error) {
	segment, err := client.ItemPath(id)
	if err != nil {
		return "", err
	}
	text, err := url.PathUnescape(segment)
	if err != nil {
		err = errors.Join(client.ErrKeyValue, err)
		return "", err
	}
	return text, nil
}

func (c *Client[T, P]) patch(ctx context.Context, r request) (client.PatchAnswer[T], error) {
	var answer client.PatchAnswer[T]
	err := c.api.call(ctx, r, &answer, patchShape)
	if err != nil {
		return client.PatchAnswer[T]{}, err
	}
	return answer, nil
}
