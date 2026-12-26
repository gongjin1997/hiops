package environment

import (
	"strings"
	"unicode/utf8"
)

func ValidPageEnvironment(id string) bool {
	return id != "" && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}
