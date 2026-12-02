//go:build unit || integration

package quarrytest

import (
	"github.com/shopspring/decimal"

	"github.com/ashtonian/pkg/quarry/core"
)

type CivilTask struct {
	ID    string     `json:"id" db:"id" quarry:"filter,sort"`
	DueOn *core.Date `json:"due_on" db:"due_on" quarry:"filter,patch,sort"`
}

type LedgerLine struct {
	ID     string           `json:"id"     db:"id"     quarry:"filter,sort"`
	Amount decimal.Decimal  `json:"amount" db:"amount" quarry:"filter,patch,sort"`
	Fee    *decimal.Decimal `json:"fee"    db:"fee"    quarry:"filter,patch,sort"`
}

// NetworkEvent has a column of each value type with one canonical text.
type NetworkEvent struct {
	ID         string          `json:"id" db:"id" quarry:"filter,sort"`
	At         *core.LocalTime `json:"at" db:"at" quarry:"filter,patch,sort,facet"`
	Retention  *core.Interval  `json:"retention" db:"retention" quarry:"filter,patch"`
	ActorIP    *core.Inet      `json:"actor_ip" db:"actor_ip" quarry:"filter,patch"`
	Network    *core.CIDR      `json:"network" db:"network" quarry:"filter,patch"`
	Device     *core.MACAddr   `json:"device" db:"device" quarry:"filter,patch,facet"`
	AllowedIPs []core.Inet     `json:"allowed_ips" db:"allowed_ips" quarry:"filter,patch"`
	Spans      []core.Interval `json:"spans" db:"spans" quarry:"filter,patch"`
}
