package config

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// selfPointer points at itself: its chain of pointers ends nowhere.
type selfPointer *selfPointer

type cycNode struct {
	Name     string              `config:"name"`
	Next     *cycNode            `config:"next"`
	Prev     *cycNode            `config:"prev"`
	Children map[string]*cycNode `config:"children" validate:"dive"`
}

type cycSection struct {
	Port int         `config:"port"`
	Back *cycSection `config:"back"`
}

type cycCfg struct {
	Name    string      `config:"name"`
	Section *cycSection `config:"section"`
	Self    selfPointer `config:"-"`
	Any     any         `config:"-"`
	Chain   *cycNode    `config:"-"`
	Tree    *cycNode    `config:"-"`
	Parent  *cycCfg     `config:"-"`
	Valued  cycValuer   `config:"-"`
}

// cycValuer is validated as the node it returns.
type cycValuer struct{ node *cycNode }

func (v cycValuer) ValidatorValue() any { return v.node }

// A value holding a cycle on a path the default validator walks would keep
// it walking forever — spinning on a pointer that holds its own address,
// or recursing through a struct graph until the stack overflows and the
// process dies. The load refuses it with ErrValidation, naming the field
// where the cycle closes and the field it leads back to, and never the
// value.
func TestValidation_RefusesAValueHoldingACycle(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*cycCfg)
		want string
	}{
		{"pointer holding its own address", func(c *cycCfg) {
			var p selfPointer
			p = &p
			c.Self = p
		}, "Self holds a cycle back to Self"},
		{"interface holding a pointer to itself", func(c *cycCfg) {
			var a any
			a = &a
			c.Any = a
		}, "Any holds a cycle back to Any"},
		{"doubly linked structs", func(c *cycCfg) {
			a, b := &cycNode{Name: "a"}, &cycNode{Name: "b"}
			a.Next, b.Prev = b, a
			c.Chain = a
		}, "Chain.next.prev holds a cycle back to Chain"},
		{"map entry under a dive", func(c *cycCfg) {
			n := &cycNode{Name: "root"}
			n.Children = map[string]*cycNode{"self": n}
			c.Tree = n
		}, "Tree.children[self] holds a cycle back to Tree"},
		{"keyed section", func(c *cycCfg) {
			c.Section = &cycSection{Port: 1}
			c.Section.Back = c.Section
		}, "section.back holds a cycle back to section"},
		{"the config itself", func(c *cycCfg) { c.Parent = c }, "Parent holds a cycle back to $"},
		{"a validator value", func(c *cycCfg) {
			n := &cycNode{Name: "v"}
			n.Next = n
			c.Valued = cycValuer{node: n}
		}, "Valued.next holds a cycle back to Valued"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load[cycCfg](t.Context(), WithPostLoad(func(_ context.Context, c *cycCfg) error {
				tc.set(c)
				return nil
			}))
			require.ErrorIs(t, err, ErrValidation)
			require.NotErrorIs(t, err, ErrSchema)
			assert.Contains(t, err.Error(), tc.want)
			assert.NotContains(t, err.Error(), "0x", "no address is shown")
		})
	}
}

type cycUnwalkedCfg struct {
	Name     string     `config:"name"`
	Skipped  *cycNode   `config:"-" validate:"-"`
	NoStruct *cycNode   `config:"-" validate:"nostructlevel"`
	Only     *cycNode   `config:"-" validate:"structonly"`
	List     []*cycNode `config:"-"`
	hidden   *cycNode
}

type cycSharedCfg struct {
	Name  string     `config:"name"`
	A     *cycNode   `config:"-"`
	B     *cycNode   `config:"-"`
	Nodes []*cycNode `config:"-" validate:"dive"`
}

// A cycle the validator never walks into is not refused: behind
// validate:"-", nostructlevel or structonly, in a collection without a
// dive, or in an unexported field. Nor is a value that reaches one struct
// along several paths without returning to it.
func TestValidation_LoadsWhatTheValidatorNeverWalksInACycle(t *testing.T) {
	looped := func() *cycNode {
		n := &cycNode{Name: "n"}
		n.Next = n
		return n
	}
	_, err := Load[cycUnwalkedCfg](t.Context(), WithPostLoad(func(_ context.Context, c *cycUnwalkedCfg) error {
		c.Skipped, c.NoStruct, c.Only, c.List, c.hidden = looped(), looped(), looped(), []*cycNode{looped()}, looped()
		return nil
	}))
	require.NoError(t, err)

	_, err = Load[cycSharedCfg](t.Context(), WithPostLoad(func(_ context.Context, c *cycSharedCfg) error {
		// A diamond: two paths from top to bottom, every node reached
		// through two fields and both list entries.
		bottom := &cycNode{Name: "bottom"}
		mid := &cycNode{Name: "mid", Next: bottom, Prev: bottom}
		top := &cycNode{Name: "top", Next: mid, Prev: mid, Children: map[string]*cycNode{"a": mid, "b": bottom}}
		c.A, c.B, c.Nodes = top, top, []*cycNode{top, top}
		return nil
	}))
	require.NoError(t, err)
}

type cycPanickyValuer struct{ N int }

func (cycPanickyValuer) ValidatorValue() any { panic("caller valuer") }

type cycPanickyCfg struct {
	Value cycPanickyValuer `config:"value"`
}

// A panic raised by the caller's ValidatorValue is the caller's.
func TestValidation_ValuerPanicIsTheCallers(t *testing.T) {
	assert.PanicsWithValue(t, "caller valuer", func() {
		_, _ = Load[cycPanickyCfg](t.Context())
	})
}

type cycAnyCfg struct {
	Name  string `config:"name"`
	Extra any    `config:"-"`
}

// A config whose only path to a cycle is an interface is walked, and a self
// pointer a hook puts there refused.
func TestValidation_RefusesACycleInAnInterface(t *testing.T) {
	_, err := Load[cycAnyCfg](t.Context(), WithPostLoad(func(_ context.Context, c *cycAnyCfg) error {
		var a any
		a = &a
		c.Extra = a
		return nil
	}))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "Extra holds a cycle back to Extra")
}
