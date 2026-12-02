//go:build unit || integration || concurrency

package quarrytest

import (
	"github.com/ashtonian/pkg/quarry"
)

// The graph fixtures: devices → commands → logs, each tenant column typed K
// or absent, and tags paired with devices through device_tags.
type GraphDevice[K any] struct {
	ID       int    `json:"id"   db:"id"   quarry:"filter,sort"`
	TenantID K      `json:"-"    db:"tenant_id"`
	Name     string `json:"name" db:"name" quarry:"filter,sort,patch"`
}

type GraphCommand[K any] struct {
	ID       int    `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID K      `json:"-"         db:"tenant_id"`
	DeviceID int    `json:"device_id" db:"device_id" quarry:"filter"`
	Status   string `json:"status"    db:"status"    quarry:"filter"`
}

type GraphLog[K any] struct {
	ID        int    `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  K      `json:"-"          db:"tenant_id"`
	CommandID int    `json:"command_id" db:"command_id" quarry:"filter"`
	Level     string `json:"level"      db:"level"      quarry:"filter"`
}

type UntenantedDevice struct {
	ID   int    `json:"id"   db:"id"   quarry:"filter,sort"`
	Name string `json:"name" db:"name" quarry:"filter,sort,patch"`
}

type UntenantedCommand struct {
	ID       int    `json:"id"        db:"id"        quarry:"filter,sort"`
	DeviceID int    `json:"device_id" db:"device_id" quarry:"filter"`
	Status   string `json:"status"    db:"status"    quarry:"filter"`
}

type UntenantedTag struct {
	ID    int    `json:"id"    db:"id"    quarry:"filter,sort"`
	Label string `json:"label" db:"label" quarry:"filter"`
}

const DepthTwoFilter = `{"commands":{"$some":{"logs":{"$some":{"level":"error"}}}}}`

// Tenanted declares table, its tenant column tenant_id.
func Tenanted[T any](table string) *quarry.Definition[T] {
	tenanted := quarry.MustDefine[T](table, quarry.TenantColumn("tenant_id"))
	return tenanted
}

// Global declares table global: its rows belong to no tenant, and a
// scope's tenant binds where its relations reach tenant columns.
func Global[T any](table string) *quarry.Definition[T] {
	global := quarry.MustDefine[T](table, quarry.Global())
	return global
}

// TenantKeyCommand is a device's command in a tenant keyed by an integer.
type TenantKeyCommand struct {
	ID       int    `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID int    `json:"-"         db:"tenant_id"`
	DeviceID int    `json:"device_id" db:"device_id" quarry:"filter"`
	Status   string `json:"status"    db:"status"    quarry:"filter"`
}
