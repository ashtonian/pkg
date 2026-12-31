package cache

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

// DefaultMaxVaryVariants is how many Vary variants of one key the cache keeps.
const DefaultMaxVaryVariants = 8

// variantIndex is what the store holds under the key of a response that
// varies: the request fields that select a variant and where each variant is.
//
// Lookups reach a variant only through its index, and its key is random. So
// deleting the index invalidates every variant at once, and one that an index
// written by another process leaves out is never served: it expires.
type variantIndex struct {
	Fields   []string        `json:"fields"`   // canonical, sorted
	Variants []storedVariant `json:"variants"` // least recently stored first
}

type storedVariant struct {
	Selector string    `json:"selector"` // hash of a request's values for the fields
	Key      string    `json:"key"`
	Expires  time.Time `json:"expires"`
}

// indexMark is the VaryHeaders name that tells an index from a response, whose
// Vary: * is never stored. No request matches it, so a transport that doesn't
// know indexes treats one as a miss.
const indexMark = "*"

// encode dates the index with the time it is written, so that one the store
// takes in only after a pause counts as missing, as a response would.
func (x *variantIndex) encode() (*Response, error) {
	body, err := json.Marshal(x)
	if err != nil {
		return nil, err
	}
	entry := &Response{Body: body, RequestTime: time.Now(), VaryHeaders: map[string][]string{indexMark: {"index v1"}}}
	return entry, nil
}

// decodeIndex returns nil for anything but an index.
func decodeIndex(entry *Response) *variantIndex {
	if entry == nil || entry.VaryHeaders[indexMark] == nil {
		return nil
	}
	index := &variantIndex{}
	err := json.Unmarshal(entry.Body, index)
	if err != nil {
		return nil
	}
	return index
}

// variantSelector hashes what values holds for fields.
func variantSelector(fields []string, values func(name string) []string) string {
	digest := sha256.New()
	write := func(value string) {
		size := binary.BigEndian.AppendUint64(nil, uint64(len(value)))
		_, _ = digest.Write(size)
		_, _ = io.WriteString(digest, value)
	}
	for _, name := range fields {
		write(name)
		present := values(name)
		count := binary.BigEndian.AppendUint64(nil, uint64(len(present)))
		_, _ = digest.Write(count)
		for _, value := range present {
			write(strings.Trim(value, optionalWhitespace))
		}
	}
	selector := hex.EncodeToString(digest.Sum(nil))
	return selector
}

// key returns the store key of selector's variant, or "".
func (x *variantIndex) key(selector string) string {
	for _, v := range x.Variants {
		if v.Selector == selector {
			return v.Key
		}
	}
	return ""
}

func (x *variantIndex) keys() []string {
	if x == nil {
		return nil
	}
	keys := make([]string, 0, len(x.Variants))
	for _, v := range x.Variants {
		keys = append(keys, v.Key)
	}
	return keys
}

// add lists selector's variant as the latest of at most limit. It returns the
// variant's key and the keys of those that made room for it.
func (x *variantIndex) add(selector string, ttl time.Duration, limit int) (key string, evicted []string) {
	key = x.key(selector)
	if key == "" {
		key = "VARY v1 " + rand.Text()
	}
	now := time.Now()
	x.Variants = slices.DeleteFunc(x.Variants, func(v storedVariant) bool {
		gone := v.Selector == selector || v.Expires.Before(now)
		return gone
	})
	excess := max(len(x.Variants)+1-limit, 0)
	for _, v := range x.Variants[:excess] {
		evicted = append(evicted, v.Key)
	}
	added := storedVariant{Selector: selector, Key: key, Expires: now.Add(ttl)}
	x.Variants = append(x.Variants[excess:], added)
	return key, evicted
}

// ttl is how long the last variant to expire has left.
func (x *variantIndex) ttl() time.Duration {
	var last time.Time
	for _, v := range x.Variants {
		if v.Expires.After(last) {
			last = v.Expires
		}
	}
	left := time.Until(last)
	return left
}

// storePlan is where an entry goes: under the key itself, or under a variant's
// key once the index lists it.
type storePlan struct {
	key      string
	index    *variantIndex // nil for a response that doesn't vary
	obsolete []string      // variants the entry replaces
}

// planStore requires the stripe gate.
func (t *Transport) planStore(ctx context.Context, read cacheRead, entry *Response, ttl time.Duration) (storePlan, error) {
	if len(entry.VaryHeaders) == 0 {
		plan := storePlan{key: read.entry, obsolete: read.index.keys()}
		return plan, nil
	}
	current, _, err := t.get(ctx, read.stripe, read.entry)
	if err != nil {
		return storePlan{}, err
	}
	fields := slices.Sorted(maps.Keys(entry.VaryHeaders))
	index := decodeIndex(current)
	var replaced []string
	if index == nil || !slices.Equal(index.Fields, fields) {
		replaced = index.keys()
		index = &variantIndex{Fields: fields}
	}
	selector := variantSelector(fields, func(name string) []string {
		values := entry.VaryHeaders[name]
		return values
	})
	key, evicted := index.add(selector, ttl, t.maxVariants)
	plan := storePlan{key: key, index: index, obsolete: append(replaced, evicted...)}
	return plan, nil
}

// carryOut requires the stripe gate. It writes the index first, so that an
// invalidation by another process in between finds the variant.
func (t *Transport) carryOut(ctx context.Context, plan storePlan, read cacheRead, entry *Response, ttl time.Duration) error {
	if plan.index != nil {
		index, err := plan.index.encode()
		if err != nil {
			return err
		}
		err = t.set(ctx, read, read.entry, index, plan.index.ttl())
		if err != nil {
			return err
		}
	}
	err := t.set(ctx, read, plan.key, entry, ttl)
	if err != nil {
		return err
	}
	t.discard(ctx, plan.obsolete)
	return nil
}

func (t *Transport) set(ctx context.Context, read cacheRead, key string, entry *Response, ttl time.Duration) error {
	if read.entry == read.target {
		err := t.store.Set(ctx, key, entry, ttl)
		return err
	}
	err := t.queryStore.SetQuery(ctx, read.target, key, entry, ttl)
	return err
}

// deleteEntry removes what one key holds and no QUERY result of its target.
func (t *Transport) deleteEntry(ctx context.Context, key string) error {
	if t.queryStore != nil {
		err := t.queryStore.DeleteEntry(ctx, key)
		return err
	}
	err := t.store.Delete(ctx, key)
	return err
}

// discard frees the space of variants no index lists. They can't be served, so
// a failure is reported and otherwise harmless.
func (t *Transport) discard(ctx context.Context, keys []string) {
	for _, key := range keys {
		err := t.deleteEntry(ctx, key)
		if err != nil {
			t.observeError(ctx, OpDelete, err)
		}
	}
}
