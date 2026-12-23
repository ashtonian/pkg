// Package schema reads a config type: which of its fields are keys, which
// values decode whole, and what is a map or a list of entries. Every walk of
// a config — the merge, decoding, comparing, printing — steps through the
// one graph it builds of a type, and so agrees on each key's name, on the
// field that owns it and on whether it is sensitive.
//
//   - [Node] and [NodeField] are the graph; [MetadataOf], [DeclaredOf] and
//     [Of] return a type's, each checking more of its tags.
//   - [Cursor] is a position in the graph, [Member] a key beneath a struct,
//     and [Side] and [Frame] a value read along it.
//   - [Field] is one leaf key, as config.Fields reports it.
//   - [KeyCodec] is the text of a map's keys, and [Env] the variables that
//     set a type's keys.
//   - [KeyFault] and [KeyProblem] are why a key is not one of a type's.
//
// It imports cfgerr, keypath, jsontext, redact and deepcopy, and no other
// package of config.
package schema
