package onepassword

import (
	"errors"
	"time"
)

// Policy bounds each call. Its struct tags give pkg/config and Kong the same
// keys, defaults and limits as DefaultPolicy and Validate.
type Policy struct {
	// ListTimeout bounds one List call, including the time op waits for the
	// user to unlock it.
	ListTimeout time.Duration `config:"list_timeout" default:"3m" validate:"gt=0" desc:"Complete metadata observation and native unlock allowance"`
	// ItemTimeout bounds each Get batch and each Read.
	ItemTimeout time.Duration `config:"item_timeout" default:"30s" validate:"gt=0" desc:"Selected item batch or native reference observation deadline"`
	// MaxItems bounds the items List accepts and Get selects.
	MaxItems int `config:"max_items" default:"10000" validate:"gt=0,lte=100000" desc:"Complete vault metadata and selected item bound"`
	// MaxFields bounds each item's fields, files and sections, each array
	// on its own.
	MaxFields int `config:"max_fields" default:"1000" validate:"gt=0,lte=10000" desc:"Complete native fields per item bound"`
	// BatchSize is the number of item IDs Get sends op per call.
	BatchSize int `config:"batch_size" default:"32" validate:"gt=0,lte=128" desc:"Selected item IDs per native batch"`
	// MaxNativeBytes bounds each stream op writes, Get's batch input, a
	// Read reference, and the total of all Get batches' responses.
	MaxNativeBytes int `config:"max_native_bytes" default:"16777216" validate:"gt=0,lte=67108864" desc:"Native input/reference, each captured stream and aggregate selected-item response byte bound"`
}

// DefaultPolicy supplies the shared configuration schema defaults.
func DefaultPolicy() Policy {
	defaultPolicy := Policy{ListTimeout: 3 * time.Minute, ItemTimeout: 30 * time.Second, MaxItems: 10000, MaxFields: 1000, BatchSize: 32, MaxNativeBytes: 16 << 20}
	return defaultPolicy
}

// Validate rejects unbounded native deadlines, coverage, batches and byte limits.
func (p Policy) Validate() error {
	if p.ListTimeout <= 0 || p.ItemTimeout <= 0 || p.MaxItems < 1 || p.MaxItems > 100000 || p.MaxFields < 1 || p.MaxFields > 10000 || p.BatchSize < 1 || p.BatchSize > 128 || p.MaxNativeBytes < 1 || p.MaxNativeBytes > 64<<20 {
		err := errors.New("native observations require positive bounded deadlines, coverage, batches and bytes")
		return err
	}
	return nil
}
