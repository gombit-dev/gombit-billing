// Command atlas prints the SQL that creates Billing's tables from the GORM models,
// the way Gombit's migration commands read them. It is a module of its own so that
// its dependencies stay out of the library.
package main

import (
	"fmt"
	"os"

	"ariga.io/atlas-provider-gorm/gormschema"

	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: atlas sqlite|postgres|mysql")
		os.Exit(2)
	}
	sql, err := gormschema.New(os.Args[1]).Load(gormstore.Models()...)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Print(sql)
}
