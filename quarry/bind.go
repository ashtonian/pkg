package quarry

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

// BindOption gives Bind what a resource needs from the application beside
// its definition: the dependencies with effects, which a package-level
// definition must not hold, so the composition root chooses them and each
// binding of one definition may have its own. A definition declares what
// it needs (GeneratedKeys, ClientOrGeneratedKeys, GeneratedDefault); Bind
// refuses a definition whose needs its options leave unmet
// (ErrBindOptionMissing), and an option the definition does not declare
// (ErrBindOptionUndeclared).
type BindOption func(*bindConfig)

// bindConfig is what BindOptions gave, each option counted so Bind can
// refuse one given twice.
type bindConfig struct {
	keys       KeyGenerator
	keysGiven  int
	clock      func() time.Time
	clockGiven int
	defaults   []boundDefault
}

// boundDefault is a GeneratedDefault column's function (WithDefaultFunc).
type boundDefault struct {
	column string
	fn     DefaultFunc
}

// DefaultFunc computes a GeneratedDefault column's value for each row a
// create fills or a replace resets, from the write's context: a value
// derived from the request, the write's instant (WriteTime), or one from a
// dependency the application injects. Its value is held to what a server
// patch of the column takes when the write runs; an error, or a value the
// field does not take, fails the write as the server's error.
type DefaultFunc func(ctx context.Context) (any, error)

// writeTimeKey is the context key of a write's instant (WriteTime).
type writeTimeKey struct{}

// WriteTime returns the resource clock's instant (WithClock) for a create
// or replace, and true. Outside a write it returns the zero time and false.
// Each DefaultFunc and KeyGenerator in the call receives the same unrounded
// instant. An upsert reads the clock separately for updates to existing rows.
// A create, each row of a batch and an upsert's inserted rows alike stamp
// CreatedAt and UpdatedAt with it (unless the call stamps UpdatedAt
// itself, Stamp or StampSQL), and a replace stamps UpdatedAt with it, or
// one step past the stamp the row holds when that is later. A default that
// stamps "now" reads it here, rather than a clock of its own that would
// disagree with the row's stamps.
func WriteTime(ctx context.Context) (time.Time, bool) {
	at, ok := ctx.Value(writeTimeKey{}).(time.Time)
	return at, ok
}

// withWriteTime is ctx carrying at, the instant of the write it belongs to
// (WriteTime).
func withWriteTime(ctx context.Context, at time.Time) context.Context {
	inWrite := context.WithValue(ctx, writeTimeKey{}, at)
	return inWrite
}

// WithKeyGenerator gives a definition that declares GeneratedKeys its
// KeyGenerator, which makes each created row's key, or one that declares
// ClientOrGeneratedKeys the KeyGenerator that makes the key of each row
// whose body names none. Bind refuses a nil g, and g for a definition whose
// keys come from elsewhere.
func WithKeyGenerator(g KeyGenerator) BindOption {
	withKeyGenerator := func(c *bindConfig) {
		c.keys = g
		c.keysGiven++
	}
	return withKeyGenerator
}

// WithClock sets the resource clock: the instant a create stamps CreatedAt
// and UpdatedAt with, an update UpdatedAt, a soft delete its deleted
// column, and every relative-time token of a request (`now-7d`) resolves
// against, read once per request or write. The default is the wall clock
// in UTC. Bind refuses a nil now.
func WithClock(now func() time.Time) BindOption {
	withClock := func(c *bindConfig) {
		c.clock = now
		c.clockGiven++
	}
	return withClock
}

// WithDefaultFunc gives the GeneratedDefault column its function. Bind
// refuses a nil fn, a column given twice, and a column the definition
// declares no GeneratedDefault for.
func WithDefaultFunc(column string, fn DefaultFunc) BindOption {
	withDefaultFunc := func(c *bindConfig) {
		c.defaults = append(c.defaults, boundDefault{column: column, fn: fn})
	}
	return withDefaultFunc
}

// Option is an option of New, which declares and binds in one call: a
// ResourceOption or a BindOption.
type Option interface {
	addTo(o *newOptions)
}

// newOptions are New's options, split into Define's and Bind's.
type newOptions struct {
	declare []ResourceOption
	bind    []BindOption
}

func (opt ResourceOption) addTo(o *newOptions) { o.declare = append(o.declare, opt) }

func (opt BindOption) addTo(o *newOptions) { o.bind = append(o.bind, opt) }

// splitOptions splits New's options into Define's and Bind's.
func splitOptions(opts []Option) newOptions {
	var split newOptions
	for _, opt := range opts {
		opt.addTo(&split)
	}
	return split
}

// newBindConfig applies opts and refuses an option given twice or given
// nothing.
func newBindConfig(opts []BindOption) (bindConfig, error) {
	var c bindConfig
	for _, opt := range opts {
		opt(&c)
	}
	switch {
	case c.keysGiven > 1:
		err := fmt.Errorf("WithKeyGenerator is given %d times", c.keysGiven)
		return bindConfig{}, err
	case c.keysGiven == 1 && c.keys == nil:
		err := errors.New("WithKeyGenerator has no KeyGenerator")
		return bindConfig{}, err
	case c.clockGiven > 1:
		err := fmt.Errorf("WithClock is given %d times", c.clockGiven)
		return bindConfig{}, err
	case c.clockGiven == 1 && c.clock == nil:
		err := errors.New("WithClock has no clock")
		return bindConfig{}, err
	}
	seen := map[string]bool{}
	for _, d := range c.defaults {
		if d.fn == nil {
			err := fmt.Errorf("WithDefaultFunc column %q has no function", d.column)
			return bindConfig{}, err
		}
		if seen[d.column] {
			err := fmt.Errorf("WithDefaultFunc column %q is given twice", d.column)
			return bindConfig{}, err
		}
		seen[d.column] = true
	}
	return c, nil
}

// bindings are what Bind gave a resource beside its declaration: the key
// generator under GeneratedKeys and ClientOrGeneratedKeys, and each
// GeneratedDefault column's
// function. The clock is the resource's parser configuration's.
type bindings struct {
	keys         KeyGenerator
	defaultFuncs map[string]DefaultFunc
}

// bindWith checks c against what d declares and returns the bindings it
// gives: a key generator exactly when d declares GeneratedKeys or
// ClientOrGeneratedKeys, and a function for exactly the GeneratedDefault
// columns.
func (d *declaration) bindWith(c bindConfig) (bindings, error) {
	keys := d.writes.keys
	generated := keys.generates()
	switch {
	case generated && c.keys == nil:
		err := fmt.Errorf("quarry: %s: %w: %s needs WithKeyGenerator", d.table, ErrBindOptionMissing, keys.option())
		return bindings{}, err
	case !generated && c.keys != nil:
		err := fmt.Errorf("quarry: %s: %w: WithKeyGenerator, and the keys come from %s", d.table, ErrBindOptionUndeclared, keys.kind())
		return bindings{}, err
	}
	b := bindings{keys: c.keys}
	for _, given := range c.defaults {
		def, ok := d.writes.defaults[given.column]
		if !ok || def.kind != defaultGenerated {
			err := fmt.Errorf("quarry: %s: %w: WithDefaultFunc column %q, which declares no GeneratedDefault", d.table, ErrBindOptionUndeclared, given.column)
			return bindings{}, err
		}
		if b.defaultFuncs == nil {
			b.defaultFuncs = map[string]DefaultFunc{}
		}
		b.defaultFuncs[given.column] = given.fn
	}
	columns := slices.Sorted(maps.Keys(d.writes.defaults))
	for _, column := range columns {
		def := d.writes.defaults[column]
		if def.kind != defaultGenerated {
			continue
		}
		_, ok := b.defaultFuncs[column]
		if !ok {
			err := fmt.Errorf("quarry: %s: %w: GeneratedDefault column %q needs WithDefaultFunc", d.table, ErrBindOptionMissing, column)
			return bindings{}, err
		}
	}
	return b, nil
}
