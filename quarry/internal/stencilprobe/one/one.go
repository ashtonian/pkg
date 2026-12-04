// Package one binds one row type (stencilprobe).
package one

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

// Use binds the package's row type on p (stencilprobe.Use).
func Use(p *quarry.Provider) [][]any {
	held := [][]any{stencilprobe.Use[item](p, "items")}
	return held
}
