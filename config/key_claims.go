package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/input"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// WithKeysOf claims the keys config type T reads: those of another program
// or command that shares a file, provider or entry source with this one.
// A key no field of the loaded type reads is left out of unknown-key
// reports — the strict default's error, the [WithUnknownKeys] handler's and
// a [WithUnknownEntries] source's — when it names something T reads, as
// [CanonicalKey] for T accepts it, and an entry of [WithBaseEntries] or
// [WithOverrideEntries] naming such a key is dropped from its source. A
// serve command sharing a worker's file claims the worker's keys:
//
//	config.Load[ServeConfig](ctx,
//	    config.WithFile(path),
//	    config.WithKeysOf[WorkerConfig](),
//	)
//
// queue_url, which only WorkerConfig reads, then loads, and a key neither
// reads, such as listen_adr, still fails the load. A section the loaded
// type reads none of is claimed whole when T reads it: the keys beneath it
// are T's to check when T loads. Keys are matched as a source writes them,
// so a section one type declares as a struct and the other as a map is
// claimed by either. Calls accumulate. A T that a load would refuse fails
// the load with [ErrSchema].
func WithKeysOf[T any]() Option {
	claim := newKeyClaim(reflect.TypeFor[T]())
	option := func(o *options) {
		o.keyClaims = append(o.keyClaims, claim)
	}
	return option
}

// keyClaim is the schema of a type WithKeysOf names, or the reason that
// type has none.
type keyClaim struct {
	schema *schema.Node
	err    error
}

func newKeyClaim(t reflect.Type) keyClaim {
	root, err := schema.Root(t)
	if err != nil {
		err = fmt.Errorf("claiming the keys of %s: %w", gowalker.TypeText(t), err)
		refused := keyClaim{err: err}
		return refused
	}
	claim := keyClaim{schema: root}
	return claim
}

// keyClaims is a load's WithKeysOf types.
type keyClaims []keyClaim

// check returns the first WithKeysOf type a load would refuse.
func (c keyClaims) check() error {
	for _, k := range c {
		if k.err != nil {
			return k.err
		}
	}
	return nil
}

// claims reports whether a WithKeysOf type reads key. Each name in key is
// matched as a source writes it (see resolveWrittenPath), since the loaded
// type's shape, which made it a field or an entry, is not the claiming
// type's.
func (c keyClaims) claims(key keypath.Path) bool {
	for _, k := range c {
		written := slices.Clone(key)
		ke := resolveWrittenPath(k.schema, written)
		if ke == nil {
			return true
		}
	}
	return false
}

// unclaimed is unused, the decoder's names for the keys of tree no field of
// root reads, without root's extensions and those a WithKeysOf type reads. A
// name whose whole key the tree does not prove stays.
func (c keyClaims) unclaimed(root *schema.Node, tree map[string]any, unused []string) []string {
	if len(unused) == 0 {
		return unused
	}
	extensions := root.AcceptsExtensions()
	kept := slices.DeleteFunc(slices.Clone(unused), func(name string) bool {
		// A name begins with its top-level key, which no field has here.
		if extensions && strings.HasPrefix(name, schema.ExtensionPrefix) {
			return true
		}
		if len(c) == 0 {
			return false
		}
		key, proven := input.UnusedKeyPath(root, tree, name)
		claimed := proven && c.claims(key)
		return claimed
	})
	return kept
}

// dropClaimedEntries deletes from entries each one whose key names nothing
// root reads and that is an extension of root's or a WithKeysOf type reads.
func (c keyClaims) dropClaimedEntries(root *schema.Node, entries map[string]any) {
	extensions := root.AcceptsExtensions()
	for key := range entries {
		extension := extensions && strings.HasPrefix(key, schema.ExtensionPrefix)
		if !extension && len(c) == 0 {
			continue
		}
		_, _, _, ke := resolveKey(root, key)
		if ke == nil || !ke.namesNothing() {
			continue
		}
		p, err := keypath.Parse(key)
		if err != nil {
			continue
		}
		if extension || c.claims(p) {
			delete(entries, key)
		}
	}
}
