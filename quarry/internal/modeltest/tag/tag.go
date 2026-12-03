// Package tag declares tags for the model tests. Tags relate to devices,
// which package device declares, and neither package imports the other:
// the model that relates them names both.
package tag

import "github.com/ashtonian/pkg/quarry"

// Tag is a row of tags.
type Tag struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	Label    string `json:"label"     db:"label"     quarry:"filter,sort"`
}

// Define declares tags.
func Define() *quarry.Definition[Tag] {
	def := quarry.MustDefine[Tag]("tags", quarry.TenantColumn("tenant_id"))
	return def
}
