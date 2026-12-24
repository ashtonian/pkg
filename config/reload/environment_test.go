package reload

import (
	"fmt"
	"os"
	"testing"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

func TestMain(m *testing.M) {
	err := configtest.ClearEnv("APP")
	if err != nil {
		fmt.Fprintln(os.Stderr, "clearing the environment:", err)
		os.Exit(1)
	}
	m.Run()
}
