// Command generate writes the example's query catalogs from the definitions
// the server binds (catalogmodel.Define).
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/ashtonian/pkg/quarry/examples/server/internal/catalogmodel"
	"github.com/ashtonian/pkg/quarry/quarrygen"
)

func main() {
	dir := flag.String("dir", "internal/catalog", "parent directory for catalogs")
	flag.Parse()
	err := generate(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generate(dir string) error {
	defs, err := catalogmodel.Define()
	if err != nil {
		return err
	}
	err = quarrygen.Write(dir, defs.Products, defs.Suppliers)
	return err
}
