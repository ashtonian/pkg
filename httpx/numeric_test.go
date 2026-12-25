//go:build unit

package httpx

import (
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Accepted numeric configuration and header values never wrap around: the
// largest backoff stays at its cap, and a delay too large for a Duration
// saturates instead of being ignored.
func TestBackoffBoundsSaturate(t *testing.T) {
	t.Run("largest duration cap", func(t *testing.T) {
		// Large durations lose precision as float64; return the exact
		// integer cap instead of a rounded or negative delay.
		for _, limit := range []time.Duration{math.MaxInt64, math.MaxInt64 - 512} {
			rt := must(NewRetryTransport(http.DefaultTransport, WithBackoff(time.Second, limit, math.MaxFloat64), WithJitter(0)))
			got := rt.exponential(2)
			if got != limit {
				t.Errorf("max wait %d: backoff = %d, want %d", limit, got, limit)
			}
		}
	})
	t.Run("huge finite multiplier", func(t *testing.T) {
		rt := must(NewRetryTransport(http.DefaultTransport, WithBackoff(time.Nanosecond, time.Second, math.MaxFloat64), WithJitter(0.1)))
		for attempt := 2; attempt <= 4; attempt++ {
			d := rt.exponential(attempt)
			if d <= 0 || d > time.Second {
				t.Errorf("attempt %d backoff = %s, want within (0, 1s]", attempt, d)
			}
		}
	})
	t.Run("Retry-After beyond int64", func(t *testing.T) {
		resp := &http.Response{Header: http.Header{"Retry-After": {"9223372036854775808"}}}
		d, retryAfterOK := retryAfter(resp)
		if !retryAfterOK || d != time.Duration(math.MaxInt64) {
			t.Errorf("retryAfter = (%s, %v), want the longest Duration", d, retryAfterOK)
		}
	})
	t.Run("jitter on the longest Retry-After", func(t *testing.T) {
		longest := time.Duration(math.MaxInt64)
		for _, asked := range []time.Duration{longest, longest - 1, longest / 2, longest/2 + 1} {
			for range 100 {
				d := addJitter(asked, 1)
				if d < asked {
					t.Fatalf("addJitter(%d) = %d, want no less than was asked", asked, d)
				}
			}
		}
	})
}

// The largest decode budget keeps every byte.
func TestDecodeAcceptsTheLargestBudget(t *testing.T) {
	resp := &http.Response{Body: io.NopCloser(strings.NewReader(`"payload"`))}
	var out string
	err := DecodeResponse(resp, JSON, &out, WithMaxResponseBytes(math.MaxInt64))
	if err != nil || out != "payload" {
		t.Errorf("DecodeResponse = (%q, %v)", out, err)
	}
}

func TestBufferPoolRejectsANegativeSize(t *testing.T) {
	_, err := NewBufferPool(-1)
	if !errors.Is(err, errInvalidConfig) {
		t.Errorf("NewBufferPool(-1) = %v, want an invalid configuration", err)
	}
}

func TestCircuitRejectsThresholdsThatOverflowItsCounters(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("an int on this architecture cannot exceed a uint32")
	}
	for name, option := range map[string]func(int) CircuitOption{
		"failures":  WithFailureThreshold,
		"successes": WithSuccessThreshold,
	} {
		t.Run(name, func(t *testing.T) {
			maxThreshold := uint64(math.MaxUint32)
			_, err := NewCircuitTransport(http.DefaultTransport, option(int(maxThreshold)))
			if err != nil {
				t.Fatalf("largest supported threshold: %v", err)
			}
			for _, n := range []uint64{maxThreshold + 1, maxThreshold + 2} {
				_, err = NewCircuitTransport(http.DefaultTransport, option(int(n)))
				if !errors.Is(err, errInvalidConfig) {
					t.Errorf("threshold %d: error = %v, want ErrInvalidConfig", n, err)
				}
			}
		})
	}
}

type itemPtr *named

// A defined pointer type decodes like the pointer it names.
func TestDecodeIntoDefinedPointer(t *testing.T) {
	got, err := decodeInto[itemPtr](JSON, []byte(`{"name":"ok"}`))
	if err != nil || got == nil || got.Name != "ok" {
		t.Fatalf("decodeInto[itemPtr] = (%v, %v)", got, err)
	}
}
