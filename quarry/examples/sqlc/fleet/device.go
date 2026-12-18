package fleet

import (
	"fmt"
	"time"

	"github.com/ashtonian/pkg/quarry"
)

// Device is the resource quarry serves. Its tags are the API's contract:
// what a client may filter, sort, facet, create and patch. It is the
// application's type rather than sqlc's generated model, so a migration
// changes the API only when someone edits this struct.
type Device struct {
	ID        string    `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string    `json:"-"          db:"tenant_id"`
	Name      string    `json:"name"       db:"name"       quarry:"filter,sort,patch" required:"create,replace" filter_ops:"eq,ilike,contains"`
	Kind      string    `json:"kind"       db:"kind"       quarry:"filter,facet,create" required:"create" enum:"sensor,gateway,camera" facet:"terms:10"`
	Firmware  string    `json:"firmware"   db:"firmware"   quarry:"filter,sort,patch" required:"create,replace"`
	Online    bool      `json:"online"     db:"online"     quarry:"filter,facet,patch"`
	CreatedAt time.Time `json:"created_at" db:"created_at" quarry:"filter,sort"`
	Version   int64     `json:"version"    db:"version"`
}

// The audit trail's actions, which the schema's CHECK constraint holds the
// action column to.
const (
	ActionRegistered = "registered"
	ActionUpdated    = "updated"
)

// AuditEntry is one change to a device: what was done, by whom, and when.
type AuditEntry struct {
	ID       int64
	DeviceID string
	Action   string
	Actor    string
	At       time.Time
}

// Activity is one actor's changes to a tenant's devices: how many, and the
// latest.
type Activity struct {
	Actor      string
	Changes    int64
	LastChange time.Time
}

const (
	devicesTable    = "devices"
	tenantColumn    = "tenant_id"
	defaultPageSize = 25
	maxPageSize     = 100
)

// Define declares the devices resource with no database: tenant-scoped,
// stamped with its creation time, and counting each write in its version.
func Define() (*quarry.Definition[Device], error) {
	devices, err := quarry.Define[Device](devicesTable, quarry.TenantColumn(tenantColumn), quarry.PageSize(defaultPageSize, maxPageSize),
		quarry.CreatedAt("created_at"), quarry.VersionColumn("version"))
	if err != nil {
		err = fmt.Errorf("devices resource: %w", err)
		return nil, err
	}
	return devices, nil
}
