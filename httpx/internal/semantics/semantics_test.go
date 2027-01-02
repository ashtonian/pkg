//go:build unit

package semantics

import (
	"net/http"
	"slices"
	"testing"
)

func TestHasHeaderValueFold(t *testing.T) {
	h := http.Header{
		"Accept":   {"text/html"},
		"if-match": {`"a"`},
		"Range":    nil,
		"If-Range": {},
	}
	tests := []struct {
		name  string
		names []string
		want  bool
	}{
		{"a canonical key", []string{"Accept"}, true},
		{"another spelling", []string{"Range", "If-Match"}, true},
		{"keys without a value", []string{"Range", "If-Range"}, false},
		{"absent", []string{"Cookie"}, false},
		{"no names", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := HasHeaderValueFold(h, tt.names)
			if got != tt.want {
				t.Fatalf("HasHeaderValueFold(%q) = %v, want %v", tt.names, got, tt.want)
			}
		})
	}
}

func TestHeaderValuesFold(t *testing.T) {
	h := http.Header{
		"Accept":    {"text/html", "text/plain"},
		"x-tenant":  {"lower"},
		"X-Tenant":  {"canonical"},
		"X-TENANT":  {"upper", "again"},
		"x-lonely":  {"1"},
		"":          {"no name"},
		"Retry-Not": nil,
	}
	tests := []struct {
		name string
		want []string
	}{
		{"Accept", []string{"text/html", "text/plain"}},
		{"X-Tenant", []string{"upper", "again", "canonical", "lower"}},
		{"X-Lonely", []string{"1"}},
		{"Retry-Not", nil},
		{"Absent", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := HeaderValuesFold(h, tt.name)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("values %q, want %q", got, tt.want)
			}
			_ = append(got, "added")
			again := HeaderValuesFold(h, tt.name)
			if !slices.Equal(again, tt.want) {
				t.Fatalf("appending to the result changed the header: %q", again)
			}
		})
	}
}
