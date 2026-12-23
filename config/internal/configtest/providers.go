package configtest

import "errors"

// MapSource is a provider over a fixed tree, keyed however the test needs.
type MapSource map[string]any

func (m MapSource) Read() (map[string]any, error) { return m, nil }

func (MapSource) ReadBytes() ([]byte, error) {
	err := errors.New("MapSource: use Read")
	return nil, err
}

// RawBytes is a byte-returning provider, the shape of a file or HTTP source.
type RawBytes []byte

func (b RawBytes) ReadBytes() ([]byte, error) { return b, nil }

func (RawBytes) Read() (map[string]any, error) {
	err := errors.New("RawBytes needs a parser")
	return nil, err
}
