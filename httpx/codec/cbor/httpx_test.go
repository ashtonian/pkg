package cbor_test

import (
	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/codec/cbor"
)

// The package itself does not import httpx: a program that uses only the codec
// would link an HTTP client with it.
var _ httpx.Codec = (*cbor.Codec)(nil)
