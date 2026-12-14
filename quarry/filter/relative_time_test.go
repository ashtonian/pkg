//go:build unit

package filter

import (
	"testing"
	"time"
)

func TestResolveRelativeTime(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		in      string
		want    time.Time
		isToken bool
		wantErr bool
	}{
		{in: "now", want: now, isToken: true},
		{in: "now-1h", want: now.Add(-time.Hour), isToken: true},
		{in: "now-24h", want: now.Add(-24 * time.Hour), isToken: true},
		{in: "now-7d", want: now.Add(-7 * 24 * time.Hour), isToken: true},
		{in: "now+5m", want: now.Add(5 * time.Minute), isToken: true},
		{in: "now-1M", want: now.Add(-30 * 24 * time.Hour), isToken: true},
		// Offsets beyond time.Duration's ±292 years are token-shaped but
		// unresolvable — an error, never a wrapped date or a literal.
		{in: "now+10000000000s", isToken: true, wantErr: true},
		{in: "now-99999999999999999999s", isToken: true, wantErr: true},
		{in: "", isToken: false},
		{in: "yesterday", isToken: false},
		{in: "now-", isToken: false},
		{in: "now-1", isToken: false},
		{in: "now-7q", isToken: false},
		{in: "2026-01-01T00:00:00Z", isToken: false},
	}
	for _, c := range cases {
		t.Run(c.in, func(t *testing.T) {
			got, isToken, err := resolveRelativeTime(c.in, now)
			if isToken != c.isToken {
				t.Fatalf("isToken = %v, want %v", isToken, c.isToken)
			}
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, c.wantErr)
			}
			if c.isToken && !c.wantErr && !got.Equal(c.want) {
				t.Errorf("resolved %v, want %v", got, c.want)
			}
		})
	}
}
