//go:build unit

package quarry_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
)

// repeatedItem is a row whose columns serve every single-value option.
type repeatedItem struct {
	ID       string `json:"id"        db:"id"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	OrgID    string `json:"org_id"    db:"org_id"`
	Name     string `json:"name"      db:"name"      quarry:"search"`
}

// repeatedOption is an option that sets one value, given twice: the
// options, and the refusal naming both.
type repeatedOption[O any] struct {
	// options are the functions that make first and second.
	options       []string
	first, second O
	want          string
}

// An option that sets one value is given once. Define refuses a second,
// equal or not, naming both: a second TenantColumn never moves a resource
// to another tenant's rows, and a second WriteLimits never lifts a bound
// the first set.
func TestDefine_RefusesAValueSetTwice(t *testing.T) {
	tests := []repeatedOption[quarry.ResourceOption]{
		{[]string{"PrimaryKey"}, quarry.PrimaryKey("id"), quarry.PrimaryKey("tenant_id", "id"), `PrimaryKey("id") and PrimaryKey("tenant_id", "id") both set the key`},
		{[]string{"UnverifiedKey"}, quarry.UnverifiedKey(), quarry.UnverifiedKey(), `UnverifiedKey() and UnverifiedKey() both set the key's verification`},
		{[]string{"TenantColumn"}, quarry.TenantColumn("tenant_id"), quarry.TenantColumn("org_id"), `TenantColumn("tenant_id") and TenantColumn("org_id") both set the tenant column`},
		{[]string{"TenantColumn"}, quarry.TenantColumn("tenant_id"), quarry.TenantColumn("tenant_id"), `TenantColumn("tenant_id") and TenantColumn("tenant_id") both set the tenant column`},
		{[]string{"Global"}, quarry.Global(), quarry.Global(), `Global() and Global() both set the global tenancy`},
		{[]string{"DeletedColumn"}, quarry.DeletedColumn("deleted_at"), quarry.DeletedColumn("archived_at"), `DeletedColumn("deleted_at") and DeletedColumn("archived_at") both set the deleted column`},
		{[]string{"PageSize"}, quarry.PageSize(10, 20), quarry.PageSize(10, 1000), `PageSize(10, 20) and PageSize(10, 1000) both set the page sizes`},
		{[]string{"EstimateThreshold"}, quarry.EstimateThreshold(0), quarry.EstimateThreshold(5), `EstimateThreshold(0) and EstimateThreshold(5) both set the estimate threshold`},
		{[]string{"EstimatedTotalsOnly"}, quarry.EstimatedTotalsOnly(), quarry.EstimatedTotalsOnly(), `EstimatedTotalsOnly() and EstimatedTotalsOnly() both set the totals a request may ask for`},
		{[]string{"TotalsUpTo"}, quarry.TotalsUpTo(100), quarry.TotalsUpTo(1000), `TotalsUpTo(100) and TotalsUpTo(1000) both set the bound of a total's count`},
		{[]string{"MaxExpandRows"}, quarry.MaxExpandRows(5), quarry.MaxExpandRows(500), `MaxExpandRows(5) and MaxExpandRows(500) both set the most rows a page expands`},
		{[]string{"SearchSubstring", "SearchLanguage"}, quarry.SearchSubstring(), quarry.SearchLanguage("english"), `SearchSubstring() and SearchLanguage("english") both set the search mode`},
		{[]string{"CreatedAt"}, quarry.CreatedAt("created_at"), quarry.CreatedAt("made_at"), `CreatedAt("created_at") and CreatedAt("made_at") both set the creation stamp's column`},
		{[]string{"UpdatedAt"}, quarry.UpdatedAt("updated_at"), quarry.UpdatedAt("changed_at"), `UpdatedAt("updated_at") and UpdatedAt("changed_at") both set the update stamp's column`},
		{[]string{"VersionColumn"}, quarry.VersionColumn("version"), quarry.VersionColumn("revision"), `VersionColumn("version") and VersionColumn("revision") both set the version column`},
		{[]string{"ClientKeys", "GeneratedKeys"}, quarry.ClientKeys(), quarry.GeneratedKeys(), `ClientKeys() and GeneratedKeys() both set the key source`},
		{[]string{"DatabaseKeys", "ClientOrGeneratedKeys"}, quarry.DatabaseKeys(), quarry.ClientOrGeneratedKeys(), `DatabaseKeys() and ClientOrGeneratedKeys() both set the key source`},
		{[]string{"WriteLimits"}, quarry.WriteLimits(quarry.Limits{MaxRows: 1}), quarry.WriteLimits(quarry.Limits{MaxPairs: 10}), `WriteLimits(Limits{MaxRows: 1, MaxParameters: 0, MaxPairs: 0}) and WriteLimits(Limits{MaxRows: 0, MaxParameters: 0, MaxPairs: 10}) both set the write limits`},
		{[]string{"Operations"}, quarry.Operations(quarry.OperationList), quarry.Operations(), `Operations("list") and Operations() both set the served operations`},
	}
	var covered []string
	for _, tt := range tests {
		covered = append(covered, tt.options...)
		t.Run(tt.want, func(t *testing.T) {
			_, err := quarry.Define[repeatedItem]("items", tt.first, tt.second)
			assert.EqualError(t, err, "quarry: items: "+tt.want+", which is declared once")
		})
	}

	// Each call of these adds to what the ones before it declared.
	additive := []string{
		"ReadColumns", "QueryOnlyColumns", "ColumnType", "ReadExpr", "ParserOptions", "AcceptParams", "CustomizeSchemas",
		"Unique", "LiveUnique", "Default", "GeneratedDefault", "DatabaseDefault",
	}
	assertEveryOption(t, "ResourceOption", covered, additive)
}

// A relation's option is given once, as a resource's is.
func TestNewModel_RefusesARelationOptionGivenTwice(t *testing.T) {
	tests := []repeatedOption[quarry.RelationOption]{
		{[]string{"References"}, quarry.References("id"), quarry.References("tenant_id"), `References("id") and References("tenant_id") both set the referenced columns`},
		{[]string{"PolicyScoped"}, quarry.PolicyScoped(), quarry.PolicyScoped(), `PolicyScoped() and PolicyScoped() both set whose scope holds the related rows`},
		{[]string{"Indexed"}, quarry.Indexed(), quarry.Indexed(), `Indexed() and Indexed() both set whether an index serves the relation`},
		{[]string{"Includable"}, quarry.Includable(), quarry.Includable(), `Includable() and Includable() both set whether a list includes the relation`},
		{[]string{"Facetable"}, quarry.Facetable(), quarry.Facetable(), `Facetable() and Facetable() both set whether a list facets the relation`},
		{[]string{"Expandable"}, quarry.Expandable(), quarry.Expandable(), `Expandable() and Expandable() both set whether a list expands the relation`},
		{[]string{"ExpandLimit"}, quarry.ExpandLimit(1), quarry.ExpandLimit(100), `ExpandLimit(1) and ExpandLimit(100) both set the expansion's limit`},
		{[]string{"Writable"}, quarry.Writable(), quarry.Writable(), `Writable() and Writable() both set whether a patch writes the memberships`},
		{[]string{"OnDelete"}, quarry.OnDelete(quarry.Restrict), quarry.OnDelete(quarry.Cascade), `OnDelete(Restrict) and OnDelete(Cascade) both set what a delete of the owner does`},
		{[]string{"Unenforced"}, quarry.Unenforced(), quarry.Unenforced(), `Unenforced() and Unenforced() both set whether the schema enforces the relation`},
		{[]string{"Describe"}, quarry.Describe("Items", "The items"), quarry.Describe("Things", ""), `Describe("Items", "The items") and Describe("Things", "") both set the label and description`},
	}
	owners := quarry.MustDefine[repeatedItem]("owners")
	items := quarry.MustDefine[repeatedItem]("items")
	var covered []string
	for _, tt := range tests {
		covered = append(covered, tt.options...)
		t.Run(tt.want, func(t *testing.T) {
			_, err := quarry.NewModel(quarry.Related(owners, "items", quarry.HasMany(items, "org_id", tt.first, tt.second)))
			assert.EqualError(t, err, `quarry: owners: relation "items": `+tt.want+", which is declared once")
		})
	}
	assertEveryOption(t, "RelationOption", covered, nil)
}

// assertEveryOption holds single and additive, between them, to the
// package's exported functions that return optionType, each in one of the
// two, so an option added to the package is in one or the other.
func assertEveryOption(t *testing.T, optionType string, single, additive []string) {
	t.Helper()
	names, err := filepath.Glob("*.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	var options []string
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !fn.Name.IsExported() || fn.Type.Results == nil {
				continue
			}
			result, named := fn.Type.Results.List[0].Type.(*ast.Ident)
			if named && result.Name == optionType {
				options = append(options, fn.Name.Name)
			}
		}
	}
	require.NotEmpty(t, options)
	covered := slices.Concat(single, additive)
	slices.Sort(covered)
	assert.ElementsMatch(t, options, slices.Compact(covered))
}
