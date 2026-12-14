// Package reqbody reads a request body to its limit: the one bound quarry's
// body parsers and quarryhttp's codec bodies are held to.
package reqbody

import (
	"errors"
	"io"
	"math"
)

// ErrTooLarge is a body longer than the limit it was read to.
var ErrTooLarge = errors.New("request body exceeds its limit")

// Read reads body to its end when it holds at most limit bytes, which is
// positive. A longer body is ErrTooLarge, read one byte past limit and no
// further, so telling it apart costs no more than the limit. A read that
// fails returns its error.
func Read(body io.Reader, limit int) ([]byte, error) {
	// An unlimited body's limit is math.MaxInt: held one below it, the
	// byte past the limit does not overflow.
	bound := int64(min(limit, math.MaxInt-1)) + 1
	data, err := io.ReadAll(io.LimitReader(body, bound))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, ErrTooLarge
	}
	return data, nil
}
