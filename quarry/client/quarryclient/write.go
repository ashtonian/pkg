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

// WriteOption sets a precondition of a write of one row.
type WriteOption func(*writeOptions)

type writeOptions struct {
	ifMatch []string
}

// ErrNoETag is IfMatch given no entity-tag. A row read from routes that tag
// no rows has none (client.Row.ETag is ""), and no tag a request names
// matches such a row; IfMatch("*") asserts only that it exists.
var ErrNoETag = errors.New("resource: IfMatch names no entity-tag")

// IfMatch writes the row only while it holds the state etag names: an ETag
// a read or a write of it answered (client.Row.ETag, client.PatchAnswer.ETag),
// sent as given in If-Match, or "*" for any state of a row that exists. A
// row in another state is refused 412 (client.CodePreconditionFailed) with
// nothing written; a server that requires preconditions answers a write
// without one 428 (client.CodePreconditionRequired). Given more than once,
// the write holds while the row is in any of the states named. "" fails
// the call with ErrNoETag before anything is sent.
func IfMatch(etag string) WriteOption {
	ifMatch := func(o *writeOptions) { o.ifMatch = append(o.ifMatch, etag) }
	return ifMatch
}

// preconditions are the header fields opts set.
func preconditions(opts []WriteOption) (http.Header, error) {
	var o writeOptions
	for _, opt := range opts {
		opt(&o)
	}
	header := http.Header{}
	for _, etag := range o.ifMatch {
		if etag == "" {
			return nil, ErrNoETag
		}
		header.Add("If-Match", etag)
	}
	return header, nil
}

// Get is the row key names, with what p asks of it: a GET of the row's path
// with p as its query (client.GetParams.Values). Its ETag is the row's
// entity-tag. A key the scope reaches no row with is a *client.Error
// matching client.CodeNotFound.
func (c *Client[T, C, P]) Get(ctx context.Context, key Key, p client.GetParams) (client.Row[T], error) {
	r, err := c.rowRequest(http.MethodGet, key, "", nil)
	if err != nil {
		err = fmt.Errorf("resource: getting a row of %s: %w", c.collection, err)
		return client.Row[T]{}, err
	}
	r.url = withQuery(r.url, p.Values())
	var row client.Row[T]
	header, err := c.api.call(ctx, r, &row, rowShape)
	if err != nil {
		return client.Row[T]{}, err
	}
	row.ETag = header.Get("ETag")
	return row, nil
}

// CreateOption configures a create (Create, CreateMany).
type CreateOption func(*createOptions)

type createOptions struct {
	target     string
	resolution Resolution
}

// Resolution is what a create that names a conflict target (OnConflict)
// does with a row that conflicts on it.
type Resolution string

const (
	// Merge writes each of the row's members into the existing row whole,
	// as a replace writes it; members the row does not name keep their
	// stored values. It reports the row in client.CreateAnswer.Updated
	// when that changes it and in Existing when it does not. The server
	// serves it only beside its update operation.
	Merge Resolution = "merge"
	// Skip leaves the existing row as it stands, reporting it in
	// client.CreateAnswer.Existing.
	Skip Resolution = "skip"
)

// KeyConflict is the conflict target of the resource's key (OnConflict).
const KeyConflict = "$key"

// ErrConflictTarget is OnConflict given no target or a resolution other
// than Merge and Skip.
var ErrConflictTarget = errors.New("resource: OnConflict names a target and Merge or Skip")

// OnConflict makes a create resolve a row that conflicts on target, a
// unique constraint the schema document lists (client.Schema.Unique) or
// KeyConflict, as resolution says rather than fail: the query parameters
// on_conflict and resolution. The answer then holds, beside the rows the
// create made, the existing rows it merged into or left, and each row's
// position among the bodies (client.CreateAnswer.Indexes). A target the
// resource does not declare is client.CodeInvalidListParam; one that does
// not hold the tenant column client.CodeConflictTargetUnscoped, and one
// holding a column the server fills client.CodeConflictTargetFilled. A
// row that conflicts with a row the caller's scope does not reach is
// client.CodeConflict, as for a plain create. An empty target or another
// resolution fails the call with ErrConflictTarget before anything is
// sent.
func OnConflict(target string, resolution Resolution) CreateOption {
	onConflict := func(o *createOptions) {
		o.target = target
		o.resolution = resolution
	}
	return onConflict
}

// createQuery is the query string opts name; nil for none.
func createQuery(opts []CreateOption) (url.Values, error) {
	var o createOptions
	for _, opt := range opts {
		opt(&o)
	}
	if o == (createOptions{}) {
		return nil, nil
	}
	if o.target == "" || (o.resolution != Merge && o.resolution != Skip) {
		return nil, ErrConflictTarget
	}
	query := url.Values{"on_conflict": {o.target}, "resolution": {string(o.resolution)}}
	return query, nil
}

// Create writes the row body describes: a POST of the collection with body
// as its JSON. The answer holds the row as the create wrote it, its ETag
// and its Location. A key or a unique value another row holds is a
// *client.Error matching client.CodeConflict, its details naming a declared
// constraint, unless OnConflict resolves it: the answer then holds the row
// in Updated or Existing, its ETag, and no Location.
func (c *Client[T, C, P]) Create(ctx context.Context, body C, opts ...CreateOption) (client.CreateAnswer[T], error) {
	data, err := json.Marshal(body)
	if err != nil {
		err = fmt.Errorf("resource: creating in %s: encoding the body: %w", c.collection, err)
		return client.CreateAnswer[T]{}, err
	}
	answer, err := c.create(ctx, data, opts)
	return answer, err
}

// CreateMany writes the rows bodies describe, all or none: a POST of the
// collection with bodies as a JSON array. The answer holds the rows in
// bodies' order, and no ETag or Location. A batch past the server's
// MaxRows is client.CodeTooManyCreateRows, and one whose rows share a key or
// a unique value, OnConflict's target among them,
// client.CodeDuplicateBatchRows; a refused row is named by the error's
// Index.
func (c *Client[T, C, P]) CreateMany(ctx context.Context, bodies []C, opts ...CreateOption) (client.CreateAnswer[T], error) {
	if len(bodies) == 0 {
		err := fmt.Errorf("resource: creating in %s: a batch create names at least one row", c.collection)
		return client.CreateAnswer[T]{}, err
	}
	data, err := json.Marshal(bodies)
	if err != nil {
		err = fmt.Errorf("resource: creating in %s: encoding the bodies: %w", c.collection, err)
		return client.CreateAnswer[T]{}, err
	}
	answer, err := c.create(ctx, data, opts)
	return answer, err
}

func (c *Client[T, C, P]) create(ctx context.Context, data []byte, opts []CreateOption) (client.CreateAnswer[T], error) {
	query, err := createQuery(opts)
	if err != nil {
		err = fmt.Errorf("resource: creating in %s: %w", c.collection, err)
		return client.CreateAnswer[T]{}, err
	}
	answerShape := createShape
	if query != nil {
		answerShape = upsertShape
	}
	r := request{method: http.MethodPost, url: withQuery(c.url, query), body: data, contentType: jsonMediaType}
	var answer client.CreateAnswer[T]
	header, err := c.api.call(ctx, r, &answer, answerShape)
	if err != nil {
		return client.CreateAnswer[T]{}, err
	}
	answer.ETag = header.Get("ETag")
	answer.Location = header.Get("Location")
	return answer, nil
}

// Replace writes row whole over the row key names: a PUT of the row's path
// with row as its JSON, the row as a get answers it. A writable member row
// leaves out is reset to its default; a member the replace does not write
// (the key, a create-only or server member) holds the stored value or is
// client.CodeStoredValueDiffers. The answer holds the row as the replace
// left it, and its ETag.
func (c *Client[T, C, P]) Replace(ctx context.Context, key Key, row T, opts ...WriteOption) (client.PatchAnswer[T], error) {
	data, err := json.Marshal(row)
	if err != nil {
		err = fmt.Errorf("resource: replacing a row of %s: encoding the row: %w", c.collection, err)
		return client.PatchAnswer[T]{}, err
	}
	r, err := c.rowRequest(http.MethodPut, key, "", opts)
	if err != nil {
		err = fmt.Errorf("resource: replacing a row of %s: %w", c.collection, err)
		return client.PatchAnswer[T]{}, err
	}
	r.body = data
	r.contentType = jsonMediaType
	answer, err := c.patch(ctx, r)
	return answer, err
}

// Delete deletes the row key names: a DELETE of the row's path. The answer
// holds the row as it was deleted; a resource with a deleted column keeps
// it, soft-deleted, for Restore.
func (c *Client[T, C, P]) Delete(ctx context.Context, key Key, opts ...WriteOption) (client.DeleteAnswer[T], error) {
	r, err := c.rowRequest(http.MethodDelete, key, "", opts)
	if err != nil {
		err = fmt.Errorf("resource: deleting a row of %s: %w", c.collection, err)
		return client.DeleteAnswer[T]{}, err
	}
	answer, err := c.delete(ctx, r)
	return answer, err
}

// DeleteMany deletes the rows ids name: a DELETE of the collection with an
// id[] parameter per id, written as PatchMany writes them. The answer's
// Deleted holds the rows deleted and its Failed the ids the server reports
// reached no row.
func (c *Client[T, C, P]) DeleteMany(ctx context.Context, ids []any) (client.DeleteAnswer[T], error) {
	q, err := idsQuery(ids)
	if err != nil {
		err = fmt.Errorf("resource: deleting rows of %s: %w", c.collection, err)
		return client.DeleteAnswer[T]{}, err
	}
	r := request{method: http.MethodDelete, url: withQuery(c.url, q)}
	answer, err := c.delete(ctx, r)
	return answer, err
}

func (c *Client[T, C, P]) delete(ctx context.Context, r request) (client.DeleteAnswer[T], error) {
	var answer client.DeleteAnswer[T]
	_, err := c.api.call(ctx, r, &answer, deleteShape)
	if err != nil {
		return client.DeleteAnswer[T]{}, err
	}
	return answer, nil
}

// Restore brings back the soft-deleted row key names: a POST of the row's
// path and /restore. The answer holds the row as restored, and its ETag. It
// takes no precondition: a deleted row is outside every read, so no tag a
// client holds names its state.
func (c *Client[T, C, P]) Restore(ctx context.Context, key Key) (client.PatchAnswer[T], error) {
	r, err := c.rowRequest(http.MethodPost, key, "restore", nil)
	if err != nil {
		err = fmt.Errorf("resource: restoring a row of %s: %w", c.collection, err)
		return client.PatchAnswer[T]{}, err
	}
	answer, err := c.patch(ctx, r)
	return answer, err
}

// rowRequest is a request of method to the row key names, or to below below
// it, under the preconditions opts set.
func (c *Client[T, C, P]) rowRequest(method string, key Key, below string, opts []WriteOption) (request, error) {
	item, err := client.ItemPath(key...)
	if err != nil {
		return request{}, err
	}
	header, err := preconditions(opts)
	if err != nil {
		return request{}, err
	}
	r := request{method: method, url: joinURL(c.url, item, below), header: header}
	return r, nil
}
