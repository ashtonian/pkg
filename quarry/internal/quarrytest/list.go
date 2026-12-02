//go:build unit || integration

package quarrytest

import (
	"testing"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// A governed list: tenant A reads its own documents and tenant B's b1,
// granted. Each document's notes, labels and topics are rows of its own
// tenant; the fixture also holds rows of the other tenant hanging from
// them (A's note n3 and pairs on b1, B's pair on a2), which are no
// document's relations.

type GovDocument struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	Title    string `json:"title"     db:"title"     quarry:"filter"`
	// Topics is a pair table compared by key (the relation tag).
	Topics []string `json:"-" db:"-" quarry:"filter" relation_name:"topics" relation:"document_topics,document_id,topic_id,id,tenant_id" indexed:"true"`
}

type govNote struct {
	ID         string     `json:"id"          db:"id"          quarry:"filter,sort"`
	TenantID   string     `json:"tenant_id"   db:"tenant_id"`
	DocumentID string     `json:"document_id" db:"document_id" quarry:"filter"`
	Body       string     `json:"body"        db:"body"        quarry:"filter"`
	DeletedAt  *time.Time `json:"deleted_at"  db:"deleted_at"`
}

type govReaction struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	NoteID   string `json:"note_id"   db:"note_id"   quarry:"filter"`
	Kind     string `json:"kind"      db:"kind"      quarry:"filter"`
}

type GovLabel struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	Name     string `json:"name"      db:"name"      quarry:"filter"`
}

// GovernedDocuments binds the documents, with their relations, on p.
func GovernedDocuments(t *testing.T, p *quarry.Provider) *quarry.Resource[GovDocument] {
	t.Helper()
	documentsDef := quarry.MustDefine[GovDocument]("documents", quarry.TenantColumn("tenant_id"), quarry.ParserOptions(core.WithMaxCost(1<<10)))
	notes := quarry.MustDefine[govNote]("notes", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
	reactions := quarry.MustDefine[govReaction]("reactions", quarry.TenantColumn("tenant_id"))
	labels := quarry.MustDefine[GovLabel]("labels", quarry.TenantColumn("tenant_id"))
	model := quarry.MustModel(
		quarry.Related(notes, "reactions", quarry.HasMany(reactions, "note_id", quarry.Indexed(), quarry.OnDelete(quarry.Orphan))),
		quarry.Related(documentsDef, "notes", quarry.HasMany(notes, "document_id", quarry.Indexed(), quarry.Includable(), quarry.Facetable(), quarry.OnDelete(quarry.Orphan))),
		quarry.Related(documentsDef, "labels", quarry.ManyToMany(labels,
			quarry.Junction{Table: "document_labels", Source: []string{"document_id"}, Target: []string{"label_id"}, Tenant: "tenant_id"},
			quarry.Indexed(), quarry.Includable(), quarry.Facetable())),
	)
	bound := BindModel(t, model, p)
	documents := quarry.Of(bound, documentsDef)
	return documents
}

// govTable is one fixture table: its rows are the memory store's and,

func GovEq(field string, v any) *filter.PolicyConstraints {
	govEq := &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{{Field: field, Operator: filter.OpEq, Value: v}}}
	return govEq
}

// GovernanceA is tenant A's rows and B's b1, granted.
func GovernanceA() *filter.PolicyConstraints {
	policy := &filter.PolicyConstraints{Or: []*filter.PolicyConstraints{GovEq("tenant_id", "A"), GovEq("id", "b1")}}
	return policy
}
