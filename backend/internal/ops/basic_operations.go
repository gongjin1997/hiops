// Package ops implements basic operations, script library, job logs, and text checks.
package ops

import (
	"regexp"
)

var dictName = regexp.MustCompile(`^[一-龥a-zA-Z0-9_.-]{1,32}$`)
