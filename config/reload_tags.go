package config

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
)

const (
	// ReloadRestart, "restart", is the default reload class: a process restart
	// is required.
	ReloadRestart = schema.ReloadRestart
	// ReloadLive, "live", declares that an applier applies changes in place.
	ReloadLive = schema.ReloadLive
)

// WithReloadTags enables the schema's reload classes for change routing.
// Restart keys are withheld from appliers and reported in PendingRestart.
// Other classes, including caller-defined labels, are live. A schema with no
// reload tags retains prefix-based routing. Metadata is available without this
// option; opting in separates declarations from existing caller-owned policy.
func WithReloadTags() ReloadOption {
	reloadOption := func(o *reloadOptions) { o.reloadTags = true }
	return reloadOption
}

// WithReloadTagChecks enables WithReloadTags and rejects live keys with no
// applier, and appliers that own no live keys, with ErrSchema. It checks the
// whole schema, including collection patterns, before reading any sources.
func WithReloadTagChecks() ReloadOption {
	reloadOption := func(o *reloadOptions) {
		o.reloadTags = true
		o.reloadTagChecks = true
	}
	return reloadOption
}

// RestartChanges returns caller-owned changes whose resolved class is restart.
// It is an offline declaration check, independent of runtime applier ownership.
func RestartChanges(changes []Change) []Change {
	restartChanges := cloneChanges(slices.DeleteFunc(slices.Clone(changes), func(c Change) bool {
		del := c.Field.Reload != ReloadRestart
		return del
	}))
	return restartChanges
}

func hasReloadTags(root *schema.Node) bool {
	seen := map[*schema.Node]bool{}
	var walk func(*schema.Node) bool
	walk = func(n *schema.Node) bool {
		if n == nil || seen[n] {
			return false
		}
		seen[n] = true
		for _, f := range n.Fields {
			if f.Reload != "" || walk(f.Node) {
				return true
			}
		}
		r := n.Remain
		if r != nil {
			if r.Reload != "" {
				return true
			}
			m, err := r.Node(schema.MetadataOf)
			if err == nil && walk(m) {
				return true
			}
		}
		ok := walk(n.Elem)
		return ok
	}
	ok := walk(root)
	return ok
}

// owner is the applier that owns key p, whose declared field — its
// Change's Field — is f, or -1 for none: a key whose field waits for a
// restart has no applier under the reload tags.
func (a *application) owner(p keypath.Path, f Field) int {
	if a.reloadTags && f.Reload == ReloadRestart {
		return -1
	}
	owner := a.owners.of(p)
	return owner
}

func (a *application) checkReloadOwnership() error {
	claimed := make([]bool, len(a.appliers))
	walking := map[*schema.Node]bool{}
	var walk func(*schema.Node, schema.Cursor) error
	// claim checks that an applier owns c, a value's key pattern.
	var claim func(schema.Cursor) error
	walk = func(n *schema.Node, c schema.Cursor) error {
		if !walking[n] {
			walking[n] = true
			defer delete(walking, n)
			switch n.Kind {
			case schema.NodeBranch:
				if len(n.Fields) > 0 || n.Remain != nil {
					for _, f := range n.Fields {
						err := walk(f.Node, c.IntoField(f))
						if err != nil {
							return err
						}
					}
					if n.Remain == nil {
						return nil
					}
					m := n.RemainMember(c.Sensitive())
					if m.Kind == schema.MemberRemain {
						err := claim(m.Cursor(c)) // compared whole, at section[*]
						return err
					}
					elem, err := m.Node(schema.MetadataOf)
					if err != nil {
						return err
					}
					err = walk(elem, m.Cursor(c))
					return err
				}
			case schema.NodeMap, schema.NodeList:
				kind := n.Type.Kind()
				if kind != reflect.Array {
					err := walk(n.Elem, c.IntoEntry(keypath.Segment{Kind: keypath.SegAny}, n.Type.Elem()))
					return err
				}
				typ := n.Type.Len()
				if typ > 0 {
					for i := range n.Type.Len() {
						err := walk(n.Elem, c.IntoEntry(keypath.Segment{Kind: keypath.SegIndex, Index: i}, n.Type.Elem()))
						if err != nil {
							return err
						}
					}
					return nil
				}
			}
		}
		err := claim(c)
		return err
	}
	claim = func(c schema.Cursor) error {
		s := cmp.Or(c.Owner.Reload, ReloadRestart)
		if s == ReloadRestart {
			return nil
		}
		representative, err := a.representative(c.Path)
		if err != nil {
			return err
		}
		owners := a.owners.of(representative)
		if owners < 0 {
			err = fmt.Errorf("%w: live key %s has no applier", ErrSchema, c.Path)
			return err
		}
		claimed[owners] = true
		for _, prefix := range a.owners {
			candidate, ok := instanceOf(prefix.path, c.Path, representative)
			if ok {
				i := a.owners.of(candidate)
				if i >= 0 {
					claimed[i] = true
				}
			}
		}
		return nil
	}
	err := walk(a.root, schema.Cursor{})
	if err != nil {
		return err
	}
	for i, live := range claimed {
		if !live {
			err = fmt.Errorf("%w: applier %q owns no live key", ErrSchema, a.appliers[i].hook.name)
			return err
		}
	}
	return nil
}

// instanceOf is the key of pattern, a claimed value's key pattern, that
// prefix names: representative, pattern's key outside every literal
// selector, with prefix's selectors in place of the [*]s they fill. ok is
// false when prefix names no key of pattern: it is longer, names another
// field, or names a key beneath the [*] of section[*], the keys a sensitive
// remain field collects, which are compared whole and are no keys of their
// own.
func instanceOf(prefix, pattern, representative keypath.Path) (keypath.Path, bool) {
	if len(prefix) > len(pattern) {
		return nil, false
	}
	candidate := slices.Clone(representative)
	for j, s := range prefix {
		switch {
		case s.Kind == keypath.SegAny:
			if pattern[j].Kind != keypath.SegAny && !segmentMatches(s, pattern[j]) {
				return nil, false
			}
		case representative[j].Kind == keypath.SegAny:
			return nil, false
		case pattern[j].Kind == keypath.SegAny:
			candidate[j] = s
		case s != pattern[j]:
			return nil, false
		}
	}
	return candidate, true
}

// representative picks one entry outside every literal selector, so an applier
// for a single map key, or for one key a remain field collects, cannot claim
// coverage of an unbounded collection. A remain field compared whole keeps
// its [*]: Diff names it so.
func (a *application) representative(pattern keypath.Path) (keypath.Path, error) {
	p := slices.Clone(pattern)
	for i, seg := range p {
		if seg.Kind != keypath.SegAny {
			continue
		}
		c, n, err := a.root.WalkTo(schema.Cursor{}, p[:i])
		if err != nil {
			err = fmt.Errorf("%w: checking reload ownership: %w", ErrSchema, err)
			return nil, err
		}
		if n.Kind == schema.NodeMap || n.Kind == schema.NodeBranch {
			matched := n.Kind == schema.NodeBranch && n.RemainMember(c.Sensitive()).Kind == schema.MemberRemain
			if matched {
				continue
			}
			name := ""
			for {
				collision := false
				for _, prefix := range a.owners {
					if len(prefix.path) > i && prefix.path[i].Kind != keypath.SegAny && prefix.path[i].Kind != keypath.SegIndex && prefix.path[i].Name == name {
						collision = true
						break
					}
				}
				matched = !collision && (n.Kind == schema.NodeMap || n.Collects(keypath.MemberSegment(name)))
				if matched {
					break
				}
				name += "_"
			}
			p[i] = keypath.Segment{Kind: keypath.SegKey, Name: name}
			if n.Kind == schema.NodeBranch {
				p[i] = keypath.MemberSegment(name)
			}
		} else {
			index := 0
			for {
				collision := false
				for _, prefix := range a.owners {
					if len(prefix.path) > i && prefix.path[i].Kind == keypath.SegIndex && prefix.path[i].Index == index {
						collision = true
						break
					}
				}
				if !collision {
					break
				}
				index++
			}
			p[i] = keypath.Segment{Kind: keypath.SegIndex, Index: index}
		}
	}
	return p, nil
}
