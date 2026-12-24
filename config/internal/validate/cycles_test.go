package validate

import (
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type cycNode struct {
	Name     string              `config:"name"`
	Next     *cycNode            `config:"next"`
	Prev     *cycNode            `config:"prev"`
	Children map[string]*cycNode `config:"children" validate:"dive"`
}

// cycValuer is validated as the node it returns.
type cycValuer struct{ node *cycNode }

func (v cycValuer) ValidatorValue() any { return v.node }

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

// The walk enters each struct once whatever the number of paths to it: a
// chain of diamonds, 2^64 paths deep, takes one step per node.
func TestRefuseCycles_WalksASharedStructOnce(t *testing.T) {
	top := &cycNode{Name: "bottom"}
	for range 64 {
		top = &cycNode{Next: top, Prev: top}
	}
	require.NoError(t, RefuseCycles(&cycSharedCfg{A: top}))

	top.Next.Next.Prev = top
	err := RefuseCycles(&cycSharedCfg{A: top})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "A.next.next.prev holds a cycle back to A")
}

// selfPointer points at itself: its chain of pointers ends nowhere.
type selfPointer *selfPointer

type cycServer struct {
	Host string `config:"host" validate:"required"`
	Port int    `config:"port" validate:"min=1"`
}

// cycAcyclicCfg holds what configs hold: no type on the validator's walk
// reaches itself, and no value there is an interface.
type cycAcyclicCfg struct {
	Name     string                `config:"name" validate:"required"`
	Server   cycServer             `config:"server"`
	TLS      *cycServer            `config:"tls"`
	Pools    []cycServer           `config:"pools" validate:"dive"`
	Named    map[string]*cycServer `config:"named" validate:"dive,keys,min=1,endkeys"`
	Started  time.Time             `config:"started"`
	Unwalked *cycNode              `config:"-" validate:"-"`
	Extra    map[string]any        `config:",remain"`
}

type cycAnyCfg struct {
	Name  string `config:"name"`
	Extra any    `config:"-"`
}

type cycRemainCfg struct {
	Name  string         `config:"name"`
	Extra map[string]any `config:",remain" validate:"dive"`
}

type cycValuedCfg struct {
	Valued cycValuer `config:"-"`
}

type cycSelfCfg struct {
	Self selfPointer `config:"-"`
}

// Whether a config type can hold a cycle on the validator's paths is decided
// from the type: a type the walk reaches again on its path, or a value it
// cannot know the type of, can; a cycle the validator never walks into
// cannot.
func TestMayHoldCycle(t *testing.T) {
	for name, tc := range map[string]struct {
		typ  reflect.Type
		want bool
	}{
		"scalars, structs and dived collections of them": {reflect.TypeFor[*cycAcyclicCfg](), false},
		"a cycle the validator never walks into":         {reflect.TypeFor[*cycUnwalkedCfg](), false},
		"structs linked back to one another":             {reflect.TypeFor[*cycSharedCfg](), true},
		"a pointer of its own type":                      {reflect.TypeFor[*cycSelfCfg](), true},
		"an interface":                                   {reflect.TypeFor[*cycAnyCfg](), true},
		"a dived remain field":                           {reflect.TypeFor[*cycRemainCfg](), true},
		"a validator value":                              {reflect.TypeFor[*cycValuedCfg](), true},
	} {
		assert.Equal(t, tc.want, mayHoldCycle(tc.typ), name)
	}
}

// A config whose type cannot hold a cycle costs validation no walk:
// RefuseCycles allocates nothing for it, where a walk allocates its path's
// bookkeeping.
func TestRefuseCycles_SkipsATypeThatCannotHoldOne(t *testing.T) {
	loop := &cycNode{Name: "loop"}
	loop.Next = loop
	require.NoError(t, RefuseCycles(&cycUnwalkedCfg{hidden: loop}), "the validator never enters an unexported field")

	acyclic := &cycAcyclicCfg{Name: "a", TLS: &cycServer{}, Pools: []cycServer{{}}, Named: map[string]*cycServer{"a": {}}}
	assert.Zero(t, testing.AllocsPerRun(10, func() { _ = RefuseCycles(acyclic) }))
	walked := &cycSharedCfg{A: &cycNode{Name: "a"}}
	assert.NotZero(t, testing.AllocsPerRun(10, func() { _ = RefuseCycles(walked) }), "a type that can hold one is walked")
}
