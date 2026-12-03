//go:build unit

package quarrymem

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// A governed list pre-selects rows before it resolves relations, reading
// each relation predicate as Unknown: Kleene's connectives keep a True or
// False decided then, but IS NOT TRUE of an Unknown is True and of a True
// False, so one over a relation must stay unknown until it resolves.
func TestUnresolved_KeepsOnlyWhatResolvingCannotChange(t *testing.T) {
	relation := &filter.FieldSchema{ExternalName: "commands", Relation: &core.RelationSchema{}}
	status := &filter.FieldSchema{ExternalName: "status", DataType: core.FieldTypeString}
	related := &filter.FilterNode{Field: relation, Op: filter.OpSome}
	compared := &filter.FilterNode{Field: status, Op: filter.OpEq, Value: "done"}
	unknown := &filter.FilterNode{Op: filter.OpUnknown}
	for _, tc := range []struct {
		name string
		in   *filter.FilterNode
		want *filter.FilterNode
	}{
		{"a relation predicate", related, unknown},
		{"a comparison", compared, compared},
		{"IS NOT TRUE of a comparison", isNotTrue(compared), isNotTrue(compared)},
		{"IS NOT TRUE of a relation predicate", isNotTrue(related), unknown},
		{"IS NOT TRUE of a relation predicate below another connective", isNotTrue(and(compared, related)), unknown},
		{"a Kleene connective over a relation predicate", and(compared, related), and(compared, unknown)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, unresolved(tc.in))
		})
	}
}

func isNotTrue(n *filter.FilterNode) *filter.FilterNode {
	notTrue := &filter.FilterNode{Op: filter.OpIsNotTrue, Children: []*filter.FilterNode{n}}
	return notTrue
}

func and(children ...*filter.FilterNode) *filter.FilterNode {
	conjunction := &filter.FilterNode{Op: filter.OpAnd, Children: children}
	return conjunction
}
