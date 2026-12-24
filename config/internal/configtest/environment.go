package configtest

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
)

// Environment is a set of variables a test changes between loads.
type Environment struct {
	mu   sync.Mutex
	vars []string
}

// NewEnvironment returns an environment holding vars, each KEY=value.
func NewEnvironment(vars ...string) *Environment {
	e := &Environment{vars: vars}
	return e
}

// Set replaces the variables, each "NAME=value".
func (e *Environment) Set(vars ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.vars = vars
}

// Environ is the variables, as os.Environ lists the process's.
func (e *Environment) Environ() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	vars := slices.Clone(e.vars)
	return vars
}

// ReadEntries is a read function that always returns entries.
func ReadEntries(entries map[string]any) func(context.Context) (map[string]any, error) {
	read := func(context.Context) (map[string]any, error) { return entries, nil }
	return read
}

// ClearEnv unsets every variable of the process's under prefix, for the
// TestMain of a package whose tests load the process's own environment. A
// machine or an image may set some, as .NET's images set APP_UID, and each
// is one no key reads, which fails a load.
func ClearEnv(prefix string) error {
	for _, variable := range os.Environ() {
		name, _, _ := strings.Cut(variable, "=")
		if !strings.HasPrefix(name, prefix+"_") {
			continue
		}
		err := os.Unsetenv(name)
		if err != nil {
			return err
		}
	}
	return nil
}
