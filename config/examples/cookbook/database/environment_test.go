package main

import (
	"fmt"
	"os"
	"testing"

	"github.com/ashtonian/pkg/config/examples/cookbook/internal/runtest"
)

func TestMain(m *testing.M) {
	err := runtest.ClearEnv("APP")
	if err != nil {
		fmt.Fprintln(os.Stderr, "clearing the environment:", err)
		os.Exit(1)
	}
	m.Run()
}
