//go:build unit

package quarry_test

import (
	"context"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/modeltest/device"
	"github.com/ashtonian/pkg/quarry/internal/modeltest/tag"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

type modelTicket struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	Title    string `json:"title"     db:"title"     quarry:"filter"`
}

type modelPart struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	TicketID string `json:"ticket_id" db:"ticket_id" quarry:"filter"`
}

type modelKeys struct{}

func (modelKeys) NewKey(context.Context) (quarry.Key, error) {
	key := quarry.Key{"k-1"}
	return key, nil
}

func modelTickets(opts ...quarry.ResourceOption) *quarry.Definition[modelTicket] {
	all := append([]quarry.ResourceOption{quarry.TenantColumn("tenant_id")}, opts...)
	def := quarry.MustDefine[modelTicket]("model_tickets", all...)
	return def
}

func modelParts(table string) *quarry.Definition[modelPart] {
	def := quarry.MustDefine[modelPart](table, quarry.TenantColumn("tenant_id"))
	return def
}

// Two packages declare devices and tags, and a model in a third relates
// them both ways: neither package imports the other, and the model's
// documents carry the relations a definition alone does not.
func TestModel_RelatesDefinitionsOfPackagesThatImportNeither(t *testing.T) {
	const devicePkg = "github.com/ashtonian/pkg/quarry/internal/modeltest/device"
	const tagPkg = "github.com/ashtonian/pkg/quarry/internal/modeltest/tag"
	listed := packageImports(t, devicePkg, tagPkg)
	assert.NotContains(t, listed[devicePkg].Deps, tagPkg)
	assert.NotContains(t, listed[tagPkg].Deps, devicePkg)

	devices := device.Define()
	tags := tag.Define()
	model, err := quarry.NewModel(
		quarry.Related(devices, "tags", quarry.ManyToMany(tags, quarry.Through("device_tags", "device_id", "tag_id"), quarry.Indexed(), quarry.Writable(), quarry.Includable())),
		quarry.Related(tags, "devices", quarry.ManyToMany(devices, quarry.Through("device_tags", "tag_id", "device_id"), quarry.Indexed())),
	)
	require.NoError(t, err)
	tables := []string{}
	for _, def := range model.Definitions() {
		tables = append(tables, def.Table())
	}
	assert.Equal(t, []string{"devices", "tags"}, tables)
	assert.Contains(t, model.Schema(devices).Filter.Fields, "tags")
	assert.Contains(t, model.Schema(tags).Filter.Fields, "devices")
	assert.NotContains(t, devices.Schema().Filter.Fields, "tags", "the definition alone")

	bound := quarrytest.BindModel(t, model, onPostgres)
	_, err = quarry.Of(bound, devices).ParseList(url.Values{filter.ParamFilter: {`{"tags":{"$some":{"label":"x"}}}`}})
	require.NoError(t, err)
	_, err = quarry.Of(bound, tags).ParseList(url.Values{filter.ParamFilter: {`{"devices":{"$some":{"name":"x"}}}`}})
	require.NoError(t, err)
}

// Model.Bind gives every member the BindOptions among its options, and a
// member For names its own; it refuses them as Definition.Bind does,
// naming the member, and refuses For naming a definition the model does
// not hold.
func TestModel_Bind_GivesEachMemberItsOptions(t *testing.T) {
	tickets := modelTickets(quarry.GeneratedKeys())
	parts := modelParts("model_parts")
	model := quarry.MustModel(quarry.Related(tickets, "parts", quarry.HasMany(parts, "ticket_id")))
	instant := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return instant }
	bound := quarrytest.BindModel(t, model, onPostgres, quarry.WithClock(now), quarry.For(tickets, quarry.WithKeyGenerator(modelKeys{})))
	assert.NotNil(t, quarry.Of(bound, parts))

	var none *quarry.Definition[modelTicket]
	stranger := modelParts("strangers")
	for _, tc := range []struct {
		name string
		opts []quarry.ModelBindOption
		is   error
		want string
	}{
		{
			name: "a member's need unmet",
			is:   quarry.ErrBindOptionMissing,
			want: "quarry: model_tickets: the definition needs a bind option it was not given: GeneratedKeys needs WithKeyGenerator",
		},
		{
			name: "every member given what one member declares",
			opts: []quarry.ModelBindOption{quarry.WithKeyGenerator(modelKeys{})},
			is:   quarry.ErrBindOptionUndeclared,
			want: "quarry: model_parts: a bind option the definition does not declare: WithKeyGenerator, and the keys come from client",
		},
		{
			name: "an option given every member and one member again",
			opts: []quarry.ModelBindOption{quarry.WithClock(now), quarry.For(tickets, quarry.WithKeyGenerator(modelKeys{}), quarry.WithClock(now))},
			want: "quarry: model_tickets: WithClock is given 2 times",
		},
		{
			name: "For a definition the model does not hold",
			opts: []quarry.ModelBindOption{quarry.For(tickets, quarry.WithKeyGenerator(modelKeys{})), quarry.For(stranger)},
			want: "quarry: For(strangers): is no member of the model",
		},
		{
			name: "For no definition",
			opts: []quarry.ModelBindOption{quarry.For(tickets, quarry.WithKeyGenerator(modelKeys{})), quarry.For(none)},
			want: "quarry: For names no definition",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := model.Bind(onPostgres, tc.opts...)
			require.EqualError(t, err, tc.want)
			if tc.is != nil {
				assert.ErrorIs(t, err, tc.is)
			}
		})
	}
}

// A model refuses a relation with no owner or no target, and answers for
// the definitions it holds only: Schema is nil for another, and Of panics.
func TestModel_RefusesWhatItDoesNotHold(t *testing.T) {
	tickets := modelTickets()
	parts := modelParts("model_parts")
	var none *quarry.Definition[modelTicket]
	for _, tc := range []struct {
		name string
		rel  quarry.ModelRelation
		want string
	}{
		{"no owner", quarry.Related(nil, "parts", quarry.HasMany(parts, "ticket_id")), `quarry: relation "parts" has no owner`},
		{"a nil owner", quarry.Related(none, "parts", quarry.HasMany(parts, "ticket_id")), `quarry: relation "parts" has no owner`},
		{"no target", quarry.Related(tickets, "parts", quarry.HasMany(nil, "ticket_id")), `quarry: model_tickets: relation "parts" has no target`},
		{"a nil target", quarry.Related(parts, "ticket", quarry.BelongsTo(none, "ticket_id")), `quarry: model_parts: relation "ticket" has no target`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := quarry.NewModel(tc.rel)
			require.EqualError(t, err, tc.want)
			assert.PanicsWithError(t, tc.want, func() { quarry.MustModel(tc.rel) })
		})
	}

	model := quarry.MustModel(quarry.Related(tickets, "parts", quarry.HasMany(parts, "ticket_id")))
	stranger := modelParts("strangers")
	assert.Nil(t, model.Schema(stranger))
	assert.Nil(t, model.Schema(nil))
	bound := quarrytest.BindModel(t, model, onPostgres)
	assert.PanicsWithValue(t, "quarry: Of(strangers): is no member of the model", func() { quarry.Of(bound, stranger) })
	assert.PanicsWithValue(t, "quarry: Of names no definition", func() { quarry.Of(bound, none) })
}

// Nothing changes a bound resource: binding its model again, or another
// model over its definition, leaves the document it serves as it was, and
// each binding is a resource of its own.
func TestModel_ResourcesAreCompleteAtBind(t *testing.T) {
	tickets := modelTickets()
	withParts := quarry.MustModel(quarry.Related(tickets, "parts", quarry.HasMany(modelParts("model_parts"), "ticket_id")))
	withNotes := quarry.MustModel(quarry.Related(tickets, "notes", quarry.HasMany(modelParts("model_notes"), "ticket_id")))

	first := quarry.Of(quarrytest.BindModel(t, withParts, onPostgres), tickets)
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, first))
	served := reg.SchemaFor("model_tickets")

	again := quarry.Of(quarrytest.BindModel(t, withParts, onPostgres), tickets)
	quarrytest.BindModel(t, withNotes, onPostgres)
	assert.NotSame(t, first, again)
	assert.Equal(t, served, reg.SchemaFor("model_tickets"))
	assert.Contains(t, served.Filter.Fields, "parts")
	assert.NotContains(t, served.Filter.Fields, "notes")
}

// A definition belongs to every model that names it, as a test binding a
// subset of an application's resources does: each model declares its own
// relations, and holds its own tenant graph, over a copy of the
// definition, which stays as it was declared.
func TestModel_ADefinitionBelongsToSeveralModels(t *testing.T) {
	devices := quarrytest.Tenanted[quarrytest.GraphDevice[int64]]("devices")
	commands := quarrytest.Tenanted[quarrytest.GraphCommand[int32]]("commands")
	tags := quarry.MustDefine[quarrytest.UntenantedTag]("tags")
	withCommands := quarry.MustModel(quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())))
	withTags := quarry.MustModel(quarry.Related(devices, "tags", quarry.ManyToMany(tags, quarry.Through("device_tags", "device_id", "tag_id"), quarry.Indexed())))

	assert.Contains(t, withCommands.Schema(devices).Filter.Fields, "commands")
	assert.NotContains(t, withCommands.Schema(devices).Filter.Fields, "tags")
	assert.Contains(t, withTags.Schema(devices).Filter.Fields, "tags")
	assert.NotContains(t, withTags.Schema(devices).Filter.Fields, "commands")
	declared := devices.Schema().Filter.Fields
	assert.NotContains(t, declared, "commands", "the definition")
	assert.NotContains(t, declared, "tags", "the definition")

	commandedSet := quarrytest.BindModel(t, withCommands, onPostgres)
	taggedSet := quarrytest.BindModel(t, withTags, onPostgres)
	commanded := quarry.Of(commandedSet, devices)
	tagged := quarry.Of(taggedSet, devices)
	assert.Contains(t, commanded.FilterSchema().Fields, "commands")
	assert.NotContains(t, commanded.FilterSchema().Fields, "tags")
	assert.Contains(t, tagged.FilterSchema().Fields, "tags")
	assert.NotContains(t, tagged.FilterSchema().Fields, "commands")

	_, err := listArgs(t, commanded, "", "3000000000")
	require.ErrorIs(t, err, quarry.ErrTenantInvalid, "devices reach commands' int32 tenant column in this model")
	args, err := listArgs(t, tagged, "", "3000000000")
	require.NoError(t, err, "and not in this one")
	assert.Contains(t, args, "3000000000")
}

// A model is safe for concurrent use: one model binds, and serves its
// documents, from several goroutines at once.
func TestModel_BindsConcurrently(t *testing.T) {
	tickets := modelTickets()
	parts := modelParts("model_parts")
	model := quarry.MustModel(
		quarry.Related(tickets, "parts", quarry.HasMany(parts, "ticket_id", quarry.Includable())),
		quarry.Related(parts, "ticket", quarry.BelongsTo(tickets, "ticket_id")),
	)
	errs := make([]error, 4)
	docs := make([]*quarry.SchemaResponse, len(errs))
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			docs[i] = model.Schema(parts)
			bound, err := model.Bind(onPostgres)
			if err != nil {
				errs[i] = err
				return
			}
			_, errs[i] = quarry.Of(bound, tickets).ParseList(url.Values{filter.ParamInclude: {"parts"}})
		})
	}
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err)
		assert.Equal(t, docs[0], docs[i])
	}
}
