// Package input holds what a source sets, on its way to the config: the
// source's tree rewritten to the schema's keys, merged with the sources
// beneath it, and decoded.
//
//   - [KeyWalk] rewrites a source's tree so that every key is spelled as the
//     schema spells it, and [Merge] is the one rule by which a source's tree
//     goes over another.
//   - [UnkeyedSections] carries the config:"-" fields of typed sections beside
//     the merge, which no key reaches.
//   - [Decode] fills a config from a tree, and places each failure, and each
//     key left over ([UnusedKey]), at a key.
//
// It imports cfgerr, keypath, jsontext, schema and deepcopy, and no other
// package of config.
package input
