// Command unusedcode fails when the repository keeps Go code that none of its
// programs uses. See docs/开发指南.md「不留没用的东西」.
package main

import (
	"os"

	"hiops/tools/unusedcode/unused"
)

func main() {
	os.Exit(unused.Run(os.Stdout, os.Stderr))
}
