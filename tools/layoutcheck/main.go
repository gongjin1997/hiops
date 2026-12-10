// Command layoutcheck enforces the directory rules in docs/开发指南.md
// section 5 against the baseline in tools/layout.baseline.
package main

import (
	"os"

	"hiops/tools/layoutcheck/layout"
)

func main() {
	os.Exit(layout.Run(os.Args[1:], os.Stdout, os.Stderr))
}
