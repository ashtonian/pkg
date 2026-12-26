// Package diff compares two values of one schema key by key, and finds the
// key of the field an address belongs to.
//
//   - [Compare] walks two configs and reports each key whose value differs as
//     a [Delta], in walk order; [CompareEvery] reports every key of one
//     config, and [CompareFrom] walks beneath one key.
//   - [Configs] is that walk as a list of changes, and [Delta.Change] one
//     delta described: its key, the field that owns it, and both sides, with
//     sensitive values withheld.
//   - [KeyOf] and [MatchFields] go from the address of a field to its key,
//     and [MatchTargets] does so for many configs over one [Targets] index.
//
// It imports cfgerr, keypath, redact and schema, and no other package of
// config.
package diff
