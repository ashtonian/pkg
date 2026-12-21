//go:build unit

package main

import (
	"net/http"
	"testing"
)

func TestIfNoneMatch(t *testing.T) {
	const etag = `W/"user-1-2"`
	for _, tt := range []struct {
		name   string
		fields []string
		want   bool
	}{
		{name: "absent", fields: nil, want: false},
		{name: "same weak tag", fields: []string{`W/"user-1-2"`}, want: true},
		{name: "strong form of the weak tag", fields: []string{`"user-1-2"`}, want: true},
		{name: "listed after another tag", fields: []string{`"user-1-1", W/"user-1-2"`}, want: true},
		{name: "in a second field", fields: []string{`"user-1-1"`, `"user-1-2"`}, want: true},
		{name: "wildcard", fields: []string{`*`}, want: true},
		{name: "older version", fields: []string{`W/"user-1-1"`}, want: false},
		{name: "comma inside another tag", fields: []string{`"a,W/", "b"`}, want: false},
		{name: "unquoted", fields: []string{`user-1-2`}, want: false},
		{name: "unterminated", fields: []string{`"user-1-2`}, want: false},
		{name: "bare weak prefix", fields: []string{`W/`}, want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			header := http.Header{}
			for _, field := range tt.fields {
				header.Add("If-None-Match", field)
			}
			got := ifNoneMatch(header, etag)
			if got != tt.want {
				t.Fatalf("ifNoneMatch(%q) = %t, want %t", tt.fields, got, tt.want)
			}
		})
	}
}
