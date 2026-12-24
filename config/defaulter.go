package config

import (
	"github.com/ashtonian/pkg/config/internal/defaults"
)

// Defaulter is a config type that sets defaults in code, for what a default
// tag cannot say: a shared section that each program embedding it sets
// differently, or one type at several paths with different defaults.
//
//	type Brokers struct {
//	    Primary   Broker `config:"primary"`
//	    Secondary Broker `config:"secondary"`
//	}
//
//	// Only the primary broker has a default host.
//	func (b *Brokers) SetDefaults() { b.Primary.Host = "tcp://localhost:1883" }
//
// A load fills a fresh value with the default tags, then calls SetDefaults
// on every Defaulter in it — the root, its sections and pointer sections,
// and fields of named types — innermost first, so an enclosing struct's
// SetDefaults overrides a section's. What the calls change is the code
// defaults layer: above the tags, below [WithDefaults] and every source. A
// field SetDefaults leaves alone keeps its tag. A map's or list's element
// type that is a Defaulter runs for each entry a source creates, after its
// tags, as element tags apply. A nil pointer section whose type sets defaults
// is allocated for its SetDefaults and kept only if it then holds anything.
//
// An embedded struct's SetDefaults is promoted as Go promotes it: it runs as
// the enclosing struct's, unless the enclosing struct declares its own,
// which calls the embedded one when it should run. Two embedded Defaulters
// whose methods collide promote neither, which fails with [ErrSchema], as
// does SetDefaults with a value receiver, which could change nothing.
//
// SetDefaults is deterministic and does no I/O: it runs at every load and
// reload, for [CheckKey] and [DecodeKey], and wherever package
// [github.com/ashtonian/pkg/config/inspect] shows a type's defaults.
type Defaulter interface {
	SetDefaults()
}

// The defaults layer calls a Defaulter through a method set of its own.
var (
	_ defaults.Setter = Defaulter(nil)
	_ Defaulter       = defaults.Setter(nil)
)
