// Command report runs the large-fixture local-modification cache report and
// exits non-zero if any equivalence/cache invariant fails.
//
// Usage:
//
//	go run ./cmd/report [-components 800] [-seed 4242]
package main

import (
	"flag"
	"fmt"
	"os"

	"example.com/service-pilot/s10/internal/report"
)

func main() {
	n := flag.Int("components", 800, "number of independent synthetic store-set components")
	seed := flag.Int64("seed", 4242, "deterministic seed for the replacement compatibility table")
	flag.Parse()

	if _, err := report.Run(os.Stdout, *n, *seed); err != nil {
		fmt.Fprintf(os.Stderr, "\nreport verification FAILED: %v\n", err)
		os.Exit(1)
	}
}
