package version

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/configupdate"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/deploy/step"
	"hiops/internal/environment/dbconn"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
)

// 登记脚本与生成模板共用参数作用域，服务参数覆盖同名环境参数。
func serviceParameters(params []ParamDefinition, service string) map[string]ParamDefinition {
	visible := map[string]ParamDefinition{}
	for _, p := range params {
		if p.Scope == "environment" {
			visible[p.Key] = p
		}
	}
	for _, p := range params {
		if p.Scope == "service" && strings.TrimSpace(p.Service) == strings.TrimSpace(service) {
			visible[p.Key] = p
		}
	}
	return visible
}

type bundledTemplate struct {
	Name        string                   `json:"name"`
	Version     string                   `json:"version,omitempty"`
	Description string                   `json:"description,omitempty"`
	Parameters  []contract.TemplateParam `json:"parameters"`
	Steps       []struct {
		Key       string               `json:"key"`
		Name      string               `json:"name"`
		Type      string               `json:"type"`
		DependsOn []string             `json:"dependsOn,omitempty"`
		Config    map[string]any       `json:"config,omitempty"`
		Policy    execution.StepPolicy `json:"policy,omitempty"`
		Disable   bool                 `json:"disable"`
	} `json:"steps"`
}

// 引入时把可跨环境复用的内容定下来。原制品保留在版本库，环境同步只补归属。
func prepareBundle(raw []byte, m *ManifestV2, svc *ServiceSpec) (json.RawMessage, error) {
	var tpl bundledTemplate
	if httpx.StrictJSON(bytes.NewReader(raw), &tpl) != nil || len(tpl.Steps) == 0 {
		return nil, errors.New("请提供模板对象和非空 steps，步骤使用 type 与 config")
	}
	tpl.Name = strings.TrimSpace(tpl.Name)
	if tpl.Name == "" {
		tpl.Name = m.Product + "-" + svc.Name
	}
	if tpl.Version != "" && !contract.ValidVersion(tpl.Version) {
		return nil, errors.New("请填写 1 至 64 个字符的模板版本号，不能包含路径分隔符、问号、井号或控制字符")
	}
	visible := serviceParameters(m.Parameters, svc.Name)
	defs := map[string]contract.TemplateParam{}
	for _, p := range tpl.Parameters {
		defs[strings.TrimSpace(p.Key)] = p
	}
	add := func(p contract.TemplateParam) {
		if _, ok := defs[p.Key]; !ok {
			tpl.Parameters = append(tpl.Parameters, p)
			defs[p.Key] = p
		}
	}
	keys := slices.Sorted(maps.Keys(visible))
	seen := map[string]bool{}
	for i := range tpl.Steps {
		st := &tpl.Steps[i]
		if st.Key == "" {
			st.Key = fmt.Sprintf("step-%d", i+1)
		}
		var fields httpx.FieldErrors
		issue := fields.Add
		contract.CheckStep(seen, st.Key, st.DependsOn, st.Policy, issue)
		cfg := st.Config
		if cfg == nil {
			cfg = map[string]any{}
		}
		input, _ := json.Marshal(cfg)
		switch st.Type {
		case "startStep", "sleepStep":
			if _, err := execution.ControlDuration(st.Type, input); err != nil {
				issue("config", err.Error())
			}
		case "sqlTool":
			var sql step.DatabaseScript
			if httpx.StrictJSON(bytes.NewReader(input), &sql) != nil {
				issue("config", "请使用登记连接名称，不要在模板填写数据库地址或凭据")
				break
			}
			sql.CheckSource(issue)
			if sql.KittingFile != "" || sql.SQLFile != "" && sql.SQLFile != svc.SQLFile && sql.SQLFile != svc.SQLRollbackFile {
				issue("sqlFile", "请引用本服务声明的 SQL 文件")
			}
			if sql.ConnectionRef == "" {
				cfg["connectionRef"] = "${DB_CONNECTION_REF}"
				add(contract.TemplateParam{Key: "DB_CONNECTION_REF", Type: "string", Required: true, Description: "本环境已登记数据库连接名称"})
				if p := defs["DB_CONNECTION_REF"]; p.Type != "string" || p.Sensitive {
					issue("connectionRef", "DB_CONNECTION_REF 必须是非敏感文本参数")
				}
			} else if ref := contract.ParamReference.FindStringSubmatch(sql.ConnectionRef); ref != nil {
				if p := defs[ref[1]]; p.Sensitive || p.Type != "string" {
					issue("connectionRef", "请选择已声明的非敏感文本参数")
				}
			} else if !dbconn.ValidName(sql.ConnectionRef) {
				issue("connectionRef", "请使用登记连接名称或文本参数")
			}
		case "script":
			var in contract.ScriptInput
			if httpx.StrictJSON(bytes.NewReader(input), &in) != nil || in.ID != "" || in.Content == "" && !sha256HexPattern.MatchString(in.Digest) {
				issue("config", "请使用产品脚本内容或摘要，params 只接受字符串键值")
				break
			}
			contract.CheckScriptParams(cfg, issue)
			if in.User != "" && !contract.IACFileUserRegex.MatchString(in.User) {
				issue("execUser", "执行账号格式无效")
			}
			typ, digest := in.Source(issue)
			if typ != "" {
				cfg["scriptType"] = typ
			}
			cfg["scriptDigest"] = digest
			if _, set, ok := contract.FormatHostParamValue(in.Hosts); !ok {
				issue("hosts", "目标主机格式无效")
			} else if !set {
				cfg["hosts"] = "${TARGET_HOSTS}"
				add(contract.TemplateParam{Key: "TARGET_HOSTS", Type: "host", Required: true, Description: "目标部署主机"})
				if p := defs["TARGET_HOSTS"]; p.Type != "host" || p.Sensitive {
					issue("hosts", "TARGET_HOSTS 必须是非敏感主机参数")
				}
			}
			for _, k := range keys {
				p := visible[k]
				if p.IsSensitive() || !agentproto.ValidScriptParamName(k) || !ScriptReferencesParam(typ, in.Content, k) {
					continue
				}
				add(contract.TemplateParam{Key: k, Type: bundledTemplateParamType(p.Type), Required: p.Required, DefaultValue: p.DefaultValue, Description: p.Description})
				if in.Params == nil {
					in.Params = map[string]string{}
				}
				if _, ok := in.Params[k]; !ok {
					in.Params[k] = "${" + k + "}"
				}
			}
			if len(in.Params) > 64 {
				issue("params", "补齐参数后不能超过 64 项")
			} else if len(in.Params) > 0 {
				cfg["params"] = in.Params
			}
		case execution.APICallType:
			apicall.ParseStepInput(input, "config", &fields)
		case "updateConfig":
			configupdate.Parse(cfg, "config", &fields, func(key string) (string, bool) {
				p := defs[key]
				return "", !p.Sensitive && (p.Type == "string" || p.Type == "bool")
			})
		default:
			if hoststep.Fields(st.Type) == nil {
				issue("type", "自带模板需要支持跨环境使用的步骤类型")
				break
			}
			if _, ok := cfg["password"]; ok {
				issue("password", "产品模板不能保存主机口令")
			}
			hostaction.Input(st.Type, cfg, false, func(k string) (string, bool) {
				p := defs[k]
				return "/reference", !p.Sensitive && (p.Type == "string" || p.Type == "host")
			}, issue)
		}
		if fields.Any() {
			return nil, fmt.Errorf("第 %d 步的 %s 无效，%s", i+1, fields.List()[0].Field, fields.Error())
		}
	}
	params, issues := contract.ValidateAndNormalizeTemplateParams(tpl.Parameters)
	if len(issues) > 0 {
		return nil, fmt.Errorf("%s 无效，%s", issues[0].Field, issues[0].Message)
	}
	tpl.Parameters = params
	for _, ref := range templateVarRegex.FindAllSubmatch(raw, -1) {
		key := string(ref[1])
		_, local := defs[key]
		if !local && !BuiltinPlanningParams[key] && visible[key].Key == "" && !slices.Contains(PlatformScriptEnvKeys, key) {
			return nil, fmt.Errorf("模板引用了清单中未定义的参数 %s", key)
		}
	}
	return json.Marshal(tpl)
}

func bundledTemplateParamType(manifestType string) string {
	switch strings.ToLower(strings.TrimSpace(manifestType)) {
	case "bool":
		return "bool"
	case "host_list":
		return "host"
	default:
		return "string"
	}
}
