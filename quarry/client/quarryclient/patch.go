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
// PATCH of the row's path with patch as its JSON body, under the
// preconditions opts set (IfMatch). Its answer holds the row as the update
// left it, and its ETag. A key the scope reaches no row with is a
// *client.Error matching client.CodeNotFound.
func (c *Client[T, C, P]) Patch(ctx context.Context, key Key, patch P, opts ...WriteOption) (client.PatchAnswer[T], error) {
	body, err := json.Marshal(patch)
	if err != nil {
		err = fmt.Errorf("resource: patching %s: encoding the merge patch: %w", c.collection, err)
		return client.PatchAnswer[T]{}, err
	}
	patchRow, err := c.patchRow(ctx, key, body, jsonMediaType, opts)
	return patchRow, err
}

// PatchOps applies the JSON Patch (RFC 6902) document ops to the row key
// names, sent as application/json-patch+json: the operations client builds
// (client.Replace, client.Append, a client.Relation's membership
// operations), under the preconditions opts set, as Patch applies a merge
// patch. An operation's build error (client.Operation.Err) fails the call
// before anything is sent.
func (c *Client[T, C, P]) PatchOps(ctx context.Context, key Key, ops []client.Operation, opts ...WriteOption) (client.PatchAnswer[T], error) {
	body, err := encodeOps(ops)
	if err != nil {
		err = fmt.Errorf("resource: patching %s: %w", c.collection, err)
		return client.PatchAnswer[T]{}, err
	}
	patchOps, err := c.patchRow(ctx, key, body, jsonPatchMediaType, opts)
	return patchOps, err
}

// PatchMany applies the merge patch patch to the rows ids name: a PATCH of
// the collection with an id[] parameter per id, each the one value of a key
// of one column, written as Patch writes a key value. The answer's Updated
// holds the rows the patch matched and its Failed the ids the server
// reports updated no row. The ids travel in the URL whatever
// Config.MaxURLLength says: the route has no body form for them.
func (c *Client[T, C, P]) PatchMany(ctx context.Context, ids []any, patch P) (client.PatchAnswer[T], error) {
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
func (c *Client[T, C, P]) PatchManyOps(ctx context.Context, ids []any, ops []client.Operation) (client.PatchAnswer[T], error) {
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

func (c *Client[T, C, P]) patchRow(ctx context.Context, key Key, body []byte, contentType string, opts []WriteOption) (client.PatchAnswer[T], error) {
	r, err := c.rowRequest(http.MethodPatch, key, "", opts)
	if err != nil {
		err = fmt.Errorf("resource: patching %s: %w", c.collection, err)
		return client.PatchAnswer[T]{}, err
	}
	r.body = body
	r.contentType = contentType
	patchRow, err := c.patch(ctx, r)
	return patchRow, err
}

func (c *Client[T, C, P]) patchRows(ctx context.Context, ids []any, body []byte, contentType string) (client.PatchAnswer[T], error) {
	q, err := idsQuery(ids)
	if err != nil {
		err = fmt.Errorf("resource: patching %s: %w", c.collection, err)
		return client.PatchAnswer[T]{}, err
	}
	patchRows, err := c.patch(ctx, request{method: http.MethodPatch, url: withQuery(c.url, q), body: body, contentType: contentType})
	return patchRows, err
}

// idsQuery is the query naming the rows of a batch: an id[] parameter per
// id, each the one value of a key of one column. A batch of no ids is
// refused, since its request would address the collection itself.
func idsQuery(ids []any) (url.Values, error) {
	if len(ids) == 0 {
		err := errors.New("a batch names at least one id; one of none would address the collection itself")
		return nil, err
	}
	texts := make([]string, len(ids))
	for i, id := range ids {
		text, err := idText(id)
		if err != nil {
			err = fmt.Errorf("id %d: %w", i, err)
			return nil, err
		}
		texts[i] = text
	}
	q := url.Values{idsParam: texts}
	return q, nil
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

// patch sends r, a write that leaves its rows in place, and reads its
// answer and the ETag a one-row write's answer sends.
func (c *Client[T, C, P]) patch(ctx context.Context, r request) (client.PatchAnswer[T], error) {
	var answer client.PatchAnswer[T]
	header, err := c.api.call(ctx, r, &answer, patchShape)
	if err != nil {
		return client.PatchAnswer[T]{}, err
	}
	answer.ETag = header.Get("ETag")
	return answer, nil
}
