// Command quarrygen writes Go catalogs from saved Quarry schema documents.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/ashtonian/pkg/quarry/quarrygen"
)

func main() {
	file := flag.String("schema", "", "served schema or schema-list JSON file")
	dir := flag.String("dir", ".", "parent directory for the generated packages")
	rows := map[string]string{}
	flag.Func("row", "resource=import/path.Type (repeat for each SDK row)", func(s string) error {
		name, model, ok := strings.Cut(s, "=")
		if !ok || name == "" || rows[name] != "" {
			err := fmt.Errorf("expected a unique resource=import/path.Type, got %q", s)
			return err
		}
		rows[name] = model
		return nil
	})
	flag.Parse()
	data, err := os.ReadFile(*file)
	if err == nil {
		err = quarrygen.WriteSchema(*dir, data, rows)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
