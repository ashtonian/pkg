package config

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/config/internal/input"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// decodeOutcome is what one decoder made of a tree.
type decodeOutcome struct {
	value  string
	failed []string // keys
	unused []string // keys
}

func (o decodeOutcome) String() string {
	text := fmt.Sprintf("value %s, failed %v, unused %v", o.value, o.failed, o.unused)
	if len(o.failed) > 0 {
		text = fmt.Sprintf("failed %v", o.failed)
	}
	return text
}

// throughMapstructure also reports a panic, as a struct given for a map keyed
// by integers is one.
func throughMapstructure(t *testing.T, root *schema.Node, holder reflect.Type, tree map[string]any) (o decodeOutcome, panicked bool) {
	t.Helper()
	defer func() {
		r := recover()
		panicked = r != nil
	}()
	out := reflect.New(holder)
	md, err := input.Decode(schema.BuiltinDecodeHook(), root, tree, out.Interface())
	failures, ok := errors.AsType[*input.DecodeFailures](err)
	if ok {
		for _, f := range failures.Each {
			key := f.At.OrRoot()
			if !f.Exact {
				key += " inexact"
			}
			o.failed = append(o.failed, key)
		}
	}
	for _, name := range md.Unused {
		key := input.UnusedKey(root, tree, name)
		o.unused = append(o.unused, key.Key)
	}
	slices.Sort(o.failed)
	slices.Sort(o.unused)
	o.value = matrixShow(out.Elem().Field(0))
	return o, false
}

func throughPlan(holder reflect.Type, tree map[string]any) decodeOutcome {
	out := reflect.New(holder)
	var o decodeOutcome
	result := schema.PlanOf(holder).Decode(tree, out.Elem(), nil)
	for _, f := range result.Failures {
		key := f.At.OrRoot()
		if f.Inside {
			key += " inside"
		}
		o.failed = append(o.failed, key)
	}
	for _, at := range result.Unused {
		o.unused = append(o.unused, at.OrRoot())
	}
	slices.Sort(o.failed)
	slices.Sort(o.unused)
	o.value = matrixShow(out.Elem().Field(0))
	return o
}

// agree reports two outcomes that say the same. A key the decoder's name for
// it could not prove agrees with any key beneath what it proved.
func agree(was, now decodeOutcome) bool {
	if len(was.failed) > 0 || len(now.failed) > 0 {
		ok := slices.EqualFunc(was.failed, now.failed, func(a, b string) bool {
			proven, inexact := strings.CutSuffix(a, " inexact")
			b = strings.TrimSuffix(b, " inside")
			same := a == b || inexact && strings.HasPrefix(b, proven)
			return same
		})
		return ok
	}
	ok := was.value == now.value && slices.EqualFunc(was.unused, now.unused, func(a, b string) bool {
		same := strings.HasPrefix(b, a) // the decoder's name for it proved no more
		return same
	})
	return ok
}

// decoderDiffers is what the plan decodes otherwise than mapstructure, each
// for the better: source into target.
func decoderDiffers(target, source string) bool {
	switch source {
	case "{-:a}": // a field tagged config:"-" is no key
		ok := target == "section with squash"
		return ok
	case "twin": // a netip.Addr is set as it is, not by its exported fields
		ok := target == "section of addresses"
		return ok
	case "pointer to typed {a:1}": // refused as the map itself is
		ok := strings.HasSuffix(target, "url.URL") || strings.HasSuffix(target, "time.Location")
		return ok
	}
	return false
}

// Both decoders make the same of every source in every target, but for
// decoderDiffers. What a load makes of a value both accept is
// TestDecode_Matrix's.
func TestDecode_BothDecodersAgree(t *testing.T) {
	for _, target := range matrixTargets() {
		root, err := schema.Of(target.holder)
		require.NoError(t, err)
		for _, source := range matrixSources(t) {
			tree := func() map[string]any {
				walk := input.KeyWalk{Schema: root}
				keyed, err := walk.Source("test", target.holder, map[string]any{"value": source.value()})
				if err != nil {
					return nil // refused before a decode
				}
				return keyed
			}
			was, panicked := throughMapstructure(t, root, target.holder, tree())
			if panicked {
				continue
			}
			now := throughPlan(target.holder, tree())
			same := agree(was, now)
			assert.Equal(t, !decoderDiffers(target.name, source.name), same, "%s into %s\nmapstructure: %s\nplan:         %s", source.name, target.name, was, now)
		}
	}
}
