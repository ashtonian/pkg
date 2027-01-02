package reload

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/config/internal/diff"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"

	"github.com/ashtonian/pkg/config"
)

// TriggerInitial is the Trigger of the apply an [Applier] with ApplyInitial
// receives once, after the first load. It never names a reload.
const TriggerInitial = "initial"

// Applier applies the part of a published config it owns to the running
// process: a log level to a slog.LevelVar, limits to a pool, gates to a
// router. Register it with [WithApplier].
//
// After every published config the reloader calls each applier that owes
// something — once, in registration order, holding the reload's single-flight
// slot — with the keys it owns whose published value differs from what it
// last acknowledged. Returning nil acknowledges every change it was given
// except the RestartKeys it returns, which wait for a restart and are
// offered again on every later config. Returning an error, or panicking,
// acknowledges nothing and leaves the applier uncertain — what it did with
// the keys it was given may have half happened — so later calls give it
// those keys again, Retry set, until a call applies each of them.
type Applier[T any] struct {
	// Name identifies the applier in stats, errors and logs; unique within a
	// reloader.
	Name string
	// Prefixes are the keys the applier owns, in the package's key grammar:
	// a section (db), one value (logging.level), an entry
	// (features["audit"]), a key a config:",remain" field collects
	// (plugins.foo), the keys a sensitive remain field collects, which Diff
	// compares whole (vault[*]), or a pattern (features[*].gate). Each is
	// spelled as CanonicalKey spells a key, so it names what Diff names:
	// main.port is primary.port when main is primary's former name, and
	// by_port["010"] is by_port["10"]; a map entry whose key does not read
	// back as it decodes fails construction with [config.ErrKey]. It owns every key
	// at or beneath them unless another applier's prefix is more specific:
	// longer, or as long with more literal map keys and indexes.
	Prefixes []string
	// ApplyInitial applies the first load once, before the constructor
	// returns: every key the applier owns, as a change from nothing. Its
	// error, or any restart key, fails construction with [ErrApply]. Without
	// it the first load counts as applied: the caller builds what the applier
	// would set from [Reloader.Config] before serving.
	ApplyInitial bool
	// Apply applies ev.Changes. It must be idempotent: a retry passes
	// changes it may already have made.
	Apply func(ctx context.Context, ev ApplyEvent[T]) (ApplyResult, error)
}

// ApplyEvent is what an [Applier] is asked to apply.
type ApplyEvent[T any] struct {
	// Trigger names what published the config: a Trigger* constant, or
	// [TriggerInitial].
	Trigger string
	// Generation is the published config's generation.
	Generation uint64
	// Retry reports a call after a failure: a failed call may have half
	// applied the keys it was given. Changes then also lists each of those
	// keys whose published value is again what the applier acknowledged —
	// Old and New alike — so that it is applied again. A key that waits on
	// a structure the applier does not own whole is left out of every call
	// until it can be applied, and the applier stays uncertain until then.
	Retry bool
	// Previous is the config published before Desired, nil for the initial
	// apply. It is not what this applier applied — Changes are measured
	// from that.
	Previous *T
	// Desired is the config just published; shared and immutable.
	Desired *T
	// Changes are the keys the applier owns whose published value differs
	// from what it last acknowledged, as [config.Diff] reports them, and on a
	// retry the keys a failed call left uncertain. It is never empty.
	Changes []config.Change
}

// ApplyResult is what an [Applier] that returns nil applied.
type ApplyResult struct {
	// RestartKeys are keys of the event's Changes left unapplied because
	// they take a restart. Every other change is acknowledged.
	RestartKeys []string
}

// ApplyError reports the appliers that did not apply a config, and those
// that did. After a reload the config is published and live, and each
// applier that failed is called again on the next one. On a reloader's
// first load (Initial) nothing is published and the reloader is not built,
// but the appliers in Applied acted on the config: roll them back, as for
// an [AbandonedApplyError]. It wraps [ErrApply] and every failure's cause.
type ApplyError struct {
	Failures []ApplierFailure
	// Applied names the appliers that applied the config, in the order they
	// ran.
	Applied []string
	// Initial reports the ApplyInitial appliers of a reloader's first load,
	// which was never published.
	Initial bool
}

// ApplierFailure is one applier's failure to apply a config: one a reload
// published, or a reloader's first load, which an ApplierFailure keeps from
// being published.
type ApplierFailure struct {
	Applier string
	Err     error
}

func (e *ApplyError) Error() string {
	var b strings.Builder
	switch {
	case !e.Initial:
		b.WriteString("configuration published but not fully applied")
	case len(e.Applied) == 0:
		b.WriteString("configuration not applied at start, so nothing was published")
	default:
		b.WriteString("configuration not applied at start, so nothing was published, though appliers ")
		b.WriteString(strings.Join(e.Applied, ", "))
		b.WriteString(" applied it")
	}
	for i, f := range e.Failures {
		if i == 0 {
			b.WriteString(": ")
		} else {
			b.WriteString("; ")
		}
		b.WriteString(f.Applier + ": " + f.Err.Error())
	}
	msg := b.String()
	return msg
}

func (e *ApplyError) Unwrap() []error {
	errs := []error{ErrApply}
	for _, f := range e.Failures {
		errs = append(errs, f.Err)
	}
	return errs
}

// WithApplier registers a; appliers run in registration order. An applier
// with no name or a repeated one, no Apply, or no prefix fails construction,
// as does a prefix that names no key of the config, reaches beneath an
// interface or a value compared whole — a key a sensitive config:",remain"
// field collects included, which [config.Diff] compares whole at section[*] —
// names a struct's keys by [*], or is as specific as another applier's and
// could name the same key. section[*] itself, for a sensitive remain field,
// is a prefix. See [Applier].
//
// With appliers registered, the reloader accounts for every key: a change no
// applier owns, or one an applier returned as a restart key, is reported in
// [Snapshot].PendingRestart until it is applied or reverted. Register an
// applier for keys your code reads from [Reloader.Config] on every use, so
// they do not read as waiting for a restart.
func WithApplier[T any](a Applier[T]) Option {
	h := applierHook{
		target:   reflect.TypeFor[*T](),
		name:     a.Name,
		prefixes: slices.Clone(a.Prefixes),
		initial:  a.ApplyInitial,
	}
	apply := a.Apply
	if apply != nil {
		h.run = func(ctx context.Context, ev any) (ApplyResult, error) {
			applyResult, err := apply(ctx, ev.(ApplyEvent[T]))
			return applyResult, err
		}
	}
	option := func(o *options) { o.appliers = append(o.appliers, h) }
	return option
}

// applierHook is an [Applier] with its config type erased, so Option
// stays non-generic; target is the *T it was written for.
type applierHook struct {
	target   reflect.Type
	name     string
	prefixes []string
	initial  bool
	run      func(ctx context.Context, ev any) (ApplyResult, error)
}

// application is a reloader's account of what its appliers have
// acknowledged. Each acknowledger — an applier, or the first load standing
// for the keys no applier owns — is held as the keys where what it
// acknowledged differs from the published config: an applier that has
// applied everything holds nothing, and a reload is accounted from its
// publication's changes alone. Guarded by the reloader's slot.
type application struct {
	reloadTags bool
	root       *schema.Node
	appliers   []*applierState
	owners     ownership
	// boot is the first load, for the keys no applier owns: it never
	// acknowledges, so it holds every such key that has changed since.
	boot ackDiff
}

type applierState struct {
	hook applierHook
	ack  ackDiff
	// deferred are the restart keys of its last successful call.
	deferred map[string]bool
	// unsure are the keys failed calls were given that no later call has
	// applied: what was done with them is unknown. The applier is uncertain
	// while any remains.
	unsure map[string]diff.KeyRef
	status ApplierStatus // counters and the last outcome
}

func newApplication(root *schema.Node, hooks []applierHook) (*application, error) {
	a := &application{root: root}
	names := map[string]bool{}
	for i, h := range hooks {
		switch {
		case h.name == "":
			err := fmt.Errorf("%w: WithApplier %d has no Name", config.ErrOption, i)
			return nil, err
		case names[h.name]:
			err := fmt.Errorf("%w: WithApplier %q is registered twice", config.ErrOption, h.name)
			return nil, err
		case h.run == nil:
			err := fmt.Errorf("%w: WithApplier %q has no Apply", config.ErrOption, h.name)
			return nil, err
		case len(h.prefixes) == 0:
			err := fmt.Errorf("%w: WithApplier %q owns no key; give it Prefixes", config.ErrOption, h.name)
			return nil, err
		}
		names[h.name] = true
		seen := map[string]bool{}
		for _, s := range h.prefixes {
			p, err := applierPrefix(root, s)
			if err != nil {
				err = fmt.Errorf("config: WithApplier %q: %w", h.name, err)
				return nil, err
			}
			pString := p.String()
			if seen[pString] {
				err = fmt.Errorf("%w: WithApplier %q lists %s twice", config.ErrOption, h.name, p)
				return nil, err
			}
			seen[p.String()] = true
			a.owners = append(a.owners, newOwnedPrefix(p, i))
		}
		a.appliers = append(a.appliers, &applierState{
			hook:     h,
			deferred: map[string]bool{},
			unsure:   map[string]diff.KeyRef{},
			status:   ApplierStatus{Name: h.name},
		})
	}
	err := a.owners.check(hooks)
	if err != nil {
		return nil, err
	}
	return a, nil
}

// applierPrefix parses and checks one prefix against the config's schema,
// and spells it as Diff spells the keys it names (see schema.SpellSegment): it must
// name a key Diff can report. A key a remain field collects is a member of
// its section (plugins.foo); one a sensitive remain field collects is not,
// since Diff compares that field whole, at section[*], which a prefix may
// name.
func applierPrefix(root *schema.Node, s string) (keypath.Path, error) {
	p, err := keypath.Parse(s)
	if err != nil {
		return nil, err
	}
	at, n := schema.Cursor{}, root
	for i := 1; i <= len(p); i++ {
		seg := &p[i-1]
		if n.Kind == schema.NodeBranch {
			whole := n.RemainWhole(at.Sensitive())
			switch {
			case seg.Kind == keypath.SegAny && whole:
				// The remain field's keys, compared whole: Diff's section[*].
			case seg.Kind == keypath.SegAny && n.Remain != nil:
				err = fmt.Errorf("%w %s: %s compares the keys its remain field collects one by one; own %s, or name one of them", config.ErrKey, p, at.Path.OrRoot(), at.Path.OrRoot())
				return nil, err
			case seg.Kind == keypath.SegAny:
				err = fmt.Errorf("%w %s: %s is a struct; own it, or name a key it holds", config.ErrKey, p, at.Path.OrRoot())
				return nil, err
			case n.Collects(*seg) && whole:
				err = fmt.Errorf("%w %s: it reaches beneath %s, which is sensitive and compared whole", config.ErrKey, p, at.Path.Any())
				return nil, err
			}
		}
		_, err = schema.SpellSegment(n, p, i-1)
		if err != nil {
			return nil, err
		}
		c, next, err := root.WalkTo(schema.Cursor{}, p[:i])
		if err != nil {
			return nil, err
		}
		if len(c.Path) < i {
			err = fmt.Errorf("%w %s: it reaches beneath %s, whose keys are not compared one by one", config.ErrKey, p, c.Path.OrRoot())
			return nil, err
		}
		if i < len(p) && next.Kind != schema.NodeBranch && c.Sensitive() {
			err = fmt.Errorf("%w %s: it reaches beneath %s, which is sensitive and compared whole", config.ErrKey, p, c.Path)
			return nil, err
		}
		at, n = c, next
	}
	return p, nil
}

// ownership resolves which applier owns a key.
type ownership []ownedPrefix

type ownedPrefix struct {
	path     keypath.Path
	applier  int
	literals int // map keys and indexes named, not matched by [*]
}

func newOwnedPrefix(p keypath.Path, applier int) ownedPrefix {
	o := ownedPrefix{path: p, applier: applier}
	for _, s := range p {
		if s.Kind == keypath.SegKey || s.Kind == keypath.SegIndex {
			o.literals++
		}
	}
	return o
}

// outranks reports whether o is more specific than q: longer, or as long
// with more literal selectors.
func (o ownedPrefix) outranks(q ownedPrefix) bool {
	if len(o.path) != len(q.path) {
		outranks := len(o.path) > len(q.path)
		return outranks
	}
	outranks := o.literals > q.literals
	return outranks
}

func (o ownedPrefix) matches(p keypath.Path) bool {
	if len(p) < len(o.path) {
		return false
	}
	for i, s := range o.path {
		if !segmentMatches(s, p[i]) {
			return false
		}
	}
	return true
}

// segmentMatches reports whether s, a prefix's segment, matches k, a key's:
// [*] matches a map key, a list index, and the [*] of section[*], the keys
// a sensitive remain field collects, compared whole.
func segmentMatches(s, k keypath.Segment) bool {
	if s.Kind == keypath.SegAny {
		ok := k.Kind == keypath.SegKey || k.Kind == keypath.SegIndex || k.Kind == keypath.SegAny
		return ok
	}
	ok := s == k
	return ok
}

// meet reports whether a and b, two prefixes of one length, match one key.
func meet(a, b keypath.Path) bool {
	for i := range a {
		switch {
		case a[i].Kind == keypath.SegAny:
			if !segmentMatches(a[i], b[i]) {
				return false
			}
		case !segmentMatches(b[i], a[i]):
			return false
		}
	}
	return true
}

// check rejects two appliers' prefixes that are equally specific and could
// name one key: neither would win it.
func (o ownership) check(hooks []applierHook) error {
	for i, a := range o {
		for _, b := range o[i+1:] {
			if a.applier == b.applier || a.outranks(b) || b.outranks(a) || !meet(a.path, b.path) {
				continue
			}
			err := fmt.Errorf("%w: WithApplier %q (%s) and %q (%s) are equally specific and both own keys like %s",
				config.ErrOption, hooks[a.applier].name, a.path, hooks[b.applier].name, b.path, a.path)
			return err
		}
	}
	return nil
}

// of returns the applier that owns key p, or -1 when none does.
func (o ownership) of(p keypath.Path) int {
	best := -1
	var bestPrefix ownedPrefix
	for _, op := range o {
		if op.matches(p) && (best < 0 || op.outranks(bestPrefix)) {
			best, bestPrefix = op.applier, op
		}
	}
	return best
}

// published is one key a publication changed, kept past the walk that found
// it: what was published there before, detached from that config, and what
// is published there now.
type published struct {
	diff.KeyRef
	key    string
	whole  bool
	held   heldValue   // the previous value
	now    schema.Side // the new value: a view into the new config
	change config.Change
}

func newPublished(root *schema.Node, d *diff.Delta) published {
	p := published{
		KeyRef: diff.KeyRef{Path: slices.Clone(d.Path), Ord: slices.Clone(d.Ord)},
		key:    d.Path.String(),
		whole:  d.Whole,
		held:   holdSide(d, 0),
		now:    d.Sides[1],
		change: publishedChange(d.Change(root)),
	}
	return p
}

// heldValue is what an acknowledgement holds at a key, detached from every
// config: no pointer into one remains, so holding it keeps no old config
// alive.
type heldValue struct {
	present bool
	isNil   bool
	// shape reports a struct, map or list compared by presence and nil-ness
	// alone; typ is its type, so it can be rebuilt.
	shape bool
	typ   reflect.Type
	v     reflect.Value // a value compared by content: an unaddressable copy
}

// holdSide detaches side i of d.
func holdSide(d *diff.Delta, i int) heldValue {
	s := d.Sides[i]
	h := heldValue{present: s.Present, isNil: s.IsNil}
	if s.V.IsValid() {
		h.typ = s.V.Type()
	}
	if d.Mode == diff.DeltaShape && !d.Whole {
		h.shape = true
		return h
	}
	if s.V.IsValid() {
		h.v = decode.Detach(s.V)
	}
	return h
}

// side is h as a comparison side.
func (h heldValue) side() schema.Side {
	s := schema.Side{V: h.v, Present: h.present, IsNil: h.isNil}
	return s
}

// same reports whether h holds what s does.
func (h heldValue) same(s schema.Side) bool {
	if h.shape {
		same := h.present == s.Present && h.isNil == s.IsNil
		return same
	}
	same := diff.SameValue(h.side(), s)
	return same
}

// ackEntry is one key where an acknowledgement differs from the published
// config.
type ackEntry struct {
	diff.KeyRef
	key string
	// whole reports a key compared whole: held is the whole value
	// acknowledged there, and nothing beneath it has an entry.
	whole bool
	held  heldValue
	// change is the difference as a Change: Old what was acknowledged, New
	// what is published.
	change config.Change
}

// ackDiff is where one acknowledgement differs from the published config,
// by key.
type ackDiff map[string]*ackEntry

func (d ackDiff) sorted() []*ackEntry {
	entries := slices.Collect(maps.Values(d))
	slices.SortFunc(entries, func(a, b *ackEntry) int {
		cmp := diff.CompareOrd(a.Ord, b.Ord)
		return cmp
	})
	return entries
}

// covering returns the entry compared whole that p lies strictly beneath.
func (d ackDiff) covering(p keypath.Path) *ackEntry {
	for i := len(p) - 1; i > 0; i-- {
		e := d[p[:i].String()]
		if e != nil && e.whole {
			return e
		}
	}
	return nil
}

// atOrBeneath returns the entries at or beneath p, in walk order.
func (d ackDiff) atOrBeneath(p keypath.Path) []*ackEntry {
	var out []*ackEntry
	for _, e := range d {
		if len(e.Path) >= len(p) && slices.Equal(e.Path[:len(p)], p) {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b *ackEntry) int {
		cmp := diff.CompareOrd(a.Ord, b.Ord)
		return cmp
	})
	return out
}

// rebaser moves acknowledgements from one published config to the next.
type rebaser struct {
	root *schema.Node
	prev reflect.Value // the config published before
	next reflect.Value // the config being published
}

// rebase returns cur, an acknowledgement's difference from the previous
// published config, as its difference from the next, given changes, the
// publication's changes among the keys it covers, in walk order. cur is
// not changed.
func (r rebaser) rebase(cur ackDiff, changes []published) (ackDiff, error) {
	if len(changes) == 0 {
		return cur, nil
	}
	out := maps.Clone(cur)
	if out == nil {
		out = ackDiff{}
	}
	var stale []string // entries compared whole whose published value changed
	wholes := 0
	for _, e := range out {
		if e.whole {
			wholes++
		}
	}
	for _, c := range changes {
		if wholes > 0 {
			w := out.covering(c.Path)
			if w != nil {
				stale = append(stale, w.key)
				continue
			}
		}
		if c.whole {
			held := c.held
			atOrBeneath := out.atOrBeneath(c.Path)
			if len(atOrBeneath) > 0 {
				if len(atOrBeneath) == 1 && atOrBeneath[0].key == c.key && atOrBeneath[0].whole {
					stale = append(stale, c.key)
					continue
				}
				var err error
				held, err = r.merge(c, atOrBeneath)
				if err != nil {
					return nil, err
				}
				for _, e := range atOrBeneath {
					delete(out, e.key)
				}
			}
			out[c.key] = &ackEntry{KeyRef: c.KeyRef, key: c.key, whole: true, held: held, change: c.change}
			wholes++
			stale = append(stale, c.key)
			continue
		}
		e := out[c.key]
		if e != nil && e.whole {
			stale = append(stale, c.key)
			continue
		} else if e != nil {
			if e.held.same(c.now) {
				delete(out, c.key)
			} else {
				out[c.key] = e.publishedAs(c.change.New)
			}
			continue
		}
		out[c.key] = &ackEntry{KeyRef: c.KeyRef, key: c.key, held: c.held, change: c.change}
	}
	for _, key := range stale {
		e := out[key]
		if e != nil {
			err := r.restate(out, e)
			if err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// publishedAs is e with the published side of its change replaced.
func (e *ackEntry) publishedAs(v config.Value) *ackEntry {
	next := *e
	next.change.New = v
	publishedAs := &next
	return publishedAs
}

// restate compares e, an entry compared whole, with what the next config
// publishes at its key: it goes when they are equal, stays whole while they
// still differ whole, and otherwise becomes the keys beneath that differ.
func (r rebaser) restate(out ackDiff, e *ackEntry) error {
	now, n, f := diff.Locate(r.root, r.next, e.Path)
	var found []published
	err := diff.CompareFrom(e.KeyRef, n, f, e.held.side(), now, func(d *diff.Delta) {
		found = append(found, newPublished(r.root, d))
	})
	if err != nil {
		return err
	}
	delete(out, e.key)
	if len(found) == 0 {
		return nil
	}
	if found[0].key == e.key && found[0].whole {
		out[e.key] = &ackEntry{KeyRef: e.KeyRef, key: e.key, whole: true, held: e.held, change: found[0].change}
		return nil
	}
	for _, c := range found {
		out[c.key] = &ackEntry{KeyRef: c.KeyRef, key: c.key, whole: c.whole, held: c.held, change: c.change}
	}
	return nil
}

// merge is what was acknowledged at c's key, which the publication changed
// whole while the acknowledgement differed at or beneath it: the previous
// published value with the acknowledged sides of within written in.
func (r rebaser) merge(c published, within []*ackEntry) (heldValue, error) {
	own := within[0]
	if own.key == c.key && !own.held.present {
		return own.held, nil // nothing was acknowledged there
	}
	base, n, _ := diff.Locate(r.root, r.prev, c.Path)
	if n == nil {
		err := fmt.Errorf("config: acknowledged key %s is not in the previous config", c.key)
		return heldValue{}, err
	}
	slot := reflect.New(schema.AnyType).Elem()
	if base.V.IsValid() {
		slot.Set(deepcopy.Value(base.V))
	}
	present := base.Present
	for _, e := range within {
		rel := e.Path[len(c.Path):]
		if len(rel) == 0 {
			present = e.held.present
		}
		err := writeHeld(slot, rel, e.held)
		if err != nil {
			err = fmt.Errorf("config: acknowledged key %s: %w", e.key, err)
			return heldValue{}, err
		}
	}
	s := schema.Resolve(slot)
	h := heldValue{present: present, isNil: present && s.IsNil}
	if s.V.IsValid() {
		h.typ, h.v = s.V.Type(), decode.Detach(s.V)
	}
	return h, nil
}

// writeHeld writes h at rel beneath slot, a settable value, through
// pointers, interfaces, structs, maps and lists, rebuilding a container the
// path needs. A key beneath a nil or absent container is not written:
// nothing can hold it.
func writeHeld(slot reflect.Value, rel keypath.Path, h heldValue) error {
	if len(rel) == 0 {
		err := setHeld(slot, h)
		return err
	}
	v := slot
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	kind := v.Kind()
	if kind == reflect.Interface {
		if v.IsNil() {
			return nil
		}
		inner := reflect.New(v.Elem().Type()).Elem()
		inner.Set(v.Elem())
		err := writeHeld(inner, rel, h)
		if err != nil {
			return err
		}
		v.Set(inner)
		return nil
	}
	n, err := schema.Of(v.Type())
	if err != nil {
		return err
	}
	seg, rest := rel[0], rel[1:]
	switch n.Kind {
	case schema.NodeBranch:
		m, ok := n.MemberAt(seg)
		if !ok {
			err = fmt.Errorf("%s has no key %s", gowalker.TypeText(v.Type()), keypath.Path{seg})
			return err
		}
		slot, via, ok := m.Slot(v)
		if !ok {
			return nil // beneath a nil embedded pointer
		}
		err = writeHeld(slot, append(via, rest...), h)
		return err
	case schema.NodeMap:
		key, err := n.Keys.Parse(seg.Name)
		if err != nil {
			err = fmt.Errorf("%s is keyed by %s, which entry %q does not decode into: %w", gowalker.TypeText(v.Type()), gowalker.TypeText(v.Type().Key()), seg.Name, err)
			return err
		}
		if len(rest) == 0 && !h.present {
			if !v.IsNil() {
				v.SetMapIndex(key, reflect.Value{})
			}
			return nil
		}
		cur := reflect.Value{}
		if !v.IsNil() {
			cur = v.MapIndex(key)
		}
		if !cur.IsValid() && len(rest) > 0 {
			return nil
		}
		elem := reflect.New(v.Type().Elem()).Elem()
		if cur.IsValid() {
			elem.Set(cur)
		}
		err = writeHeld(elem, rest, h)
		if err != nil {
			return err
		}
		if v.IsNil() {
			v.Set(reflect.MakeMap(v.Type()))
		}
		v.SetMapIndex(key, elem)
		return nil
	case schema.NodeList:
		i := seg.Index
		if len(rest) == 0 && !h.present {
			matched := v.Kind() == reflect.Slice && i < v.Len()
			if matched {
				v.Set(v.Slice(0, i))
			}
			return nil
		}
		vLen := v.Len()
		if i >= vLen {
			matched := v.Kind() != reflect.Slice || i > v.Len() || len(rest) > 0
			if matched {
				return nil
			}
			v.Set(reflect.Append(v, reflect.Zero(v.Type().Elem())))
		}
		writeHeldErr := writeHeld(v.Index(i), rest, h)
		return writeHeldErr
	}
	return nil
}

// setHeld sets slot, a value of some declared type, to h.
func setHeld(slot reflect.Value, h heldValue) error {
	switch {
	case !h.present:
		slot.Set(reflect.Zero(slot.Type()))
		return nil
	case h.isNil:
		matched := h.typ != nil && (h.typ.Kind() == reflect.Map || h.typ.Kind() == reflect.Slice)
		if matched {
			err := setResolved(slot, reflect.Zero(h.typ)) // a typed nil keeps its type
			return err
		}
		slot.Set(reflect.Zero(slot.Type()))
		return nil
	case h.shape:
		cur := schema.Resolve(slot)
		matched := cur.V.IsValid() && !cur.IsNil && cur.V.Type() == h.typ
		if matched {
			return nil // the container is there; what it holds is written key by key
		}
		var empty reflect.Value
		kind := h.typ.Kind()
		switch kind {
		case reflect.Map:
			empty = reflect.MakeMap(h.typ)
		case reflect.Slice:
			empty = reflect.MakeSlice(h.typ, 0, 0)
		default:
			empty = reflect.Zero(h.typ)
		}
		err := setResolved(slot, empty)
		return err
	}
	err := setResolved(slot, h.v)
	return err
}

// setResolved stores v, a dereferenced value, in slot, through the pointers
// slot's type declares.
func setResolved(slot, v reflect.Value) error {
	kind := slot.Kind()
	switch kind {
	case reflect.Pointer:
		p := reflect.New(slot.Type().Elem())
		err := setResolved(p.Elem(), v)
		if err != nil {
			return err
		}
		slot.Set(p)
		return nil
	case reflect.Interface:
		vType := v.Type()
		slotType := slot.Type()
		if !vType.Implements(slotType) {
			err := fmt.Errorf("a %s cannot be held by a %s", gowalker.TypeText(v.Type()), gowalker.TypeText(slot.Type()))
			return err
		}
	default:
		vType := v.Type()
		slotType := slot.Type()
		if vType != slotType {
			err := fmt.Errorf("a %s cannot be held by a %s", gowalker.TypeText(v.Type()), gowalker.TypeText(slot.Type()))
			return err
		}
	}
	slot.Set(v)
	return nil
}

// publishedChange is c as a reload publishes it.
func publishedChange(c diff.Change) config.Change {
	change := config.Change{
		Key:        c.Key,
		Structural: c.Structural,
		Field:      config.Field(c.Field),
		Old:        config.Value(c.Old),
		New:        config.Value(c.New),
	}
	return change
}

// describeAt describes s, the value at a key of node n that f makes
// sensitive or not, as Diff would.
func describeAt(n *schema.Node, f schema.Frame, s schema.Side) config.Value {
	switch {
	case n == nil:
		v := config.Value(diff.Describe(s, true))
		return v
	case n.Kind == schema.NodeLeaf:
		v := config.Value(diff.Describe(s, f.Sensitive() || diff.UncheckedValue(s)))
		return v
	case f.Sensitive() && n.Kind != schema.NodeBranch:
		v := config.Value(diff.Describe(s, true))
		return v
	case diff.Composite(s), n.Kind != schema.NodeDynamic:
		v := config.Value(diff.Shape(s))
		return v
	}
	v := config.Value(diff.Describe(s, diff.UncheckedValue(s)))
	return v
}

// owed is one change an applier is called with or owes: an entry of its
// acknowledgement, or a key a failed call left uncertain offered again.
type owed struct {
	diff.KeyRef
	change config.Change
	entry  *ackEntry // nil for a key offered again
}

// applyPlan is what one published config asks of the appliers.
type applyPlan struct {
	owes      [][]*ackEntry     // per applier: what it owes, in walk order
	events    [][]owed          // per applier: what it is called with
	blocked   []map[string]bool // per applier: keys it owes but cannot apply live
	unclaimed []*ackEntry       // keys no applier owns that differ from the first load
}

// plan measures what the appliers owe against cfg, the published config. A
// key that appears, disappears or turns nil — a structure — changes live
// only when one applier owns it and every change beneath it: otherwise the
// whole transition waits for a restart, and no applier is called with its
// part. initial skips that rule: a first apply builds from nothing.
func (a *application) plan(cfg reflect.Value, initial bool) *applyPlan {
	n := len(a.appliers)
	p := &applyPlan{
		owes:      make([][]*ackEntry, n),
		events:    make([][]owed, n),
		blocked:   make([]map[string]bool, n),
		unclaimed: a.boot.sorted(),
	}
	type transition struct {
		path  keypath.Path
		owner int
	}
	var transitions []transition
	for i, st := range a.appliers {
		p.owes[i] = st.ack.sorted()
		for _, e := range p.owes[i] {
			if e.change.Structural {
				transitions = append(transitions, transition{e.Path, i})
			}
		}
	}
	for _, e := range p.unclaimed {
		if e.change.Structural {
			transitions = append(transitions, transition{e.Path, -1})
		}
	}
	// othersBeneath reports a change another applier owes strictly beneath
	// path.
	othersBeneath := func(i int, path keypath.Path) bool {
		for _, e := range p.unclaimed {
			if beneath(e.Path, path) {
				return true
			}
		}
		for j, owes := range p.owes {
			if j == i {
				continue
			}
			for _, e := range owes {
				if beneath(e.Path, path) {
					return true
				}
			}
		}
		return false
	}
	live := func(i int, path keypath.Path) bool {
		live := initial || !slices.ContainsFunc(transitions, func(t transition) bool {
			if t.owner != i {
				ok := beneath(path, t.path)
				return ok
			}
			ok := (beneath(path, t.path) || slices.Equal(path, t.path)) && othersBeneath(i, t.path)
			return ok
		})
		return live
	}
	for i, st := range a.appliers {
		p.blocked[i] = map[string]bool{}
		var events []owed
		for _, e := range p.owes[i] {
			if live(i, e.Path) {
				events = append(events, owed{KeyRef: e.KeyRef, change: e.change, entry: e})
			} else {
				p.blocked[i][e.key] = true
			}
		}
		for key, ref := range st.unsure {
			if st.ack[key] != nil || !live(i, ref.Path) {
				continue
			}
			now, n, f := diff.Locate(a.root, cfg, ref.Path)
			v := describeAt(n, f, now)
			events = append(events, owed{KeyRef: ref, change: config.Change{Key: key, Field: config.Field(diff.OwnerOf(a.root, ref.Path)), Old: v, New: v}})
		}
		slices.SortFunc(events, func(a, b owed) int {
			cmp := diff.CompareOrd(a.Ord, b.Ord)
			return cmp
		})
		p.events[i] = events
	}
	return p
}

// beneath reports whether key p lies strictly beneath key prefix.
func beneath(p, prefix keypath.Path) bool {
	ok := len(p) > len(prefix) && slices.Equal(p[:len(prefix)], prefix)
	return ok
}

// pending is what rebasing a publication would make the acknowledgements:
// committed only if the config is published.
type pending struct {
	appliers []ackDiff
	boot     ackDiff
}

// rebase measures every acknowledgement against next, published after prev
// with changes, without changing the application.
func (a *application) rebase(prev, next reflect.Value, changes []published) (*pending, error) {
	r := rebaser{root: a.root, prev: prev, next: next}
	byOwner := make([][]published, len(a.appliers))
	var unowned []published
	for _, c := range changes {
		owner := a.owner(c.Path, c.change.Field)
		if owner >= 0 {
			byOwner[owner] = append(byOwner[owner], c)
		} else {
			unowned = append(unowned, c)
		}
	}
	p := &pending{appliers: make([]ackDiff, len(a.appliers))}
	for i, st := range a.appliers {
		d, err := r.rebase(st.ack, byOwner[i])
		if err != nil {
			return nil, err
		}
		p.appliers[i] = d
	}
	d, err := r.rebase(a.boot, unowned)
	if err != nil {
		return nil, err
	}
	p.boot = d
	return p, nil
}

func (a *application) commit(p *pending) {
	for i, st := range a.appliers {
		st.ack = p.appliers[i]
	}
	a.boot = p.boot
}

// start records the first load, cfg: every applier without ApplyInitial has
// applied what it owns, and the keys no applier owns are the baseline of
// what waits for a restart. An applier with ApplyInitial owes each of its
// keys as a change from nothing; owned lists them, the first load compared
// with no config.
func (a *application) start(owned []published) {
	for _, c := range owned {
		st := a.appliers[a.owner(c.Path, c.change.Field)]
		if st.ack == nil {
			st.ack = ackDiff{}
		}
		st.ack[c.key] = &ackEntry{KeyRef: c.KeyRef, key: c.key, whole: c.whole, held: c.held, change: c.change}
	}
}

// initialOwner reports whether key p belongs to an applier with
// ApplyInitial.
func (a *application) initialOwner(p keypath.Path) bool {
	i := a.owner(p, config.Field(diff.OwnerOf(a.root, p)))
	initialOwner := i >= 0 && a.appliers[i].hook.initial
	return initialOwner
}

// account reports each applier's state and what waits for a restart:
// changes no applier owns, transitions no one applier owns whole, and
// restart keys.
func (a *application) account(p *applyPlan) ([]ApplierStatus, []config.Change) {
	statuses := make([]ApplierStatus, len(a.appliers))
	waiting := slices.Clone(p.unclaimed)
	for i, st := range a.appliers {
		owes := st.ack.sorted()
		for _, e := range owes {
			if p.blocked[i][e.key] || st.deferred[e.key] {
				waiting = append(waiting, e)
			}
		}
		maps.DeleteFunc(st.deferred, func(k string, _ bool) bool {
			del := st.ack[k] == nil
			return del
		})
		statuses[i] = st.status.clone()
		statuses[i].Uncertain = len(st.unsure) > 0
		statuses[i].Pending = entryChanges(owes)
	}
	slices.SortFunc(waiting, func(a, b *ackEntry) int {
		cmp := diff.CompareOrd(a.Ord, b.Ord)
		return cmp
	})
	changes := entryChanges(waiting)
	return statuses, changes
}

// entryChanges returns the changes of entries, nil for none.
func entryChanges(entries []*ackEntry) []config.Change {
	if len(entries) == 0 {
		return nil
	}
	out := make([]config.Change, len(entries))
	for i, e := range entries {
		out[i] = cloneChange(e.change)
	}
	return out
}

func owedChanges(events []owed) []config.Change {
	out := make([]config.Change, len(events))
	for i, e := range events {
		out[i] = cloneChange(e.change)
	}
	return out
}

// applyAll calls every applier with something to apply in p, for the config
// published as generation gen, and records what each did. It returns the
// outcomes in registration order and the failures.
func (r *Reloader[T]) applyAll(ctx context.Context, trigger string, gen uint64, prev, cfg *T, p *applyPlan) ([]ApplyOutcome, []ApplierFailure) {
	var outcomes []ApplyOutcome
	var failures []ApplierFailure
	for i, st := range r.app.appliers {
		events := p.events[i]
		if len(events) == 0 {
			continue
		}
		out := ApplyOutcome{Applier: st.hook.name}
		fail := func(err error) {
			out.Error = &config.Problem{Kind: config.KindApply, Message: err.Error()}
			st.status.LastError = out.Error
			failures = append(failures, ApplierFailure{Applier: st.hook.name, Err: err})
			r.logger.ErrorContext(ctx, "config applier failed", slog.String("applier", st.hook.name), slog.String("trigger", trigger), slog.Uint64("generation", gen), slog.Any("error", err))
		}
		err := ctx.Err()
		if err != nil {
			// Published, but this applier was never called: nothing of it
			// happened, and it is called on the next published config.
			fail(fmt.Errorf("not called: %w", err))
			outcomes = append(outcomes, out)
			continue
		}
		res, err := r.callApplier(ctx, st, ApplyEvent[T]{
			Trigger:    trigger,
			Generation: gen,
			Retry:      len(st.unsure) > 0,
			Previous:   prev,
			Desired:    cfg,
			Changes:    owedChanges(events),
		})
		var restart map[string]bool
		if err == nil {
			restart, err = restartKeys(res.RestartKeys, events)
		}
		now := r.clock.Now().UTC()
		if err != nil {
			for _, e := range events {
				st.unsure[e.change.Key] = e.KeyRef
			}
			st.status.Failures++
			st.status.LastFailure = now
			fail(err)
			outcomes = append(outcomes, out)
			continue
		}
		st.acknowledge(events, restart)
		st.status.LastApplied = now
		if len(st.unsure) == 0 {
			st.status.LastError = nil
		}
		for _, e := range events {
			if restart[e.change.Key] {
				out.Deferred = append(out.Deferred, e.change.Key)
			} else {
				out.Applied = append(out.Applied, e.change.Key)
			}
		}
		outcomes = append(outcomes, out)
	}
	return outcomes, failures
}

// acknowledge records events applied, except the keys in restart: what was
// published there is now what the applier holds, and a key a failed call
// left uncertain is certain again. A restart key stays as it was.
func (st *applierState) acknowledge(events []owed, restart map[string]bool) {
	for _, e := range events {
		if restart[e.change.Key] {
			continue
		}
		delete(st.unsure, e.change.Key)
		if e.entry != nil {
			delete(st.ack, e.entry.key)
		}
	}
	st.deferred = restart
}

// callApplier runs st's applier once, a panic turned into its error and its
// stack logged.
func (r *Reloader[T]) callApplier(ctx context.Context, st *applierState, ev ApplyEvent[T]) (res ApplyResult, err error) {
	st.status.Invocations++
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		stack := debug.Stack()
		r.logger.ErrorContext(ctx, "config applier panicked", slog.String("applier", st.hook.name), slog.String("trigger", ev.Trigger), slog.Uint64("generation", ev.Generation), slog.String("stack", string(stack)))
		err = cfgerr.ErrPanicked
	}()
	res, err = st.hook.run(ctx, ev)
	return res, err
}

// restartKeys checks an applier's restart keys against the changes it was
// given.
func restartKeys(keys []string, events []owed) (map[string]bool, error) {
	given := map[string]bool{}
	for _, e := range events {
		given[e.change.Key] = true
	}
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		switch {
		case !given[k]:
			err := fmt.Errorf("returned restart key %s, which is not one of its changes", k)
			return nil, err
		case out[k]:
			err := fmt.Errorf("returned restart key %s twice", k)
			return nil, err
		}
		out[k] = true
	}
	return out, nil
}

// applyInitial runs the ApplyInitial appliers on the first load, to be
// published as generation 1, and returns the names of those that applied
// it. Any failure or restart key fails construction, and so does ctx
// ending before the last applier returns.
func (r *Reloader[T]) applyInitial(ctx context.Context, cfg *T, p *applyPlan) ([]string, error) {
	var failures []ApplierFailure
	var applied []string
	for i, st := range r.app.appliers {
		if !st.hook.initial {
			continue
		}
		err := cfgerr.Ended(ctx)
		if err != nil {
			err = initialApplyError(applied, failures, err)
			return applied, err
		}
		res, err := r.callApplier(ctx, st, ApplyEvent[T]{
			Trigger:    TriggerInitial,
			Generation: 1,
			Desired:    cfg,
			Changes:    owedChanges(p.events[i]),
		})
		var restart map[string]bool
		if err == nil {
			restart, err = restartKeys(res.RestartKeys, p.events[i])
		}
		if err == nil && len(restart) > 0 {
			err = fmt.Errorf("cannot apply %s at start: a first apply takes no restart keys", strings.Join(slices.Sorted(maps.Keys(restart)), ", "))
		}
		if err != nil {
			failures = append(failures, ApplierFailure{Applier: st.hook.name, Err: err})
			continue
		}
		st.acknowledge(p.events[i], nil)
		st.status.LastApplied = r.clock.Now().UTC()
		applied = append(applied, st.hook.name)
	}
	err := initialApplyError(applied, failures, cfgerr.Ended(ctx))
	return applied, err
}

// initialApplyError is why the first load's ApplyInitial appliers fail
// construction: the appliers that failed, and, when ctx ended with ctxErr,
// its abandonment. Each names the appliers in applied for rollback. It is
// nil when there is neither.
func initialApplyError(applied []string, failures []ApplierFailure, ctxErr error) error {
	switch {
	case len(failures) == 0 && ctxErr == nil:
		return nil
	case len(failures) == 0:
		err := abandonedInitial(applied, ctxErr)
		return err
	}
	failed := &ApplyError{Failures: failures, Applied: slices.Clone(applied), Initial: true}
	if ctxErr == nil {
		return failed
	}
	err := errors.Join(abandonedInitial(applied, ctxErr), failed)
	return err
}

// AbandonedApplyError reports a reloader's first load abandoned after
// ApplyInitial appliers had applied it: ctx ended before the next applier
// ran, or before generation 1 was published. Nothing is published and the
// reloader is not built, but the appliers in Applied acted on the config:
// roll them back. It wraps ctx.Err() and its cause, not [ErrFailed].
type AbandonedApplyError struct {
	// Applied names the appliers that applied the config, in the order they
	// ran.
	Applied []string
	// Err is why ctx ended.
	Err error
}

func (e *AbandonedApplyError) Error() string {
	msg := fmt.Sprintf("config initial load abandoned after appliers %s applied it: %v", strings.Join(e.Applied, ", "), e.Err)
	return msg
}

func (e *AbandonedApplyError) Unwrap() error { return e.Err }

// appliedBy names the appliers among outcomes that applied their config,
// in the order they ran.
func appliedBy(outcomes []ApplyOutcome) []string {
	var names []string
	for _, o := range outcomes {
		if o.Error == nil {
			names = append(names, o.Applier)
		}
	}
	return names
}

// abandonedInitial is the error of a first load abandoned because ctx ended
// with err, once the appliers in applied had applied it.
func abandonedInitial(applied []string, err error) error {
	if len(applied) == 0 {
		err = fmt.Errorf("config initial load abandoned: %w", err)
		return err
	}
	abandoned := &AbandonedApplyError{Applied: slices.Clone(applied), Err: err}
	return abandoned
}
