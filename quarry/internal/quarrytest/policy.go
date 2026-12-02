//go:build unit || integration

package quarrytest

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
)

// ServerFieldDocument has columns a request cannot filter by: a hidden
// owner, a visible field without the filter capability, and a filter field
// whose column differs from its name.
type ServerFieldDocument struct {
	ID       int    `json:"id"        db:"id"         quarry:"filter,sort"`
	OwnerID  int    `json:"-"         db:"owner_id"`
	Region   string `json:"region"    db:"region_code" enum:"eu,us"`
	Title    string `json:"title"     db:"title"      quarry:"filter,sort,facet"`
	FolderID int    `json:"folderId"  db:"folder_id"  quarry:"filter"`
}

func ServerFieldDocuments(t *testing.T, p *quarry.Provider) *quarry.Resource[ServerFieldDocument] {
	t.Helper()
	r, err := quarry.New[ServerFieldDocument](p, "documents")
	require.NoError(t, err)
	return r
}

func PolicyOn(constraints ...*filter.PolicyConstraint) quarry.Scope {
	policyOn := quarry.Scope{Policy: &filter.PolicyConstraints{Constraints: constraints}}
	return policyOn
}

// OwnerEUPolicy holds documents to owner 7's in the eu region, through a
// hidden column and a column without the filter capability.
func OwnerEUPolicy() quarry.Scope {
	ownerEUPolicy := PolicyOn(
		&filter.PolicyConstraint{Field: "owner_id", Operator: filter.OpEq, Value: 7},
		&filter.PolicyConstraint{Field: "region", Operator: filter.OpEq, Value: "eu"},
	)
	return ownerEUPolicy
}
