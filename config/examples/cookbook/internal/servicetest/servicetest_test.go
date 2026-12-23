package servicetest

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// stopped ends a recordingTB's test the way FailNow and SkipNow end a real one.
type stopped struct{}

// recordingTB records how the fixture ended a test instead of ending it.
type recordingTB struct {
	testing.TB
	fatal, skip string
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.fatal = fmt.Sprintf(format, args...)
	panic(stopped{})
}

func (r *recordingTB) Skipf(format string, args ...any) {
	r.skip = fmt.Sprintf(format, args...)
	panic(stopped{})
}

// Without its variable a test skips, unless the servers are required: then it
// fails, naming the variable that is missing.
func TestVariable_Unset(t *testing.T) {
	tests := []struct {
		name     string
		require  string
		wantFail bool
	}{
		{"skips by default", "", false},
		{"skips unless the requirement is 1", "true", false},
		{"fails when required", "1", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const name = "COOKBOOK_TEST_SERVER"
			t.Setenv(name, "")
			t.Setenv(RequireEnv, tt.require)
			r := &recordingTB{TB: t}
			func() {
				defer func() {
					p := recover()
					if p != nil {
						_, ok := p.(stopped)
						if !ok {
							panic(p)
						}
					}
				}()
				Variable(r, name)
			}()
			if tt.wantFail {
				assert.Contains(t, r.fatal, name)
				assert.Empty(t, r.skip)
			} else {
				assert.Contains(t, r.skip, name)
				assert.Empty(t, r.fatal)
			}
		})
	}
}
