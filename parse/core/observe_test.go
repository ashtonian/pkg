//go:build unit

package core

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDescribeStage_DescribesEachParameterByItsType(t *testing.T) {
	secret := struct {
		Token string `default:"s3cr3t"`
	}{Token: "s3cr3t"}
	name := "t1"
	for _, tc := range []struct {
		name string
		arg  any
		want string
	}{
		{"a value", "t1", "string"},
		{"a slice", []string{"a"}, "[]string"},
		{"a pointer", &name, "*string"},
		{"nil", nil, "nil"},
		// The driver binds a nil pointer as NULL, as it does nil.
		{"a nil pointer", (*string)(nil), "nil"},
		{"a struct, without its tags", secret, "struct { Token string }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := DescribeStage(StagePage, "", []any{tc.arg})
			assert.Equal(t, []string{tc.want}, d.Params)
		})
	}
	assert.Nil(t, DescribeStage(StageBegin, "", nil).Params, "a stage that binds nothing")
	assert.Equal(t, "include tags", DescribeStage(StageInclude, "tags", nil).Statement())
}
