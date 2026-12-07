package iacprovider

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// NextTemplateVersion follows the published three-part version with components from 0 to 99.
func NextTemplateVersion(current string) (string, error) {
	if current == "" {
		return "v1.0.0", nil
	}
	parts := strings.Split(strings.TrimPrefix(strings.ToLower(current), "v"), ".")
	if len(parts) != 3 {
		return "", errors.New("模板版本格式错误")
	}
	var ints [3]int
	for i, p := range parts {
		n, e := strconv.ParseUint(p, 10, 7)
		if e != nil || n > 99 {
			return "", errors.New("模板版本格式错误")
		}
		ints[i] = int(n)
	}
	for i := 2; i >= 0; i-- {
		if ints[i] < 99 {
			ints[i]++
			return fmt.Sprintf("v%d.%d.%d", ints[0], ints[1], ints[2]), nil
		}
		ints[i] = 0
	}
	return "", errors.New("模板版本号已到上限")
}
