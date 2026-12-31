//go:build unit

package onepassword

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Policy states its keys, defaults and limits in struct tags, for pkg/config
// and Kong, and DefaultPolicy and Validate state the defaults and limits
// again.
func TestPolicyTagsMatchDefaultPolicyAndValidate(t *testing.T) {
	defaults := reflect.ValueOf(DefaultPolicy())
	require.NoError(t, DefaultPolicy().Validate())
	for i := range defaults.NumField() {
		field := defaults.Type().Field(i)
		t.Run(field.Name, func(t *testing.T) {
			require.NotEmpty(t, field.Tag.Get("config"))
			require.Equal(t, tagNumber(t, field, field.Tag.Get("default")), defaults.Field(i).Int(), "DefaultPolicy")
			validateWith := func(value int64) error {
				policy := DefaultPolicy()
				reflect.ValueOf(&policy).Elem().Field(i).SetInt(value)
				err := policy.Validate()
				return err
			}
			for rule := range strings.SplitSeq(field.Tag.Get("validate"), ",") {
				name, param, _ := strings.Cut(rule, "=")
				limit := tagNumber(t, field, param)
				switch name {
				case "gt":
					require.ErrorContains(t, validateWith(limit), "Policy."+field.Name+" must be ")
					require.NoError(t, validateWith(limit+1))
				case "lte":
					require.NoError(t, validateWith(limit))
					require.ErrorContains(t, validateWith(limit+1), "Policy."+field.Name+" must be ")
				default:
					t.Fatalf("no check for the validate rule %q", rule)
				}
			}
		})
	}
}

// tagNumber is the number text stands for in a tag of field.
func tagNumber(t *testing.T, field reflect.StructField, text string) int64 {
	t.Helper()
	durationType := reflect.TypeFor[time.Duration]()
	if field.Type == durationType && text != "0" {
		duration, err := time.ParseDuration(text)
		require.NoError(t, err)
		nanoseconds := duration.Nanoseconds()
		return nanoseconds
	}
	number, err := strconv.ParseInt(text, 10, 64)
	require.NoError(t, err)
	return number
}
