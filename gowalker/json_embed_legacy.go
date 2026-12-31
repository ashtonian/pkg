//go:build !goexperiment.jsonv2

package gowalker

import "reflect"

// The original encoding/json ignores the embed option.
func jsonEmbedRule(reflect.Type) (FieldRule, bool) {
	return FieldRule{}, false
}
