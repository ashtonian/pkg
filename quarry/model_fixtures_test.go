//go:build unit || concurrency

package quarry_test

import "github.com/ashtonian/pkg/quarry"

// The tickets and parts a model relates, for the model's unit tests and its
// concurrent one.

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

func modelTickets(opts ...quarry.ResourceOption) *quarry.Definition[modelTicket] {
	all := append([]quarry.ResourceOption{quarry.TenantColumn("tenant_id")}, opts...)
	def := quarry.MustDefine[modelTicket]("model_tickets", all...)
	return def
}

func modelParts(table string) *quarry.Definition[modelPart] {
	def := quarry.MustDefine[modelPart](table, quarry.TenantColumn("tenant_id"))
	return def
}
