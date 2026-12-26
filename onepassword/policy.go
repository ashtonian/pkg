package onepassword

import (
	"fmt"
	"time"
)

// Policy bounds each call. Its struct tags give pkg/config and Kong the same
// keys, defaults and limits as DefaultPolicy and Validate.
type Policy struct {
	// ListTimeout bounds one List call, including the time op waits for the
	// user to unlock it.
	ListTimeout time.Duration `config:"list_timeout" default:"3m" validate:"gt=0" desc:"Deadline for listing a vault, including the wait for op to be unlocked"`
	// ItemTimeout bounds each Get batch and each Read.
	ItemTimeout time.Duration `config:"item_timeout" default:"30s" validate:"gt=0" desc:"Deadline for each batch of items and each secret reference"`
	// MaxItems bounds the items List accepts and Get selects.
	MaxItems int `config:"max_items" default:"10000" validate:"gt=0,lte=100000" desc:"Most items a vault may list or one call may select"`
	// MaxFields bounds each item's fields, files and sections, each array
	// on its own.
	MaxFields int `config:"max_fields" default:"1000" validate:"gt=0,lte=10000" desc:"Most fields, files or sections an item may have, each on its own"`
	// BatchSize is the number of item IDs Get sends op per call.
	BatchSize int `config:"batch_size" default:"32" validate:"gt=0,lte=128" desc:"Items requested from op at a time"`
	// MaxNativeBytes bounds each stream op writes, Get's batch input, a
	// Read reference, and the total of all Get batches' responses.
	MaxNativeBytes int `config:"max_native_bytes" default:"16777216" validate:"gt=0,lte=67108864" desc:"Most bytes op may write to a stream, one call's batches may return in total, or a request may take"`
}

// DefaultPolicy returns the defaults the struct tags give.
func DefaultPolicy() Policy {
	defaultPolicy := Policy{ListTimeout: 3 * time.Minute, ItemTimeout: 30 * time.Second, MaxItems: 10000, MaxFields: 1000, BatchSize: 32, MaxNativeBytes: 16 << 20}
	return defaultPolicy
}

// Validate refuses a bound that is not positive or is over its limit, naming
// the first such field.
func (p Policy) Validate() error {
	timeouts := []struct {
		field string
		value time.Duration
	}{
		{"ListTimeout", p.ListTimeout},
		{"ItemTimeout", p.ItemTimeout},
	}
	for _, timeout := range timeouts {
		if timeout.value <= 0 {
			err := fmt.Errorf("onepassword: Policy.%s must be positive, got %s", timeout.field, timeout.value)
			return err
		}
	}
	bounds := []struct {
		field       string
		value, most int
	}{
		{"MaxItems", p.MaxItems, 100000},
		{"MaxFields", p.MaxFields, 10000},
		{"BatchSize", p.BatchSize, 128},
		{"MaxNativeBytes", p.MaxNativeBytes, 64 << 20},
	}
	for _, bound := range bounds {
		if bound.value < 1 || bound.value > bound.most {
			err := fmt.Errorf("onepassword: Policy.%s must be between 1 and %d, got %d", bound.field, bound.most, bound.value)
			return err
		}
	}
	return nil
}
