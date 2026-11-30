//go:build unit || integration

package quarrytest

import (
	"time"

	"github.com/ashtonian/pkg/quarry"
)

type ExecItem struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string     `json:"tenant_id"  db:"tenant_id"`
	Name      string     `json:"name"       db:"name"       quarry:"filter,patch"`
	Version   int64      `json:"version"    db:"version"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
	Tags      []string   `json:"tags"       db:"-"          quarry:"filter,include,patch" relation:"exec_tags,item_id,tag_id,id,tenant_id" indexed:"true"`
}

// ExecItems is the contract's resource on p.
func ExecItems(p *quarry.Provider) *quarry.Resource[ExecItem] {
	execItems := quarry.MustNew[ExecItem](p, "exec_items", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
	return execItems
}
