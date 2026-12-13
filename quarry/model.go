package quarry

import (
	"errors"
	"fmt"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// Model is a set of definitions and the relations among them, declared
// with no provider and bound together (Bind). A relation's owner and
// target are definitions, so two packages whose resources relate import
// neither each other: the model, in a package that knows both or in main,
// names both. A model's schema document for a member (Schema) carries its
// relation fields, as the bound resource serves it, so a tool reads
// relations without a database. NewModel runs every check of a relation
// that needs no provider; what a provider decides is Bind's.
//
// A definition can belong to several models, each with relations of its
// own, as a test binding a subset of an application's resources does. A
// model is immutable and safe for concurrent use.
type Model struct {
	// members are the model's definitions in the order its relations
	// first name them.
	members []*modelMember
	// byDecl is each member by its definition's declaration.
	byDecl map[*declaration]*modelMember
}

// modelMember is a definition in a model: the model's copy of its
// declaration, its relations added, its node in the model's tenant graph
// and the relations it owns.
type modelMember struct {
	def       AnyDefinition
	decl      *declaration
	node      *tenantNode
	relations []memberRelation
	doc       *documentCache
}

// memberRelation is a relation a member owns: its name, its declaration
// and its target member.
type memberRelation struct {
	name   string
	rel    Relation
	target *modelMember
}

// ModelRelation is a relation of a Model: Related's.
type ModelRelation struct {
	owner AnyDefinition
	name  string
	rel   Relation
}

// Related declares rel, named name, as a relation of owner's in a model
// (NewModel): requests filter owner's rows by it, and include, facet,
// expand and write it as its options allow. rel's target is a definition
// (HasMany, BelongsTo, ManyToMany).
func Related(owner AnyDefinition, name string, rel Relation) ModelRelation {
	related := ModelRelation{owner: owner, name: name, rel: rel}
	return related
}

// NewModel declares rels over their definitions, in order, and checks each
// as its owner and target declare them: names, columns and their types on
// both sides, the options against the relation's kind, the read sets, and
// the tenant columns each resource then reaches, at any depth, which one
// request binds one tenant to. A relation's target sees the relations
// declared on it, before and after, in a filter that nests it.
func NewModel(rels ...ModelRelation) (*Model, error) {
	m := &Model{byDecl: map[*declaration]*modelMember{}}
	for _, r := range rels {
		if !declared(r.owner) {
			err := fmt.Errorf("quarry: relation %q has no owner", r.name)
			return nil, err
		}
		owner := m.member(r.owner)
		if !declared(r.rel.target) {
			err := fmt.Errorf("quarry: %s: relation %q has no target", owner.decl.table, r.name)
			return nil, err
		}
		target := m.member(r.rel.target)
		field, err := owner.decl.relation(r.name, r.rel, target.decl, owner.node, target.node)
		if err != nil {
			return nil, err
		}
		err = owner.decl.addRelation(r.name, field)
		if err != nil {
			return nil, err
		}
		owner.relations = append(owner.relations, memberRelation{name: r.name, rel: r.rel, target: target})
	}
	err := m.pairInverses()
	if err != nil {
		return nil, err
	}
	return m, nil
}

// pairInverses marks each belongs-to whose target declares the has-many
// over the same columns, paired alike (core.RelationSchema.Inverse), and
// refuses a pair that disagrees on whether the schema enforces their
// foreign key: an enforced belongs-to with an OnDelete(Orphan) has-many,
// or an Unenforced one with any other rule, the default Restrict included.
func (m *Model) pairInverses() error {
	for _, owner := range m.members {
		for _, belongs := range owner.relations {
			if belongs.rel.kind != core.BelongsTo {
				continue
			}
			belongsTo := owner.decl.filterSchema.Fields[belongs.name].Relation
			for _, has := range belongs.target.relations {
				if has.rel.kind != core.HasMany || has.target != owner {
					continue
				}
				hasMany := belongs.target.decl.filterSchema.Fields[has.name].Relation
				inverse := samePairs(hasMany.SourceColumns, hasMany.OwnerColumns(), belongsTo.OwnerKey, belongsTo.SourceColumns)
				if !inverse {
					continue
				}
				orphans := hasMany.OnDelete == core.DeleteOrphan
				switch {
				case orphans && !belongsTo.Unenforced:
					err := fmt.Errorf("quarry: %s: relation %q is enforced, and %s's has-many %q over its columns declares OnDelete(Orphan), a relation the schema enforces no foreign key of: declare the belongs-to Unenforced, or the has-many's OnDelete as the foreign key carries it out",
						owner.decl.table, belongs.name, belongs.target.decl.table, has.name)
					return err
				case !orphans && belongsTo.Unenforced:
					err := fmt.Errorf("quarry: %s: relation %q is Unenforced, and %s's has-many %q over its columns declares OnDelete(%s), which a foreign key carries out: declare the has-many OnDelete(Orphan), or the belongs-to enforced",
						owner.decl.table, belongs.name, belongs.target.decl.table, has.name, deleteRuleName(hasMany.OnDelete))
					return err
				}
				belongsTo.Inverse = true
			}
		}
	}
	return nil
}

// declarationOf is def's declaration, nil for a nil def or a nil
// *Definition[T].
func declarationOf(def AnyDefinition) *declaration {
	if def == nil {
		return nil
	}
	d := def.definition()
	return d
}

// declared reports whether def is a definition: neither nil nor a nil
// *Definition[T].
func declared(def AnyDefinition) bool {
	d := declarationOf(def)
	ok := d != nil
	return ok
}

// MustModel is NewModel for a model that cannot fail but for a programming
// error, such as one in a package-level variable; it panics with
// NewModel's error.
func MustModel(rels ...ModelRelation) *Model {
	m, err := NewModel(rels...)
	if err != nil {
		panic(err)
	}
	return m
}

// member is def's member of m, added on first use: a copy of its
// declaration, schemas cloned, and a node of its own in the tenant graph.
func (m *Model) member(def AnyDefinition) *modelMember {
	d := def.definition()
	existing, ok := m.byDecl[d]
	if ok {
		return existing
	}
	decl := d.clone(d.filterSchema.Clone())
	added := &modelMember{def: def, decl: &decl, node: newTenantNode(d.table, d.tenantColumn), doc: newDocumentCache()}
	m.members = append(m.members, added)
	m.byDecl[d] = added
	return added
}

// Definitions are the model's definitions, in the order its relations
// first name them.
func (m *Model) Definitions() []AnyDefinition {
	defs := make([]AnyDefinition, len(m.members))
	for i, member := range m.members {
		defs[i] = member.def
	}
	return defs
}

// Schema is the schema document of def's resource as a resource bound from
// m serves it, relation fields and revision included: what a tool reads of
// a member with no provider. It is nil for a definition m does not hold.
// Changing it changes nothing m declares.
func (m *Model) Schema(def AnyDefinition) *SchemaResponse {
	d := declarationOf(def)
	member, ok := m.byDecl[d]
	if !ok {
		return nil
	}
	e := declarationEntry(member.decl, member.doc)
	doc := e.document()
	return doc
}

// FilterSchema is a copy of the filter schema of def's resource as a
// resource bound from m parses requests by, relation fields included: what
// a tool reads of a member's fields with no provider, such as a check of
// the fields an authorization policy names, run before any database is
// opened. It is nil for a definition m does not hold. Changing it changes
// nothing m declares.
func (m *Model) FilterSchema(def AnyDefinition) *filter.ResourceSchema {
	d := declarationOf(def)
	member, ok := m.byDecl[d]
	if !ok {
		return nil
	}
	schema := member.decl.filterSchema.Clone()
	return schema
}

// ModelBindOption is an option of Model.Bind: a BindOption, which every
// member is bound with, or For's, which one member is.
type ModelBindOption interface {
	addToModel(o *modelBindOptions)
}

// modelBindOptions are Model.Bind's options: those every member takes,
// and each named member's own, by its definition's declaration.
type modelBindOptions struct {
	every []BindOption
	each  map[*declaration][]BindOption
}

func (opt BindOption) addToModel(o *modelBindOptions) { o.every = append(o.every, opt) }

// memberOptions are one member's options (For).
type memberOptions struct {
	def  AnyDefinition
	opts []BindOption
}

func (opt memberOptions) addToModel(o *modelBindOptions) {
	if o.each == nil {
		o.each = map[*declaration][]BindOption{}
	}
	d := declarationOf(opt.def)
	o.each[d] = append(o.each[d], opt.opts...)
}

// For binds the member def with opts beside the options every member
// takes (Model.Bind): its key generator (WithKeyGenerator) and default
// functions (WithDefaultFunc), which only it declares.
func For(def AnyDefinition, opts ...BindOption) ModelBindOption {
	options := memberOptions{def: def, opts: opts}
	return options
}

// errNotMember is For naming a definition the model does not hold.
var errNotMember = errors.New("is no member of the model")

// Bind builds every member of m on provider p, for p's whole life, as
// Definition.Bind builds one, its relations included: the resources it
// returns (Of) are complete, and nothing changes them after. Each member
// is bound with the BindOptions among opts, which every member takes,
// such as the clock (WithClock), and with For's for it; Bind refuses a
// member's options as Definition.Bind does, and For naming a definition m
// does not hold. On a provider whose database holds its tables itself
// (the memory provider), it declares them there.
func (m *Model) Bind(p *Provider, opts ...ModelBindOption) (*Resources, error) {
	var given modelBindOptions
	for _, opt := range opts {
		opt.addToModel(&given)
	}
	for d := range given.each {
		if d == nil {
			err := errors.New("quarry: For names no definition")
			return nil, err
		}
		_, ok := m.byDecl[d]
		if !ok {
			err := fmt.Errorf("quarry: For(%s): %w", d.table, errNotMember)
			return nil, err
		}
	}
	// One clone of every member's filter schema, so a relation's target is
	// the bound target's schema, with the computed columns its provider
	// resolves.
	schemas := make([]*filter.ResourceSchema, len(m.members))
	for i, member := range m.members {
		schemas[i] = member.decl.filterSchema
	}
	cloned := filter.CloneSchemas(schemas...)
	bound := make([]*resourceCore, len(m.members))
	for i, member := range m.members {
		own := given.each[member.def.definition()]
		memberOpts := slices.Concat(given.every, own)
		cfg, err := newBindConfig(memberOpts)
		if err != nil {
			err = fmt.Errorf("quarry: %s: %w", member.decl.table, err)
			return nil, err
		}
		c, err := member.decl.bind(p, cfg, cloned[i], member.node)
		if err != nil {
			return nil, err
		}
		bound[i] = c
	}
	index := make(map[*modelMember]int, len(m.members))
	for i, member := range m.members {
		index[member] = i
	}
	for i, member := range m.members {
		c := bound[i]
		for _, r := range member.relations {
			target := bound[index[r.target]]
			if r.rel.expandable {
				field := c.filterSchema.Fields[r.name]
				c.expansions[r.name] = c.newExpansion(field, target)
			}
			if r.rel.kind == core.HasMany {
				c.children[r.name] = target
			}
		}
	}
	rs := &Resources{members: bound, byDecl: make(map[*declaration]any, len(m.members))}
	for i, member := range m.members {
		c := bound[i]
		err := c.declare(c.desc)
		if err != nil {
			return nil, err
		}
		rs.byDecl[member.def.definition()] = member.def.resourceOf(c)
	}
	return rs, nil
}

// Resources are the resources a Model bound, one per member (Of), which
// RegisterResources registers together.
type Resources struct {
	// members are the bound resources' cores in the model's member order.
	members []*resourceCore
	// byDecl are the bound resources, each the *Resource[T] of its
	// member's Definition[T] (AnyDefinition.resourceOf), by that
	// definition's declaration.
	byDecl map[*declaration]any
}

// Of is def's resource among rs, the resources a model bound. It panics
// for a definition the model does not hold: a wiring error, as one
// MustDefine panics with.
func Of[T any](rs *Resources, def *Definition[T]) *Resource[T] {
	d := def.definition()
	if d == nil {
		panic("quarry: Of names no definition")
	}
	bound, ok := rs.byDecl[d]
	if !ok {
		panic(fmt.Sprintf("quarry: Of(%s): %v", d.table, errNotMember))
	}
	// byDecl holds each member under its own definition's declaration,
	// which only a Definition[T] has.
	r, _ := bound.(*Resource[T])
	return r
}
