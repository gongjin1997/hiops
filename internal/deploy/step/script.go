package step

import (
	"slices"
	"strconv"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"

	"hiops/internal/deploy/runconfig"
)

func ModelScriptSpec(point contract.Document) (contract.Document, []contract.ModelScriptExport, error) {
	script, ok := point["script"].(string)
	if !ok || len(strings.TrimSpace(script)) == 0 || len(script) > 64<<10 || strings.ContainsRune(script, '\x00') {
		return nil, nil, contract.ModelError("模型脚本步骤缺少有效 script 内容")
	}
	scriptType := strings.ToLower(strings.TrimSpace(point.String("scriptType")))
	if scriptType == "" {
		scriptType = "sh"
	}
	if scriptType != "sh" && scriptType != "shell" && scriptType != "python" && scriptType != "python3" {
		return nil, nil, contract.ModelError("模型脚本步骤类型无效")
	}
	execUser := strings.TrimSpace(point.String("execUser"))
	if len(execUser) > 256 || strings.ContainsAny(execUser, "\x00\r\n") {
		return nil, nil, contract.ModelError("模型脚本执行账号无效")
	}
	if execUser != "" && !strings.Contains(execUser, "${") && !runconfig.HasDeploymentFunction(execUser) && !contract.IACFileUserRegex.MatchString(execUser) {
		return nil, nil, contract.ModelError("模型脚本执行账号格式无效")
	}
	spec := contract.Document{"script": script, "scriptType": scriptType, "execUser": execUser}
	if rawHosts, exists := point["hosts"]; exists && rawHosts != nil {
		hosts, err := contract.ReadIACHosts(rawHosts)
		if err != nil {
			return nil, nil, err
		}
		list := make([]any, len(hosts))
		for i, h := range hosts {
			list[i] = h
		}
		spec["hosts"] = list
	} else {
		hostInfos := strings.TrimSpace(point.String("hostInfos"))
		if hostInfos == "" || len(hostInfos) > 16384 || strings.ContainsAny(hostInfos, "\x00\r\n") {
			return nil, nil, contract.ModelError("模型脚本步骤须提供主机参数 hostInfos 或 hosts")
		}
		spec["hostInfos"] = hostInfos
	}
	if raw := point.String("timeOut"); raw != "" {
		sec, err := strconv.Atoi(raw)
		if err != nil || sec < 1 || sec > 604800 {
			return nil, nil, contract.ModelError("模型脚本步骤超时时间无效")
		}
	}
	if rawParams := point.Objects("scriptParams"); len(rawParams) > 0 {
		if len(rawParams) > 64 {
			return nil, nil, contract.ModelError("模型脚本参数 scriptParams 数量过多")
		}
		paramList := make([]any, 0, len(rawParams))
		seenParam := map[string]bool{}
		for _, item := range rawParams {
			k := strings.TrimSpace(item.String("key"))
			v := item.String("value")
			if k == "" || len(k) > 64 || seenParam[k] || len(v) > 2048 || strings.ContainsAny(k+v, "\x00\r\n") {
				return nil, nil, contract.ModelError("模型脚本参数 scriptParams 键无效或重复")
			}
			seenParam[k] = true
			paramList = append(paramList, contract.Document{"key": k, "value": v})
		}
		spec["scriptParams"] = paramList
	}
	var exports []contract.ModelScriptExport
	var names []string
	seenKey := map[string]bool{}
	if rawExports, ok := point["exportParams"].([]any); ok {
		for _, entry := range rawExports {
			var key, val string
			switch item := entry.(type) {
			case string:
				// Java ScriptStepModel wire format: ["VAR1", "VAR2"]
				key = strings.TrimSpace(item)
				val = key
			case map[string]any:
				d := contract.Document(item)
				key = strings.TrimSpace(d.String("key"))
				val = strings.TrimSpace(d.String("value"))
				if val == "" {
					val = key
				}
			default:
				return nil, nil, contract.ModelError("模型脚本导出参数 exportParams 格式无效")
			}
			if key == "" || len(key) > 128 || seenKey[key] {
				return nil, nil, contract.ModelError("模型脚本导出参数 exportParams 键无效或重复")
			}
			seenKey[key] = true
			exports = append(exports, contract.ModelScriptExport{Key: key, Value: val})
			if !slices.Contains(names, val) {
				names = append(names, val)
			}
		}
	}
	if len(names) > 0 && !agentproto.ValidIACScriptNames(names) {
		return nil, nil, contract.ModelError("模型脚本导出变量名无效")
	}
	return spec, exports, nil
}
