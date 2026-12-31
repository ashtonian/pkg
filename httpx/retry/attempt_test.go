//go:build unit

package retry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

type attemptEvent struct {
	attempt  int
	status   int // 0 without a response
	duration time.Duration
	err      error
}

// attemptLog keeps the attempts and how many retries were reported before each.
type attemptLog struct {
	noopHook
	attempts []attemptEvent
	retries  []int
}

func (l *attemptLog) OnAttempt(_ *http.Request, attempt int, resp *http.Response, duration time.Duration, err error) {
	event := attemptEvent{attempt: attempt, duration: duration, err: err}
	if resp != nil {
		event.status = resp.StatusCode
	}
	l.attempts = append(l.attempts, event)
}

func (l *attemptLog) OnRetry(*http.Request, int, Cause, error) {
	l.retries = append(l.retries, len(l.attempts))
}

func TestHookReceivesEachAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reset := errors.New("reset by a test")
		var sent int
		origin := httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
			sent++
			time.Sleep(time.Duration(sent) * time.Second)
			switch sent {
			case 1:
				resp := httpxtest.Reply(http.StatusServiceUnavailable, "")
				return resp, nil
			case 2:
				return nil, reset
			}
			resp := httpxtest.Reply(http.StatusOK, "ok")
			return resp, nil
		})
		log := &attemptLog{}
		retryAny := WithRetryIf(func(resp *http.Response, err error) bool {
			again := err != nil || resp.StatusCode == http.StatusServiceUnavailable
			return again
		})
		rt := httpxtest.Must(New(origin, WithHook(log), retryAny, WithBackoff(time.Minute, time.Minute, 1), WithMaxAttempts(3)))
		status, _, _ := httpxtest.Get(t, rt, httpxtest.ItemsURL)
		if status != http.StatusOK {
			t.Fatalf("status %d", status)
		}
		want := []attemptEvent{
			{1, http.StatusServiceUnavailable, time.Second, nil},
			{2, 0, 2 * time.Second, reset},
			{3, http.StatusOK, 3 * time.Second, nil},
		}
		if len(log.attempts) != len(want) {
			t.Fatalf("attempts %v, want %v", log.attempts, want)
		}
		for i, event := range log.attempts {
			if event != want[i] {
				t.Errorf("attempt %v, want %v: the backoff is no part of an attempt", event, want[i])
			}
		}
		if len(log.retries) != 2 || log.retries[0] != 1 || log.retries[1] != 2 {
			t.Errorf("retries were reported after %v attempts, want 1 and 2", log.retries)
		}
	})
}

func TestIsRetryable(t *testing.T) {
	tests := []struct {
		name   string
		status int // 0 for no response
		err    error
		want   bool
	}{
		{"neither", 0, nil, false},
		{"a success", http.StatusOK, nil, false},
		{"too many requests", http.StatusTooManyRequests, nil, true},
		{"unavailable", http.StatusServiceUnavailable, nil, true},
		{"an internal error", http.StatusInternalServerError, nil, false},
		{"a reset", 0, syscall.ECONNRESET, true},
		{"an EOF", 0, io.EOF, true},
		{"a timeout", 0, context.DeadlineExceeded, true},
		{"a cancellation", 0, context.Canceled, false},
		{"another error", 0, errors.New("unknown"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var resp *http.Response
			if tt.status != 0 {
				resp = &http.Response{StatusCode: tt.status}
			}
			got := IsRetryable(resp, tt.err)
			if got != tt.want {
				t.Errorf("IsRetryable = %v, want %v", got, tt.want)
			}
		})
	}
}
