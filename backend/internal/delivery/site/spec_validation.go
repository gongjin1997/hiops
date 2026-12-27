package site

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
)

const maxSpecQuantityLen = 64

var (
	// Matches positive integer millicores (e.g. "500m", "2500m") or positive decimal/integer cores (e.g. "1", "0.5", "2.5").
	// Kept consistent with internal/delivery/parameter/api_v1.go and ParamsPage.tsx (D26).
	siteSpecCPUPattern = regexp.MustCompile(`^([1-9][0-9]*m|[1-9][0-9]*(\.[0-9]+)?|0\.[0-9]*[1-9][0-9]*)$`)
	// Matches positive decimal/integer Mi or Gi binary memory units (e.g. "512Mi", "1024Mi", "0.5Gi", "4Gi").
	siteSpecMemoryPattern = regexp.MustCompile(`^([1-9][0-9]*(\.[0-9]+)?|0\.[0-9]*[1-9][0-9]*)(Mi|Gi)$`)

	errInvalidCPUQuantity    = errors.New("CPU 规格格式不正确（须为正核数或带单位 m 的正毫核整数）")
	errInvalidMemoryQuantity = errors.New("内存规格格式不正确（须为正数加单位 Mi 或 Gi）")
)

var (
	cpuApplySpecKeys    = []string{"cpuApply", "cpuRequest", "cpu"}
	memoryApplySpecKeys = []string{"memoryApply", "memoryRequest", "memory"}
)

func hasInvalidSpecChars(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// ParseSpecCPU parses a positive CPU specification quantity into exact rational cores.
// Accepted forms: positive integer millicores with suffix "m" (e.g. "500m", "2500m")
// or positive integer/decimal core counts (e.g. "1", "0.5", "2.5").
func ParseSpecCPU(raw string) (*big.Rat, error) {
	if hasInvalidSpecChars(raw) {
		return nil, errInvalidCPUQuantity
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxSpecQuantityLen || !siteSpecCPUPattern.MatchString(trimmed) {
		return nil, errInvalidCPUQuantity
	}
	numPart, isMilli := strings.CutSuffix(trimmed, "m")
	q, ok := new(big.Rat).SetString(numPart)
	if !ok || q.Sign() <= 0 {
		return nil, errInvalidCPUQuantity
	}
	if isMilli {
		q.Quo(q, big.NewRat(1000, 1))
	}
	return q, nil
}

// ParseSpecMemory parses a positive memory specification quantity into exact rational MiB
// (1Gi = 1024Mi). Accepted forms: positive integer/decimal values with suffix "Mi" or "Gi".
func ParseSpecMemory(raw string) (*big.Rat, error) {
	if hasInvalidSpecChars(raw) {
		return nil, errInvalidMemoryQuantity
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxSpecQuantityLen || !siteSpecMemoryPattern.MatchString(trimmed) {
		return nil, errInvalidMemoryQuantity
	}
	var numPart string
	isGi := false
	switch {
	case strings.HasSuffix(trimmed, "Gi"):
		numPart = strings.TrimSuffix(trimmed, "Gi")
		isGi = true
	case strings.HasSuffix(trimmed, "Mi"):
		numPart = strings.TrimSuffix(trimmed, "Mi")
	default:
		return nil, errInvalidMemoryQuantity
	}
	q, ok := new(big.Rat).SetString(numPart)
	if !ok || q.Sign() <= 0 {
		return nil, errInvalidMemoryQuantity
	}
	if isGi {
		q.Mul(q, big.NewRat(1024, 1))
	}
	return q, nil
}

func isKnownSpecResourceKey(k string) bool {
	switch k {
	case "cpuApply", "cpuRequest", "cpu", "cpuLimit",
		"memoryApply", "memoryRequest", "memory", "memoryLimit":
		return true
	default:
		return false
	}
}

func specFieldPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

func validateResourcePair(
	spec map[string]string,
	prefix string,
	applyKeys []string,
	limitKey string,
	parse func(string) (*big.Rat, error),
	applyFormatMsg string,
	limitFormatMsg string,
	exceedMsg string,
	fe *httpx.FieldErrors,
) {
	var (
		activeApplyKey string
		activeApplyVal *big.Rat
		applySelected  bool
	)
	for _, key := range applyKeys {
		raw, exists := spec[key]
		if !exists {
			continue
		}
		if hasInvalidSpecChars(raw) {
			fe.Add(specFieldPath(prefix, key), applyFormatMsg)
			if !applySelected {
				applySelected = true
			}
			continue
		}
		if strings.TrimSpace(raw) == "" {
			continue
		}
		parsed, err := parse(raw)
		if err != nil {
			fe.Add(specFieldPath(prefix, key), applyFormatMsg)
			if !applySelected {
				applySelected = true
			}
			continue
		}
		if !applySelected {
			applySelected = true
			activeApplyKey = key
			activeApplyVal = parsed
		}
	}

	var limitVal *big.Rat
	if raw, exists := spec[limitKey]; exists {
		if hasInvalidSpecChars(raw) {
			fe.Add(specFieldPath(prefix, limitKey), limitFormatMsg)
		} else if strings.TrimSpace(raw) != "" {
			parsed, err := parse(raw)
			if err != nil {
				fe.Add(specFieldPath(prefix, limitKey), limitFormatMsg)
			} else {
				limitVal = parsed
			}
		}
	}

	if activeApplyVal != nil && limitVal != nil && activeApplyVal.Cmp(limitVal) > 0 {
		fe.Add(specFieldPath(prefix, activeApplyKey), exceedMsg)
	}
}

// ValidateBindingSpec validates one binding's resource spec map against unit syntax
// and unified-dimension apply <= limit constraints, recording all G05 field errors
// under fieldPrefix (e.g. "bindings[0].spec") without mutating spec.
//
// Apply precedence follows ParamsPage.tsx and legacy k8s/site conventions:
//   - CPU: cpuApply > cpuRequest > cpu compared against cpuLimit
//   - Memory: memoryApply > memoryRequest > memory compared against memoryLimit
//
// Empty/omitted values and custom non-resource keys are preserved unchanged.
func ValidateBindingSpec(spec map[string]string, fieldPrefix string, fe *httpx.FieldErrors) {
	if len(spec) == 0 || fe == nil {
		return
	}
	validateResourcePair(
		spec,
		fieldPrefix,
		cpuApplySpecKeys,
		"cpuLimit",
		ParseSpecCPU,
		"CPU 申请值格式不正确（须为正核数或带单位 m 的正毫核整数）",
		"CPU 限制值格式不正确（须为正核数或带单位 m 的正毫核整数）",
		"CPU 申请值不能大于 CPU 限制值",
		fe,
	)
	validateResourcePair(
		spec,
		fieldPrefix,
		memoryApplySpecKeys,
		"memoryLimit",
		ParseSpecMemory,
		"内存申请值格式不正确（须为正数加单位 Mi 或 Gi）",
		"内存限制值格式不正确（须为正数加单位 Mi 或 Gi）",
		"内存申请值不能大于内存限制值",
		fe,
	)

	// Guard arbitrary custom keys/values against invalid UTF-8 or NUL bytes that PG JSONB rejects.
	extraKeys := make([]string, 0, len(spec))
	for k := range spec {
		if !isKnownSpecResourceKey(k) {
			extraKeys = append(extraKeys, k)
		}
	}
	sort.Strings(extraKeys)
	for _, k := range extraKeys {
		v := spec[k]
		if !utf8.ValidString(k) || strings.ContainsRune(k, 0) {
			fe.Add(fieldPrefix, "规格字段名称包含无效字符")
			continue
		}
		if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			target := fieldPrefix
			if !hasInvalidSpecChars(k) && strings.TrimSpace(k) != "" {
				target = specFieldPath(fieldPrefix, k)
			}
			fe.Add(target, "规格字段取值包含无效字符")
		}
	}
}

// ValidateBindingsSpec validates all service bindings' resource specs before any DB write.
func ValidateBindingsSpec(bindings []ServiceBinding) error {
	var fe httpx.FieldErrors
	for i, b := range bindings {
		if len(b.Spec) == 0 {
			continue
		}
		ValidateBindingSpec(b.Spec, fmt.Sprintf("bindings[%d].spec", i), &fe)
	}
	return fe.Err()
}
