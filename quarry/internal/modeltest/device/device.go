// Package device declares devices for the model tests. Devices relate to
// tags, which package tag declares, and neither package imports the other:
// the model that relates them names both.
package device

import "github.com/ashtonian/pkg/quarry"

// Device is a row of devices.
type Device struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	Name     string `json:"name"      db:"name"      quarry:"filter,sort"`
}

// Define declares devices.
func Define() *quarry.Definition[Device] {
	def := quarry.MustDefine[Device]("devices", quarry.TenantColumn("tenant_id"))
	return def
}
