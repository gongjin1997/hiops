package main

import (
	"os"

	"hiops/tools/forbiddenterms/checker"
)

func main() {
	os.Exit(checker.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
