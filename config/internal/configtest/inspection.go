package configtest

import "sync/atomic"

// CountedText is text that counts its decodes in [CountedTextDecodes].
type CountedText string

// CountedTextDecodes is how many times the process decoded a [CountedText].
var CountedTextDecodes atomic.Int32 //nolint:gochecknoglobals // an UnmarshalText on a config's field can reach nothing else

func (v *CountedText) UnmarshalText(in []byte) error {
	CountedTextDecodes.Add(1)
	*v = CountedText(in)
	return nil
}
