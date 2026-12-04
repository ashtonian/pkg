// Package two binds two row types (stencilprobe): one's, and another of a
// shape of its own, as each of an application's row types is.
package two

import (
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/stencilprobe"
)

type item struct {
	ID      string    `json:"id"      db:"id"`
	Name    string    `json:"name"    db:"name"`
	Count   int       `json:"count"   db:"count"`
	Updated time.Time `json:"updated" db:"updated"`
}

type order struct {
	ID     string  `json:"id"     db:"id"`
	ItemID string  `json:"item_id" db:"item_id"`
	Total  float64 `json:"total"  db:"total"`
	Open   bool    `json:"open"   db:"open"`
}

// Use binds the package's row types on p (stencilprobe.Use).
func Use(p *quarry.Provider) [][]any {
	held := [][]any{stencilprobe.Use[item](p, "items"), stencilprobe.Use[order](p, "orders")}
	return held
}
