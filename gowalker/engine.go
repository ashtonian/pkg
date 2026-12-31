package gowalker

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
)

// The causes New gives for an option it refuses. Each names the option, since
// the error it is wrapped in cannot.
var (
	errNoEngine           = errors.New("the Engine is nil or was not made by New")
	errNoType             = errors.New("the type is nil; an untyped nil root has none")
	errNilOption          = errors.New("a nil Option")
	errNilResolver        = errors.New("WithFieldResolver: the resolver is nil")
	errNilClassifier      = errors.New("WithAtomicType: the function is nil")
	errNoAtomicInterfaces = errors.New("WithAtomicImplementers: no interface types given")
	errNilOnUncached      = errors.New("WithOnUncached: the function is nil")
	errDropTiesAlone      = errors.New("DropTies settles ties left by ResolveByDepth or WithJSONFields; give one of them")
)

// Limits bound one compilation or resolution. All fields must be positive.
// MaxTypes counts unique declared types. MaxFields counts declared fields plus
// visits made while expanding named views (including inline fields). MaxDepth
// counts first-visit type edges from the root, whose depth is zero; it also caps
// inline expansion depth and consecutive pointer/interface hops during access.
// MaxPathSteps counts explicit path steps. Pointer following is cycle checked.
type Limits struct {
	MaxTypes     int
	MaxFields    int
	MaxDepth     int
	MaxPathSteps int
}

// DefaultLimits returns a copy of the initial conservative resource budgets.
func DefaultLimits() Limits {
	defaultLimits := Limits{MaxTypes: 4096, MaxFields: 65536, MaxDepth: 128, MaxPathSteps: 256}
	return defaultLimits
}

// check returns an error naming the first limit below one.
func (l Limits) check() error {
	limits := []struct {
		name  string
		value int
	}{
		{"MaxTypes", l.MaxTypes},
		{"MaxFields", l.MaxFields},
		{"MaxDepth", l.MaxDepth},
		{"MaxPathSteps", l.MaxPathSteps},
	}
	for _, limit := range limits {
		if limit.value < 1 {
			err := fmt.Errorf("%s is %d; every limit must be at least 1", limit.name, limit.value)
			return err
		}
	}
	return nil
}

type settings struct {
	resolver FieldResolver
	tagged   *tagNaming
	atomic   []func(reflect.Type) bool
	fold     bool
	byDepth  bool
	dropTies bool
	capacity int
	// unbounded keeps every type, whatever capacity says.
	unbounded  bool
	onUncached func(reflect.Type)
	limits     Limits
}

// retains reports whether a cache holding entries keeps one more.
func (s *settings) retains(entries int) bool {
	retains := s.unbounded || entries < s.capacity
	return retains
}

// reportUncached tells the caller's function that a full cache did not keep
// what was made for t.
func (s *settings) reportUncached(t reflect.Type) {
	if s.onUncached != nil {
		s.onUncached(t)
	}
}

// stats describes a cache these settings bound.
func (s *settings) stats[K comparable, V any](entries *writeOnceMap[K, V]) CacheStats {
	held, uncached := entries.counts()
	stats := CacheStats{Entries: held, Capacity: s.capacity, Unbounded: s.unbounded, Uncached: uncached}
	return stats
}

// CacheStats describes an engine's or a [TypeCache]'s cache.
type CacheStats struct {
	// Entries is the number of types held.
	Entries int
	// Capacity is the most types held; it does not apply when Unbounded.
	Capacity int
	// Unbounded reports a cache that keeps every type ([WithUnboundedCache]).
	Unbounded bool
	// Uncached counts the compilations, or builds, whose result was returned
	// and not kept because the cache was full. A steady rise means a type is
	// compiled on every call.
	Uncached uint64
}

// rule applies the engine's naming convention to one declared field.
func (s *settings) rule(sf reflect.StructField) (FieldRule, error) {
	switch {
	case s.tagged != nil:
		rule, err := s.tagged.rule(sf, s.isAtomic)
		return rule, err
	case s.resolver != nil:
		rule, err := s.resolver(copyStructField(sf))
		return rule, err
	}
	rule := FieldRule{Name: sf.Name}
	return rule, nil
}

// resolvesByDepth reports whether name claims are settled after expansion
// (ResolveByDepth, or WithJSONFields, which implies it) rather than refused
// as they meet.
func (s *settings) resolvesByDepth() bool {
	resolvesByDepth := s.byDepth || s.tagged != nil && s.tagged.json
	return resolvesByDepth
}

func (s *settings) isAtomic(t reflect.Type) bool {
	for _, classify := range s.atomic {
		if classify(t) {
			return true
		}
	}
	return false
}

// Option configures a new immutable engine. Callbacks must be deterministic and
// concurrency safe; changing captured state does not reconfigure an engine.
type Option func(*settings) error

// WithFieldResolver replaces the default naming rule; the last WithFieldResolver
// or [WithTaggedFields] option applies. Visibility checks still apply after the
// resolver runs; it cannot expose a private field directly.
func WithFieldResolver(resolver FieldResolver) Option {
	option := func(s *settings) error {
		if resolver == nil {
			return errNilResolver
		}
		s.resolver, s.tagged = resolver, nil
		return nil
	}
	return option
}

// WithAtomicType marks types that named paths must treat as terminal values.
// The callback receives exact declared types, including pointer types. Leaf
// rules accumulate: a type is a leaf when any WithAtomicType or
// [WithAtomicImplementers] option reports it.
func WithAtomicType(classify func(reflect.Type) bool) Option {
	option := func(s *settings) error {
		if classify == nil {
			return errNilClassifier
		}
		s.atomic = append(s.atomic, classify)
		return nil
	}
	return option
}

// WithAtomicImplementers makes a leaf of every type that implements one of
// ifaces through its value or its pointer: types that decode, scan or render
// themselves, such as encoding.TextUnmarshaler (time.Time, netip.Addr) or
// sql.Scanner. Each element of ifaces must be an interface type. The option
// keeps its own copy of ifaces, so it can be reused across engines and
// goroutines.
func WithAtomicImplementers(ifaces ...reflect.Type) Option {
	ifaces = slices.Clone(ifaces)
	implements := func(t reflect.Type) bool {
		for _, iface := range ifaces {
			matched := t.Implements(iface) || t.Kind() != reflect.Interface && reflect.PointerTo(t).Implements(iface)
			if matched {
				return true
			}
		}
		return false
	}
	option := func(s *settings) error {
		if len(ifaces) == 0 {
			return errNoAtomicInterfaces
		}
		for _, iface := range ifaces {
			matched := iface == nil || iface.Kind() != reflect.Interface
			if matched {
				err := fmt.Errorf("WithAtomicImplementers: %s is not an interface type", TypeText(iface))
				return err
			}
		}
		s.atomic = append(s.atomic, implements)
		return nil
	}
	return option
}

// ResolveByDepth settles a name two fields claim as encoding/json does,
// instead of failing compilation: the shallowest field wins, and among
// fields at that depth one whose name is [FieldRule.Explicit] wins over one
// whose name is derived. A tie that remains still fails compilation, where
// encoding/json would drop every tied field. A shadowed field loses all its
// names: it is absent from Fields and Lookup and stays in its declaring
// struct's DeclaredView. Aliases of the fields that remain must be unique.
// A struct inlined inside itself, directly or through others, contributes no
// fields the second time: each would be shadowed by the same field nearer
// the root, and encoding/json explores each embedded struct once.
// It applies to [WithTaggedFields], where a tag name is explicit, and to a
// [WithFieldResolver] rule that sets Explicit. [WithJSONFields] implies it.
func ResolveByDepth() Option {
	option := func(s *settings) error { s.byDepth = true; return nil }
	return option
}

// DropTies drops every field of a tie that [ResolveByDepth] leaves, as
// encoding/json does, instead of failing compilation: two fields at the same
// depth claiming one name, both named by a tag or both not, and every deeper
// field claiming it, lose the name. Use it to describe exactly the members
// encoding/json writes, as for stored documents; leave it out where a
// silently dropped field is a defect, such as a column list. New fails
// unless ResolveByDepth or [WithJSONFields] is also given.
func DropTies() Option {
	dropTies := func(s *settings) error { s.dropTies = true; return nil }
	return dropTies
}

// WithCaseFoldNames uses Unicode simple folding for both lookup and collisions.
func WithCaseFoldNames() Option {
	option := func(s *settings) error { s.fold = true; return nil }
	return option
}

// WithCacheCapacity limits retained root schemas, including each schema's graph.
// Zero disables retention. At capacity, new types compile without being cached,
// on every call: [Engine.CacheStats] counts them. A [TypeCache] has the same
// capacity. The last of WithCacheCapacity and [WithUnboundedCache] applies.
func WithCacheCapacity(capacity int) Option {
	option := func(s *settings) error {
		if capacity < 0 {
			err := fmt.Errorf("WithCacheCapacity: the capacity is %d; it must be at least 0", capacity)
			return err
		}
		s.capacity, s.unbounded = capacity, false
		return nil
	}
	return option
}

// WithUnboundedCache keeps every root schema the engine compiles, and every
// type its [TypeCache]s build, for the engine's lifetime. Choose it when the
// program's struct types are fixed when it is built, which bounds the cache
// by the program; keep a capacity for a caller that creates types at run
// time, such as with reflect.StructOf, or compiles types its users supply.
func WithUnboundedCache() Option {
	option := func(s *settings) error { s.unbounded = true; return nil }
	return option
}

// WithOnUncached calls report with each type the engine compiled, or one of its
// [TypeCache]s built, and did not keep because the cache was full, which
// [CacheStats] counts. The next call for that type does the work again. report
// runs on the goroutine that asked for the type, before it gets its result, and
// must be safe for concurrent use. The last WithOnUncached applies.
func WithOnUncached(report func(reflect.Type)) Option {
	option := func(s *settings) error {
		if report == nil {
			return errNilOnUncached
		}
		s.onUncached = report
		return nil
	}
	return option
}

// WithLimits replaces all compile/access budgets. Start from DefaultLimits to
// adjust individual budgets. Zero and negative values are rejected.
func WithLimits(limits Limits) Option {
	option := func(s *settings) error {
		err := limits.check()
		if err != nil {
			err = fmt.Errorf("WithLimits: %w", err)
			return err
		}
		s.limits = limits
		return nil
	}
	return option
}

// Engine owns a field policy and a bounded cache. Use New to construct one.
// It must not be copied after first use. Compiling does not retain caller values.
type Engine struct {
	settings settings
	// schemas is nil in an Engine New did not build.
	schemas *writeOnceMap[reflect.Type, *Schema]
}

// CacheStats reports the engine's schema cache.
func (e *Engine) CacheStats() CacheStats {
	if e.schemas == nil {
		var none CacheStats
		return none
	}
	cacheStats := e.settings.stats(e.schemas)
	return cacheStats
}

// New creates an engine using exported Go field names, exact matching, a cache
// capacity of 256 root schemas, and DefaultLimits unless options override them.
func New(options ...Option) (*Engine, error) {
	s := settings{capacity: 256, limits: DefaultLimits()}
	for _, option := range options {
		if option == nil {
			err := failure("new", ErrSchema, nil, emptyPath, -1, errNilOption)
			return nil, err
		}
		err := option(&s)
		if err != nil {
			err = failure("new", ErrSchema, nil, emptyPath, -1, err)
			return nil, err
		}
	}
	if s.dropTies && !s.resolvesByDepth() {
		err := failure("new", ErrSchema, nil, emptyPath, -1, errDropTiesAlone)
		return nil, err
	}
	e := &Engine{settings: s, schemas: new(writeOnceMap[reflect.Type, *Schema])}
	return e, nil
}

// defaultEngine backs the package-level functions. It is unexported so that no
// library can change the field rules every other user of the package relies on.
var defaultEngine = MustNew()

// Default returns the process-wide engine behind [Compile], [CompileType],
// [Get], [GetAs], [Set], [WalkType] and [WalkValue]: exported Go field names,
// exact matching, [DefaultLimits] and a cache of 256 root schemas. A library
// with its own naming rules creates its own engine with [MustNew] or [New].
func Default() *Engine { return defaultEngine }

// Compile compiles T with the [Default] engine, reusing its cached schema.
func Compile[T any]() (*Schema, error) {
	schema, err := defaultEngine.Compile[T]()
	return schema, err
}

// CompileType compiles t with the [Default] engine, reusing its cached schema.
func CompileType(t reflect.Type) (*Schema, error) {
	compileType, err := defaultEngine.CompileType(t)
	return compileType, err
}

// MustNew is New for a package-level engine whose options are fixed in source.
// It panics if an option is invalid.
//
//	var columns = gowalker.MustNew(gowalker.WithTaggedFields("db"))
func MustNew(options ...Option) *Engine {
	e, err := New(options...)
	if err != nil {
		panic(err)
	}
	return e
}

// Compile compiles T without needing an instance, including an interface T.
func (e *Engine) Compile[T any]() (*Schema, error) {
	compileType, err := e.CompileType(reflect.TypeFor[T]())
	return compileType, err
}

// CompileType returns a fully constructed immutable schema for a runtime type.
// Concurrent cold requests may build independently; a schema is published
// only once complete, the first one kept, and a lookup of a kept type takes
// no lock. Recursive construction never waits on an unfinished cache entry.
func (e *Engine) CompileType(t reflect.Type) (*Schema, error) {
	if e == nil || e.schemas == nil {
		err := failure("compile", ErrType, t, emptyPath, -1, errNoEngine)
		return nil, err
	}
	if t == nil {
		err := failure("compile", ErrType, nil, emptyPath, -1, errNoType)
		return nil, err
	}
	cached, ok := e.schemas.load(t)
	if ok {
		return cached, nil
	}
	b := newBuilder(e)
	root, err := b.build(t, 0)
	if err != nil {
		return nil, err
	}
	err = b.view(root, onPath)
	if err != nil {
		return nil, err
	}
	schema := &Schema{engine: e, root: root}
	b.graph.schemas[root] = schema
	compileType, kept := e.schemas.publish(t, schema, e.settings.retains)
	if !kept {
		e.settings.reportUncached(t)
	}
	return compileType, nil
}
