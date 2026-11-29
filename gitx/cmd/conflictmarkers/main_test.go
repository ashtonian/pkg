package main

import "testing"

func TestScope(t *testing.T) {
	read := scope([]string{"records/", "vendor/"}, []string{".md"})
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"docs/guide.md", true},
		{"scripts/run.sh", true},
		{"records/LEDGER.md", true},
		{"records/run-1/README.md", true},
		{"records/run-1/sut.log", false},
		{"vendor/x/y.go", false},
		{"records.md", true}, // not under the prefix
	} {
		got := read(tc.path)
		if got != tc.want {
			t.Errorf("read(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
	fn := scope(nil, nil)
	if !fn("anything") {
		t.Error("with nothing skipped, a path is not read")
	}
	f := scope([]string{"records/"}, nil)
	if f("records/a.md") {
		t.Error("with nothing kept, a file under a skipped prefix is read")
	}
}
