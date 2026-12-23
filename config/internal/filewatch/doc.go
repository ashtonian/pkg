// Package filewatch watches config files for a reloader: it subscribes to the
// directories a declared path resolves through, coalesces a burst of events,
// and says which path changed.
//
// It imports clock, and no other package of config.
package filewatch
