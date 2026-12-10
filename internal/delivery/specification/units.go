package specification

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"hiops/internal/delivery/wire"
)

var specificationCPUPattern = regexp.MustCompile(`^[0-9]+\.?[0-9]*m?$`)
var specificationMemoryPattern = regexp.MustCompile(`^[0-9]+(Gi|Mi)$`)

var specificationIdentity = []wire.FieldRule{
	{Key: "serviceName", Label: "服务名", Missing: "服务名称不能为空", PatternMessage: "名字只能由只能由中文、英文、数字和._-组成", Max: 64, Pattern: wire.CJKIdentifier},
	{Key: "appId", Label: "所属应用", Missing: "所属应用不能为空", PatternMessage: "所属应用只能由只能由中文、英文、数字和._-组成", Max: 64, Pattern: wire.CJKIdentifier},
	{Key: "templateMatch", Label: "资源栈匹配", Missing: "资源栈匹配不能为空", PatternMessage: "资源栈匹配只能由只能由中文、英文、数字和._-组成", Max: 64, Pattern: wire.CJKIdentifier},
	{Key: "parameterName", Label: "参数名", Missing: "参数名不能为空", PatternMessage: "参数名只能由只能由英文、数字和._-组成", Max: 64, Pattern: wire.ASCIIIdentifier},
}

var specificationResources = []wire.FieldRule{
	{Key: "cpuApply", Label: "cpu申请值", Missing: "cpu申请值不能为空", PatternMessage: "cpu申请值只能由纯数字或者数字加上毫核单位m组成", Max: 64, Pattern: specificationCPUPattern},
	{Key: "cpuLimit", Label: "cpu限制值", Missing: "cpu限制值不能为空", PatternMessage: "cpu限制值只能由纯数字或者数字加上毫核单位m组成", Max: 64, Pattern: specificationCPUPattern},
	{Key: "memoryApply", Label: "内存申请值", Missing: "内存申请值不能为空", PatternMessage: "内存申请值只能由数字加上单位Gi或者Mi组成", Max: 64, Pattern: specificationMemoryPattern},
	{Key: "memoryLimit", Label: "内存限制值", Missing: "内存限制值不能为空", PatternMessage: "内存限制值只能由数字加上单位Gi或者Mi组成", Max: 64, Pattern: specificationMemoryPattern},
}

func validateSpecificationJSON(in wire.Object, update bool) (wire.Result, bool) {
	id := wire.FieldRule{Key: "id", Label: "id", Max: 64}
	if update {
		id.Missing = "id不能为空"
	}
	if msg := wire.CheckFields(in, id); msg != "" {
		return wire.Bad(msg), false
	}
	identity := append([]wire.FieldRule(nil), specificationIdentity...)
	identity[0].Missing = "服务名不能为空"
	if msg := wire.CheckFields(in, identity...); msg != "" {
		return wire.Bad(msg), false
	}
	if msg := wire.CheckFields(in, specificationResources...); msg != "" {
		return wire.Bad(msg), false
	}
	if msg := wire.CheckFields(in, wire.FieldRule{Key: "description", Label: "描述", Max: 255}); msg != "" {
		return wire.Bad(msg), false
	}
	if wire.Str(in["nodeApply"]) == "" || wire.Str(in["nodeApply"]) == "null" {
		return wire.Bad("实例申请值不能为空"), false
	}
	nodes, err := strconv.ParseInt(strings.TrimSpace(wire.Str(in["nodeApply"])), 10, 32)
	if err != nil {
		return wire.Bad("parseInt error, field : nodeApply  请检查参数中的JSON类型参数"), false
	}
	if nodes < 1 {
		return wire.Bad("实例申请不能小于 0"), false
	}
	in["nodeApply"] = nodes
	return checkSpecificationUnits(in, nodes)
}

func missingSpecificationFields(in wire.Object, identityFields int) string {
	for _, f := range specificationIdentity[:identityFields] {
		if strings.TrimSpace(wire.Str(in[f.Key])) == "" {
			return f.Missing
		}
	}
	return ""
}

func checkSpecificationUnits(in wire.Object, nodes int64) (wire.Result, bool) {
	cpu, cpuLimit, memory, memoryLimit := wire.Str(in["cpuApply"]), wire.Str(in["cpuLimit"]), wire.Str(in["memoryApply"]), wire.Str(in["memoryLimit"])
	for _, r := range specificationResources[:2] {
		value := wire.Str(in[r.Key])
		if !r.Pattern.MatchString(value) {
			return wire.Bad(fmt.Sprintf("%s%s不合法，请输入数字或者带毫核单位m的整数", r.Label, value)), false
		}
	}
	applyCores, limitCores := cpuCores(cpu), cpuCores(cpuLimit)
	if applyCores == nil || limitCores == nil {
		return wire.SystemError(), false
	}
	if applyCores.Cmp(limitCores) > 0 {
		return wire.Bad(fmt.Sprintf("cpu申请值%s不能比限制值%s大", cpu, cpuLimit)), false
	}
	for _, r := range specificationResources[2:] {
		value := wire.Str(in[r.Key])
		if !r.Pattern.MatchString(value) {
			return wire.Bad(fmt.Sprintf("%s%s不合法，请输入单位为Gi或者Mi的整数", r.Label, value)), false
		}
	}
	m, ok := memoryMi(memory)
	limit, valid := memoryMi(memoryLimit)
	if !ok || !valid {
		return wire.SystemError(), false
	}
	if m > limit {
		return wire.Bad(fmt.Sprintf("内存申请值%s不能比限制值%s大", memory, memoryLimit)), false
	}
	if nodes < 1 {
		return wire.Bad(fmt.Sprintf("节点数申请值%d不合法，请输入大于0的整数", nodes)), false
	}
	return wire.Result{}, true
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

func specificationQuantities(row Row) ([5]*big.Rat, bool) {
	var zero [5]*big.Rat
	cpu, cpuLimit := cpuCores(row.cpu), cpuCores(row.cpuLimit)
	memory, ok := memoryMi(row.memory)
	memoryLimit, valid := memoryMi(row.memoryLimit)
	if cpu == nil || cpuLimit == nil || !ok || !valid || row.nodes < math.MinInt32 || row.nodes > math.MaxInt32 {
		return zero, false
	}
	return [5]*big.Rat{cpu, cpuLimit, big.NewRat(memory, 1024), big.NewRat(memoryLimit, 1024), big.NewRat(1, 1)}, true
}

func specificationTotals(rows []Row) ([]wire.Object, bool) {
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
	out := make([]wire.Object, 0, len(groups))
	for _, key := range order {
		row := wire.Object{"serviceName": key.service, "appId": key.application.String, "templateMatch": key.template.String}
		for i, label := range []string{"cpuApplyTotal", "cpuLimitTotal", "memoryApplyTotal", "memoryLimitTotal", "nodeApplyTotal"} {
			formatted := groups[key][i].FloatString(2)
			row[label] = json.Number(strings.TrimSuffix(strings.TrimRight(formatted, "0"), "."))
		}
		out = append(out, row)
	}
	return out, true
}
