// Package decode sets Go values from what a configuration source holds: maps
// keyed by strings, lists, text, numbers and bools, or typed Go values.
//
// A [Plan] says how values of one type are set. It is built once per type and
// kept for the life of the process, so a decode parses no tag and compares no
// name that matches. What a struct's fields are called is not this package's to
// know: it asks a [Shapes].
//
// A decode goes on past a failure, so its [Result] holds every one, each
// placed at the key it happened at.
package decode
