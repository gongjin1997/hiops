package version

import (
	"errors"
	"math/big"
	"regexp"
	"strings"

	"hiops/internal/httpx"
)

const decimalQuantity = `(?:[1-9][0-9]*(?:\.[0-9]+)?|0\.[0-9]*[1-9][0-9]*)`

var (
	cpuQuantity     = regexp.MustCompile(`^(?:[1-9][0-9]*m|` + decimalQuantity + `)$`)
	memoryQuantity  = regexp.MustCompile(`^` + decimalQuantity + `(?:Mi|Gi)$`)
	invalidQuantity = errors.New("资源规格格式不正确")
)

// ParseResourceQuantity 用核、Mi 为基准比较清单、现场规划及现网值，保留十进制精度。
func ParseResourceQuantity(key, value string) (*big.Rat, error) {
	if len(value) > 64 {
		return nil, invalidQuantity
	}
	multiplier, divisor := int64(1), int64(1)
	switch key {
	case "cpu", "cpuLimit":
		if !cpuQuantity.MatchString(value) {
			return nil, invalidQuantity
		}
		if n, milli := strings.CutSuffix(value, "m"); milli {
			value, divisor = n, 1000
		}
	case "memory", "memoryLimit":
		if !memoryQuantity.MatchString(value) {
			return nil, invalidQuantity
		}
		isGi := strings.HasSuffix(value, "Gi")
		value = value[:len(value)-2]
		if isGi {
			multiplier = 1024
		}
	default:
		return nil, invalidQuantity
	}
	n, ok := new(big.Rat).SetString(value)
	if !ok {
		return nil, invalidQuantity
	}
	if multiplier != divisor {
		n.Mul(n, big.NewRat(multiplier, divisor))
	}
	return n, nil
}

// ValidateResourceSpec 版本默认值和现场覆盖值共用渲染器认可的四个字段。
func ValidateResourceSpec(spec map[string]string, prefix string, fe *httpx.FieldErrors) {
	if len(spec) == 0 {
		return
	}
	known := 0
	read := func(key, label, format string) *big.Rat {
		raw, ok := spec[key]
		if !ok {
			return nil
		}
		known++
		v, err := ParseResourceQuantity(key, raw)
		if err != nil {
			fe.Add(prefix+"."+key, label+"格式不正确（"+format+"）")
		}
		return v
	}
	for _, r := range []struct{ key, name, format string }{
		{"cpu", "CPU", "须为正核数或带单位 m 的正毫核整数"},
		{"memory", "内存", "须为正数加单位 Mi 或 Gi"},
	} {
		request := read(r.key, r.name+" 申请值", r.format)
		limit := read(r.key+"Limit", r.name+" 限制值", r.format)
		if request != nil && limit != nil && request.Cmp(limit) > 0 {
			fe.Add(prefix+"."+r.key, r.name+" 申请值不能大于 "+r.name+" 限制值")
		}
	}
	if known != len(spec) {
		fe.Add(prefix, "规格只支持 cpu、cpuLimit、memory、memoryLimit")
	}
}

// ResourceSpecMatches 只对照计划声明的字段。不同单位下的相同值不触发扩缩容。
func ResourceSpecMatches(liveSpec, planned map[string]string) bool {
	for k, want := range planned {
		if want == liveSpec[k] {
			continue
		}
		expected, err := ParseResourceQuantity(k, want)
		actual, liveErr := ParseResourceQuantity(k, liveSpec[k])
		if err != nil || liveErr != nil || expected.Cmp(actual) != 0 {
			return false
		}
	}
	return true
}
