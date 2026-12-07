package legacydelivery

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

var specificationCPUPattern = regexp.MustCompile(`^[0-9]+\.?[0-9]*m?$`)
var specificationMemoryPattern = regexp.MustCompile(`^[0-9]+(Gi|Mi)$`)

var specificationIdentity = []fieldRule{
	{"serviceName", "服务名", "服务名称不能为空", "名字只能由只能由中文、英文、数字和._-组成", 64, cjkIdentifier},
	{"appId", "所属应用", "所属应用不能为空", "所属应用只能由只能由中文、英文、数字和._-组成", 64, cjkIdentifier},
	{"templateMatch", "资源栈匹配", "资源栈匹配不能为空", "资源栈匹配只能由只能由中文、英文、数字和._-组成", 64, cjkIdentifier},
	{"parameterName", "参数名", "参数名不能为空", "参数名只能由只能由英文、数字和._-组成", 64, asciiIdentifier},
}

var specificationResources = []fieldRule{
	{"cpuApply", "cpu申请值", "cpu申请值不能为空", "cpu申请值只能由纯数字或者数字加上毫核单位m组成", 64, specificationCPUPattern},
	{"cpuLimit", "cpu限制值", "cpu限制值不能为空", "cpu限制值只能由纯数字或者数字加上毫核单位m组成", 64, specificationCPUPattern},
	{"memoryApply", "内存申请值", "内存申请值不能为空", "内存申请值只能由数字加上单位Gi或者Mi组成", 64, specificationMemoryPattern},
	{"memoryLimit", "内存限制值", "内存限制值不能为空", "内存限制值只能由数字加上单位Gi或者Mi组成", 64, specificationMemoryPattern},
}

func validateSpecificationJSON(in object, update bool) (result, bool) {
	id := fieldRule{key: "id", label: "id", max: 64}
	if update {
		id.missing = "id不能为空"
	}
	if msg := checkFields(in, id); msg != "" {
		return bad(msg), false
	}
	identity := append([]fieldRule(nil), specificationIdentity...)
	identity[0].missing = "服务名不能为空"
	if msg := checkFields(in, identity...); msg != "" {
		return bad(msg), false
	}
	if msg := checkFields(in, specificationResources...); msg != "" {
		return bad(msg), false
	}
	if msg := checkFields(in, fieldRule{key: "description", label: "描述", max: 255}); msg != "" {
		return bad(msg), false
	}
	if str(in["nodeApply"]) == "" || str(in["nodeApply"]) == "null" {
		return bad("实例申请值不能为空"), false
	}
	nodes, err := strconv.ParseInt(strings.TrimSpace(str(in["nodeApply"])), 10, 32)
	if err != nil {
		return bad("parseInt error, field : nodeApply  请检查参数中的JSON类型参数"), false
	}
	if nodes < 1 {
		return bad("实例申请不能小于 0"), false
	}
	in["nodeApply"] = nodes
	return checkSpecificationUnits(in, nodes)
}

func missingSpecificationFields(in object, identityFields int) string {
	for _, f := range specificationIdentity[:identityFields] {
		if strings.TrimSpace(str(in[f.key])) == "" {
			return f.missing
		}
	}
	return ""
}

func checkSpecificationUnits(in object, nodes int64) (result, bool) {
	cpu, cpuLimit, memory, memoryLimit := str(in["cpuApply"]), str(in["cpuLimit"]), str(in["memoryApply"]), str(in["memoryLimit"])
	for _, r := range specificationResources[:2] {
		value := str(in[r.key])
		if !r.pattern.MatchString(value) {
			return bad(fmt.Sprintf("%s%s不合法，请输入数字或者带毫核单位m的整数", r.label, value)), false
		}
	}
	applyCores, limitCores := cpuCores(cpu), cpuCores(cpuLimit)
	if applyCores == nil || limitCores == nil {
		return systemError(), false
	}
	if applyCores.Cmp(limitCores) > 0 {
		return bad(fmt.Sprintf("cpu申请值%s不能比限制值%s大", cpu, cpuLimit)), false
	}
	for _, r := range specificationResources[2:] {
		value := str(in[r.key])
		if !r.pattern.MatchString(value) {
			return bad(fmt.Sprintf("%s%s不合法，请输入单位为Gi或者Mi的整数", r.label, value)), false
		}
	}
	m, ok := memoryMi(memory)
	limit, valid := memoryMi(memoryLimit)
	if !ok || !valid {
		return systemError(), false
	}
	if m > limit {
		return bad(fmt.Sprintf("内存申请值%s不能比限制值%s大", memory, memoryLimit)), false
	}
	if nodes < 1 {
		return bad(fmt.Sprintf("节点数申请值%d不合法，请输入大于0的整数", nodes)), false
	}
	return result{}, true
}

func cpuCores(cpu string) *big.Rat {
	base, milli := strings.CutSuffix(cpu, "m")
	value, ok := new(big.Rat).SetString(base)
	if !ok {
		return nil
	}
	if milli {
		value.Quo(value, big.NewRat(1000, 1))
	}
	return value
}

func memoryMi(memory string) (int64, bool) {
	if !specificationMemoryPattern.MatchString(memory) {
		return 0, false
	}
	amount, err := strconv.ParseInt(memory[:len(memory)-2], 10, 64)
	if err != nil {
		return 0, false
	}
	if strings.HasSuffix(memory, "Gi") {
		if amount > math.MaxInt64/1024 {
			return 0, false
		}
		amount *= 1024
	}
	return amount, true
}

func specificationQuantities(row specificationRow) ([5]*big.Rat, bool) {
	var zero [5]*big.Rat
	cpu, cpuLimit := cpuCores(row.cpu), cpuCores(row.cpuLimit)
	memory, ok := memoryMi(row.memory)
	memoryLimit, valid := memoryMi(row.memoryLimit)
	if cpu == nil || cpuLimit == nil || !ok || !valid || row.nodes < math.MinInt32 || row.nodes > math.MaxInt32 {
		return zero, false
	}
	return [5]*big.Rat{cpu, cpuLimit, big.NewRat(memory, 1024), big.NewRat(memoryLimit, 1024), big.NewRat(1, 1)}, true
}

func specificationTotals(rows []specificationRow) ([]object, bool) {
	groups := make(map[specificationGroup]*[5]big.Rat)
	var order []specificationGroup
	for _, row := range rows {
		values, ok := specificationQuantities(row)
		if !ok {
			return nil, false
		}
		totals, ok := groups[row.specificationGroup]
		if !ok {
			totals = new([5]big.Rat)
			groups[row.specificationGroup] = totals
			order = append(order, row.specificationGroup)
		}
		nodes := big.NewRat(row.nodes, 1)
		for i, value := range values {
			(*totals)[i].Add(&(*totals)[i], value.Mul(value, nodes))
		}
	}
	out := make([]object, 0, len(groups))
	for _, key := range order {
		row := object{"serviceName": key.service, "appId": key.application.String, "templateMatch": key.template.String}
		for i, label := range []string{"cpuApplyTotal", "cpuLimitTotal", "memoryApplyTotal", "memoryLimitTotal", "nodeApplyTotal"} {
			formatted := groups[key][i].FloatString(2)
			// The released formatter groups thousands before converting back to a decimal.
			// Grouped totals fail that conversion and produce the legacy system error.
			whole, _, _ := strings.Cut(strings.TrimPrefix(formatted, "-"), ".")
			if len(whole) > 3 {
				return nil, false
			}
			row[label] = json.Number(strings.TrimSuffix(strings.TrimRight(formatted, "0"), "."))
		}
		out = append(out, row)
	}
	return out, true
}
