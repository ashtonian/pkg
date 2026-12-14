// Package rowtag holds the taggers quarry/exchange names rows' states
// with: Version, from the column that counts a row's writes, and Digest,
// a hash of everything the row's state holds.
package rowtag

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/exchange"
)

// VersionTagger tags a row with its version column's value.
type VersionTagger[T any] struct {
	res    *quarry.Resource[T]
	column string
}

// Version is the tagger naming a row's state by its version column
// (quarry.VersionColumn): its value in decimal. Every write that changes
// the row, its memberships of Writable relations included, moves it, so
// it reads nothing beside the row's columns. A key deleted and created
// again starts again at 1, so a tag of the row the key held before matches
// the new row's; where keys are reused, tag with Digest. A resource
// without a version column is refused.
func Version[T any](res *quarry.Resource[T]) (*VersionTagger[T], error) {
	if res == nil {
		err := errors.New("rowtag: Version needs a resource")
		return nil, err
	}
	column := res.VersionColumnName()
	if column == "" {
		err := fmt.Errorf("rowtag: %s keeps no version column (quarry.VersionColumn)", res.Table())
		return nil, err
	}
	tagger := &VersionTagger[T]{res: res, column: column}
	return tagger, nil
}

// Reads reads the row's columns alone.
func (v *VersionTagger[T]) Reads() []quarry.GetOption { return nil }

// Tag is row's version in decimal.
func (v *VersionTagger[T]) Tag(row quarry.Row[T]) (string, error) {
	value, err := v.res.ColumnValue(row.Item, v.column)
	if err != nil {
		return "", err
	}
	tag, ok := decimal(value)
	if !ok {
		err = fmt.Errorf("rowtag: %s.%s holds %s, not an integer", v.res.Table(), v.column, gowalker.TypeText(reflect.TypeOf(value)))
		return "", err
	}
	return tag, nil
}

// decimal is value, an integer of any width, in decimal.
func decimal(value any) (string, bool) {
	var text string
	switch n := value.(type) {
	case int:
		text = strconv.FormatInt(int64(n), 10)
	case int8:
		text = strconv.FormatInt(int64(n), 10)
	case int16:
		text = strconv.FormatInt(int64(n), 10)
	case int32:
		text = strconv.FormatInt(int64(n), 10)
	case int64:
		text = strconv.FormatInt(n, 10)
	case uint:
		text = strconv.FormatUint(uint64(n), 10)
	case uint8:
		text = strconv.FormatUint(uint64(n), 10)
	case uint16:
		text = strconv.FormatUint(uint64(n), 10)
	case uint32:
		text = strconv.FormatUint(uint64(n), 10)
	case uint64:
		text = strconv.FormatUint(n, 10)
	default:
		return "", false
	}
	return text, true
}

// DefaultMaxKeys is how many related keys of one Writable relation Digest
// reads for one row, unless WithMaxKeys sets another cap.
const DefaultMaxKeys = 10_000

// DigestOption configures Digest.
type DigestOption func(*digestConfig)

type digestConfig struct {
	maxKeys       int
	excludeServer bool
}

// WithMaxKeys caps the related keys of each Writable relation Digest
// reads for one row at n, which bounds what tagging one row costs. A row
// that relates more has no tag (exchange.ErrNoTag). Digest refuses n below
// 1.
func WithMaxKeys(n int) DigestOption {
	withMaxKeys := func(c *digestConfig) { c.maxKeys = n }
	return withMaxKeys
}

// ExcludeServerFields leaves the fields tagged quarry:"server" out of the
// digest, so a change confined to them keeps the row's tag. Use it only
// where the responses the tag names leave those fields out: quarry/exchange
// sends them, so behind its routes a client revalidating after such a
// change gets 304 for a body that changed, and a write under that tag's
// If-Match passes.
func ExcludeServerFields() DigestOption {
	exclude := func(c *digestConfig) { c.excludeServer = true }
	return exclude
}

// DigestTagger tags a row with a digest of its state.
type DigestTagger[T any] struct {
	res       *quarry.Resource[T]
	relations []string
	reads     []quarry.GetOption
	state     []quarry.StateOption
}

// Digest is the tagger naming a row's state by a digest of it: SHA-256,
// cut to 128 bits and written in unpadded base64url, of every column a get
// answers, server fields included unless ExcludeServerFields, each as the
// column holds it (quarry.Resource.AppendState), and of the related keys
// of each Writable many-to-many relation the scope may relate, sorted. It
// reads those keys beside the row (quarry.IncludeKeys), at most
// WithMaxKeys a relation; a row relating more has no tag
// (exchange.ErrNoTag). Two reads of one state name it alike on every
// provider. The encoding the digest covers may change in any release,
// which changes every tag once. It reads a Writable relation clients may
// not include as well; one IncludeKeys cannot read
// (quarry.Resource.CheckIncludeKeys) is refused.
func Digest[T any](res *quarry.Resource[T], opts ...DigestOption) (*DigestTagger[T], error) {
	if res == nil {
		err := errors.New("rowtag: Digest needs a resource")
		return nil, err
	}
	cfg := digestConfig{maxKeys: DefaultMaxKeys}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.maxKeys < 1 {
		err := fmt.Errorf("rowtag: %s: WithMaxKeys(%d) is below 1", res.Table(), cfg.maxKeys)
		return nil, err
	}
	relations := res.WritableRelations()
	err := res.CheckIncludeKeys(relations...)
	if err != nil {
		err = fmt.Errorf("rowtag: Digest: %w", err)
		return nil, err
	}
	tagger := &DigestTagger[T]{res: res, relations: relations}
	if cfg.excludeServer {
		tagger.state = []quarry.StateOption{quarry.OmitServerFields()}
	}
	if len(relations) > 0 {
		tagger.reads = []quarry.GetOption{quarry.IncludeKeys(cfg.maxKeys, relations...)}
	}
	return tagger, nil
}

// Reads reads the related keys of each Writable relation.
func (d *DigestTagger[T]) Reads() []quarry.GetOption { return d.reads }

// digestBytes is how much of the SHA-256 sum a tag keeps: 128 bits.
const digestBytes = 16

// Tag is the digest of row's state.
func (d *DigestTagger[T]) Tag(row quarry.Row[T]) (string, error) {
	state, err := d.res.AppendState(nil, row.Item, d.state...)
	if err != nil {
		return "", err
	}
	for _, name := range d.relations {
		if slices.Contains(row.Truncated, name) {
			err = fmt.Errorf("rowtag: %s relates more %s than one tag reads: %w", d.res.Table(), name, exchange.ErrNoTag)
			return "", err
		}
		state = appendRelation(state, name, row.Relations[name])
	}
	sum := sha256.Sum256(state)
	tag := base64.RawURLEncoding.EncodeToString(sum[:digestBytes])
	return tag, nil
}

// appendRelation appends to dst a relation's name and its related keys,
// sorted bytewise, each length-prefixed so no two sets append alike.
func appendRelation(dst []byte, name string, keys []string) []byte {
	sorted := slices.Clone(keys)
	slices.Sort(sorted)
	dst = appendText(dst, name)
	dst = binary.AppendUvarint(dst, uint64(len(sorted)))
	for _, key := range sorted {
		dst = appendText(dst, key)
	}
	return dst
}

func appendText(dst []byte, text string) []byte {
	dst = binary.AppendUvarint(dst, uint64(len(text)))
	dst = append(dst, text...)
	return dst
}
