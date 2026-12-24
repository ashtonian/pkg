// Package keypath is the key grammar: it parses a key into a path of typed
// segments, spells a path, and builds one segment by segment. Every layer of
// config that names a value carries a [Path].
//
// A key names one value of a configuration, in one grammar every output of
// config uses:
//
//	db.host                a struct field: its key segment
//	items[0].port          a slice or array element: its decimal index
//	named["primary"].port  a map entry: its key's text, always quoted as a Go string
//	ports["80"]            an entry of a map keyed by any type with text
//	limits["/upload"]
//	items[*].port          any element or entry, in a schema pattern
//	["a.b"].port           a source key at the root no field's key can spell
//	extra.x, extra["a.b"]  a key beneath an interface, a remain field, or
//	                       a key no field reads: a member (see [MemberSegment])
//
// Quoting every map key keeps a key holding ".", "[", "]" or a quote — or
// one that looks like an index — from reading as structure. A key begins
// with a field, or with a quoted map key: the root is a struct, so a key
// that begins with one names a source key no field reads, as a report of
// unknown keys names it, and never an index or a wildcard.
//
// A key is not a path of gowalker/path, though both write a.b[0]["k"]. A
// path there selects one existing place in one Go value: a field is a Go
// identifier, a map key keeps its Go type, the empty path is the root, and
// nothing spells a pattern. A key names a setting as a source or a report
// spells it: a field is a key segment, which log-level is; a map key is
// text; [*] is a pattern; a member names what no schema types; and the
// empty key and a leading index are errors. Config reads a value through
// gowalker's accessors, one per field, and needs no path text to do it.
//
// It imports cfgerr, and no other package of config.
package keypath
