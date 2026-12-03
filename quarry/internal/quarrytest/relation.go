//go:build unit || integration

package quarrytest

import (
	"testing"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
)

// Stock keyed by (warehouse_id, sku), its moves and its tags: the resources
// of the composite-key relation tests.
type CrStock struct {
	WarehouseID int64  `json:"warehouse_id" db:"warehouse_id" quarry:"filter,sort"`
	SKU         string `json:"sku"          db:"sku"          quarry:"filter,sort"`
	Name        string `json:"name"         db:"name"         quarry:"filter"`
}

type CrMove struct {
	ID          int64  `json:"id"           db:"id"           quarry:"filter,sort"`
	WarehouseID int64  `json:"warehouse_id" db:"warehouse_id" quarry:"filter"`
	SKU         string `json:"sku"          db:"sku"          quarry:"filter"`
	Code        string `json:"code"         db:"code"         quarry:"filter"`
}

type CrTag struct {
	ID    string `json:"id"    db:"id"    quarry:"filter,sort"`
	Label string `json:"label" db:"label" quarry:"filter"`
}

// Declared relations over one fixture: devices have commands
// (soft-deleted, tenant-scoped), commands have receipts, devices belong to a
// device type (platform types shared, tenant types private: policy-scoped),
// devices and tags pair through device_tags, and assets belong to a parent
// asset (a relation back to its own table). Every declared relation of a
// device or an asset expands, an asset's children one an owner.

type RelDevice struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string     `json:"tenant_id"  db:"tenant_id"`
	Name      string     `json:"name"       db:"name"       quarry:"filter,sort" indexed:"true"`
	TypeID    *string    `json:"type_id"    db:"type_id"    quarry:"filter"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
	// Zones is a pair table compared by key (the relation tag).
	Zones []string `json:"-" db:"-" quarry:"filter" relation_name:"zones" relation:"device_zones,device_id,zone_id,id,tenant_id" indexed:"true"`
}

type RelCommand struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string     `json:"tenant_id"  db:"tenant_id"`
	DeviceID  string     `json:"device_id"  db:"device_id"  quarry:"filter"`
	Status    string     `json:"status"     db:"status"     quarry:"filter"`
	Attempts  int64      `json:"attempts"   db:"attempts"   quarry:"filter"`
	ExitCode  *int64     `json:"exit_code"  db:"exit_code"  quarry:"filter"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

type relReceipt struct {
	ID        string `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string `json:"tenant_id"  db:"tenant_id"`
	CommandID string `json:"command_id" db:"command_id" quarry:"filter"`
	OK        bool   `json:"ok"         db:"ok"         quarry:"filter"`
}

type relType struct {
	ID       string  `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID *string `json:"tenant_id" db:"tenant_id" quarry:"filter"`
	Name     string  `json:"name"      db:"name"      quarry:"filter"`
}

type relTag struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string     `json:"tenant_id"  db:"tenant_id"`
	Label     string     `json:"label"      db:"label"      quarry:"filter"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

type RelAsset struct {
	ID       string  `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string  `json:"tenant_id" db:"tenant_id"`
	Name     string  `json:"name"      db:"name"      quarry:"filter"`
	ParentID *string `json:"parent_id" db:"parent_id" quarry:"filter"`
}

type RelResources struct {
	Devices *quarry.Resource[RelDevice]
	Assets  *quarry.Resource[RelAsset]
}

// relationModel is the fixture's definitions and their relations.
func relationModel() (*quarry.Model, *quarry.Definition[RelDevice], *quarry.Definition[RelAsset]) {
	devices := quarry.MustDefine[RelDevice]("devices", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
	commands := quarry.MustDefine[RelCommand]("commands", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
	receipts := quarry.MustDefine[relReceipt]("receipts", quarry.TenantColumn("tenant_id"))
	types := quarry.MustDefine[relType]("device_types", quarry.TenantColumn("tenant_id"))
	tags := quarry.MustDefine[relTag]("tags", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
	assets := quarry.MustDefine[RelAsset]("assets", quarry.TenantColumn("tenant_id"))
	model := quarry.MustModel(
		quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed(), quarry.Includable(), quarry.Facetable(), quarry.Expandable(), quarry.OnDelete(quarry.Orphan))),
		quarry.Related(devices, "type", quarry.BelongsTo(types, "type_id", quarry.PolicyScoped(), quarry.Expandable(), quarry.Unenforced())),
		quarry.Related(devices, "tags", quarry.ManyToMany(tags, quarry.Junction{Table: "device_tags", Source: []string{"device_id"}, Target: []string{"tag_id"}, Tenant: "tenant_id"}, quarry.Indexed(), quarry.Includable(), quarry.Facetable(), quarry.Writable(), quarry.Expandable())),
		quarry.Related(devices, "shared_types", quarry.ManyToMany(types, quarry.Through("device_shared_types", "device_id", "type_id"), quarry.PolicyScoped(), quarry.Indexed(), quarry.Includable(), quarry.Facetable(), quarry.Writable(), quarry.Expandable())),
		quarry.Related(commands, "device", quarry.BelongsTo(devices, "device_id", quarry.Unenforced())),
		quarry.Related(commands, "receipts", quarry.HasMany(receipts, "command_id", quarry.Indexed(), quarry.OnDelete(quarry.Orphan))),
		quarry.Related(assets, "parent", quarry.BelongsTo(assets, "parent_id", quarry.Expandable(), quarry.Unenforced())),
		quarry.Related(assets, "children", quarry.HasMany(assets, "parent_id", quarry.Indexed(), quarry.Expandable(), quarry.ExpandLimit(1), quarry.OnDelete(quarry.Orphan))),
	)
	return model, devices, assets
}

// RelationResources builds the fixture's resources on p.
func RelationResources(t *testing.T, p *quarry.Provider) RelResources {
	t.Helper()
	model, devices, assets := relationModel()
	bound := BindModel(t, model, p)
	resources := RelResources{Devices: quarry.Of(bound, devices), Assets: quarry.Of(bound, assets)}
	return resources
}

// RelationScopeT1 is t1's scope: device types it may see are its own and
// the platform's.
func RelationScopeT1() quarry.Scope {
	relationScopeT1 := quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{
		"device_types": {Or: []*filter.PolicyConstraints{
			{Constraints: []*filter.PolicyConstraint{{Field: "tenant_id", Operator: filter.OpEq, Value: "t1"}}},
			{Constraints: []*filter.PolicyConstraint{{Field: "tenant_id", Operator: filter.OpNull}}},
		}},
	}}
	return relationScopeT1
}
