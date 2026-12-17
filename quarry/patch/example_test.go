//go:build unit

package patch_test

import (
	"fmt"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// Example is the README Quick Start: a generated schema validates a JSON
// Patch and a merge patch, and each compiles to one SET clause.
func Example() {
	type Device struct {
		Name   string         `json:"name"   db:"name"   quarry:"patch"`
		Tags   []string       `json:"tags"   db:"tags"   quarry:"patch"`
		Labels map[string]any `json:"labels" db:"labels" quarry:"patch"`
	}
	schema, err := patch.GeneratePatchSchema[Device](core.NewSchemaGenerator())
	if err != nil {
		panic(err)
	}

	ops, err := patch.NewParser(schema, nil).Parse([]byte(
		`[{"op":"replace","path":"/name","value":"lobby"},{"op":"array_append","path":"/tags","value":"hvac"}]`))
	if err != nil {
		panic(err)
	}
	set, err := patch.BuildPatchSQL(ops, filter.PostgresDialect{})
	if err != nil {
		panic(err)
	}
	fmt.Println(set.SetClause)

	// Object values merge into the stored document; null deletes a key.
	merge, err := patch.ParseMergePatch([]byte(`{"labels":{"floor":2,"legacy":null}}`), schema, nil)
	if err != nil {
		panic(err)
	}
	set, err = patch.BuildPatchSQL(merge, filter.SQLiteDialect{})
	if err != nil {
		panic(err)
	}
	fmt.Println(set.SetClause, set.Args)
	// Output:
	// "name" = $1, "tags" = array_append(COALESCE("tags", '{}'), $2)
	// "labels" = parse_canonical(json_patch(COALESCE("labels", '{}'), ?1), 'document') [{"floor":2,"legacy":null}]
}

func ExampleParser_Parse() {
	schema, err := patch.NewPatchSchema("devices", map[string]*patch.PathSchema{
		"/name":   {AllowedOps: []patch.PatchOp{patch.PatchOpReplace}, DataType: core.FieldTypeString, SQLColumn: "name"},
		"/status": {AllowedOps: []patch.PatchOp{patch.PatchOpReplace}, DataType: core.FieldTypeString, SQLColumn: "status"},
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	p := patch.NewParser(schema, nil)
	parsed, err := p.Parse([]byte(`[{"op":"replace","path":"/name","value":"updated"}]`))
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	fmt.Println("operations:", len(parsed.Operations))
	fmt.Println("affected:", parsed.AffectedPaths)
	// Output:
	// operations: 1
	// affected: [/name]
}

func ExampleBuildPatchSQL() {
	schema, err := patch.NewPatchSchema("devices", map[string]*patch.PathSchema{
		"/name":   {AllowedOps: []patch.PatchOp{patch.PatchOpReplace}, DataType: core.FieldTypeString, SQLColumn: "name"},
		"/status": {AllowedOps: []patch.PatchOp{patch.PatchOpReplace}, DataType: core.FieldTypeString, SQLColumn: "status"},
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	parsed, err := patch.ParseMergePatch([]byte(`{"name":"new","status":"active"}`), schema, nil)
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	result, err := patch.BuildPatchSQL(parsed, filter.PostgresDialect{})
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	fmt.Println("SET:", result.SetClause)
	fmt.Println("args:", result.Args)
	// Output:
	// SET: "name" = $1, "status" = $2
	// args: [new active]
}

func ExampleGeneratePatchSchema() {
	type Device struct {
		ID     string `json:"id"     quarry:"filter"`
		Name   string `json:"name"   quarry:"patch" patch_ops:"replace" db:"device_name"`
		Status string `json:"status" quarry:"patch" patch_ops:"replace" enum:"active,offline"`
	}

	gen := core.NewSchemaGenerator()
	schema, err := patch.GeneratePatchSchema[Device](gen)
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	name, hasName := schema.Path("/name")
	_, hasStatus := schema.Path("/status")
	_, hasID := schema.Path("/id")
	fmt.Println("has /name:", hasName)
	fmt.Println("name column:", name.SQLColumn)
	fmt.Println("has /status:", hasStatus)
	fmt.Println("has /id:", hasID)
	// Output:
	// has /name: true
	// name column: device_name
	// has /status: true
	// has /id: false
}

// ExampleApplyPolicy holds patches to a policy, and to a request's
// validator that closes over who is asking.
func ExampleApplyPolicy() {
	schema, err := patch.NewPatchSchema("devices", map[string]*patch.PathSchema{
		"/status":    {AllowedOps: []patch.PatchOp{patch.PatchOpReplace}, DataType: core.FieldTypeString, SQLColumn: "status"},
		"/tenant_id": {AllowedOps: []patch.PatchOp{patch.PatchOpReplace}, DataType: core.FieldTypeString, SQLColumn: "tenant_id"},
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	parser := patch.NewParser(schema, nil)
	parsed, err := parser.Parse([]byte(`[{"op":"replace","path":"/status","value":"active"}]`))
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	pc, err := patch.NewPatchPolicyConstraints(
		patch.ForbidPaths("/tenant_id", "/internal/**"),
		patch.ConstrainValues("/status", patch.ValueConstraint{AllowedValues: []any{"active", "inactive"}}),
	)
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	err = patch.ApplyPolicy(parsed, pc)
	fmt.Println("allowed:", err == nil)

	forbidden, err := parser.Parse([]byte(`[{"op":"replace","path":"/tenant_id","value":"hack"}]`))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	err = patch.ApplyPolicy(forbidden, pc)
	fmt.Println("forbidden:", strings.Contains(err.Error(), "forbidden"))

	role := "viewer" // the application's own identity of the caller
	readOnly := func(op *patch.PatchOperation) error {
		if role == "viewer" {
			err := fmt.Errorf("a viewer cannot write %s", op.Path)
			return err
		}
		return nil
	}
	err = patch.ApplyPolicy(parsed, pc, readOnly)
	fmt.Println("viewer:", err)
	// Output:
	// allowed: true
	// forbidden: true
	// viewer: [E2077] policy validator failed for path '/status' at index 0: a viewer cannot write /status
}
