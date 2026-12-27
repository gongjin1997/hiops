package wire

import (
	"regexp"
)

var CJKIdentifier = regexp.MustCompile("^[一-龥a-zA-Z0-9._-]*$")
