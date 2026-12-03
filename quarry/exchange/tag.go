package exchange

import (
	"context"
	"errors"
	"fmt"

	"github.com/ashtonian/pkg/quarry"
)

// Tagger names a row's state: the ETag a route sends for it, compared with
// If-Match and If-None-Match byte for byte. exchange never looks inside a
// tag. quarry/exchange/rowtag holds two (Digest, Version); an application
// that already versions or tags its rows returns its own, so the tags its
// clients and caches hold stay valid.
type Tagger[T any] interface {
	// Reads are the get options a row is read with for Tag to name it:
	// what Tag reads beside the row's columns, such as relations' keys
	// (quarry.IncludeKeys). None reads the columns alone, and Tag is then
	// called on a write's own rows too, with no read.
	Reads() []quarry.GetOption
	// Tag names row's state: text an entity-tag holds (no quotes, spaces
	// or control characters), the same for every read of one state and
	// another for another state. A read that does not hold what Tag needs,
	// as a relation cut at its cap, is ErrNoTag.
	Tag(row quarry.Row[T]) (string, error)
}

// ErrNoTag is a read that does not hold all its tagger reads (a relation
// cut at its cap): the row has no tag, so its answers send no ETag, and
// If-Match holds for it only as "*".
var ErrNoTag = errors.New("the read does not hold the row's whole state")

// TagFunc is a Tagger that names a row by its columns alone.
type TagFunc[T any] func(item T) (string, error)

// Reads reads the row alone.
func (f TagFunc[T]) Reads() []quarry.GetOption { return nil }

// Tag is f of the row's item.
func (f TagFunc[T]) Tag(row quarry.Row[T]) (string, error) {
	tag, err := f(row.Item)
	return tag, err
}

// Tag is the ETag of item, a row in on scope wrote, as tagger names its
// state: tagger's tag of item itself when it reads the columns alone, and
// otherwise of the row read again on in, under scope, with what it reads;
// "" when the read does not hold the row's whole state (ErrNoTag).
// Call it in the write's transaction (Conditional), so the tag names the state
// the write left, whatever commits after. It is "" without a tagger, or
// when in reaches no row of item's key.
func Tag[T any](ctx context.Context, in *quarry.Resource[T], scope quarry.Scope, tagger Tagger[T], item T) (string, error) {
	if tagger == nil {
		return "", nil
	}
	reads := tagger.Reads()
	if len(reads) == 0 {
		tag, err := named(tagger, quarry.Row[T]{Item: item})
		if errors.Is(err, ErrNoTag) {
			return "", nil
		}
		return tag, err
	}
	key, err := in.Key(item)
	if err != nil {
		return "", err
	}
	row, err := in.Get(ctx, nil, key, scope, reads...)
	if errors.Is(err, quarry.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	tag, err := named(tagger, row)
	if errors.Is(err, ErrNoTag) {
		return "", nil
	}
	return tag, err
}

// named is the entity-tag of row as tagger names it.
func named[T any](tagger Tagger[T], row quarry.Row[T]) (string, error) {
	tag, err := tagger.Tag(row)
	if err != nil {
		err = fmt.Errorf("exchange: tagging a row: %w", err)
		return "", err
	}
	etag, err := entityTag(tag)
	return etag, err
}

// Conditional runs write, a one-row write of the row of key, under req's
// If-Match and If-None-Match: in a transaction of its own
// (quarry.Provider.Transact), it reads the row with quarry.ForUpdate and
// what tagger reads, holds the row's tag to them, and only then runs write
// with res bound to the transaction, so no other writer changes the row
// between the comparison and the write. A key the scope reaches no row
// with is quarry.ErrNotFound (404 E2101), as the request without its
// preconditions would be (RFC 9110 §13.2.1); a precondition that does not
// hold is E2094 (ErrPrecondition), and nothing is written. Without a
// tagger the row has no tag, so If-Match holds only as "*" and
// If-None-Match fails only as "*". A malformed If-Match is E2067. Call Tag
// in write for the ETag of the row it leaves.
//
// Without either field, write runs as it is: in a transaction of its own
// when tagger reads beyond the columns, so Tag reads the state write left,
// and on res otherwise.
func Conditional[T, R any](ctx context.Context, res *quarry.Resource[T], key quarry.Key, scope quarry.Scope, req Request, tagger Tagger[T],
	write func(ctx context.Context, in *quarry.Resource[T]) (R, error),
) (R, error) {
	var none R
	p, err := readPreconditions(req)
	if err != nil {
		return none, err
	}
	if !p.conditional() {
		written, writeErr := tagging(ctx, res, tagger, write)
		return written, writeErr
	}
	written, err := inTransaction(ctx, res, func(ctx context.Context, in *quarry.Resource[T]) (R, error) {
		refused := compare(ctx, in, key, scope, tagger, req.Method, p)
		if refused != nil {
			return none, refused
		}
		out, writeErr := write(ctx, in)
		return out, writeErr
	})
	if err != nil {
		return none, err
	}
	return written, nil
}

// tagging runs write in a transaction of its own when tagger reads beyond
// the row's columns, so Tag names the state write left, and on res
// otherwise.
func tagging[T, R any](ctx context.Context, res *quarry.Resource[T], tagger Tagger[T], write func(ctx context.Context, in *quarry.Resource[T]) (R, error)) (R, error) {
	reading := tagger != nil && len(tagger.Reads()) > 0
	if !reading {
		written, err := write(ctx, res)
		return written, err
	}
	written, err := inTransaction(ctx, res, write)
	return written, err
}

// inTransaction runs fn with res bound to a transaction of its own
// (quarry.Provider.Transact) and returns what fn returned, once the
// transaction commits.
func inTransaction[T, R any](ctx context.Context, res *quarry.Resource[T], fn func(ctx context.Context, in *quarry.Resource[T]) (R, error)) (R, error) {
	var out R
	run := func(ctx context.Context, tx *quarry.Tx) error {
		in, err := res.In(tx)
		if err != nil {
			return err
		}
		out, err = fn(ctx, in)
		return err
	}
	err := res.Provider().Transact(ctx, run)
	if err != nil {
		var none R
		return none, err
	}
	return out, nil
}

// compare holds the row of key, read on in under scope with a lock, to p
// for a request of method: the row must exist, and p hold for its tag.
func compare[T any](ctx context.Context, in *quarry.Resource[T], key quarry.Key, scope quarry.Scope, tagger Tagger[T], method string, p preconditions) error {
	opts := []quarry.GetOption{quarry.ForUpdate()}
	if tagger != nil {
		opts = append(opts, tagger.Reads()...)
	}
	row, err := in.Get(ctx, nil, key, scope, opts...)
	if err != nil {
		return err
	}
	etag := ""
	if tagger != nil {
		etag, err = named(tagger, row)
	}
	if errors.Is(err, ErrNoTag) {
		etag, err = "", nil
	}
	if err != nil {
		return err
	}
	verdict := p.evaluate(method, etag)
	if verdict != proceed {
		err = preconditionFailed()
		return err
	}
	return nil
}
