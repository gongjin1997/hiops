package version

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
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
		if p.Scope == "service" && p.TargetKind != "container" && strings.TrimSpace(p.Service) == strings.TrimSpace(service) {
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
	Steps       []ProductStep            `json:"steps"`
}

// ProductStep 是产品版本中已经过引入校验的模板步骤。主机和连接由工程绑定。
type ProductStep struct {
	Key       string               `json:"key"`
	Name      string               `json:"name"`
	Type      string               `json:"type"`
	DependsOn []string             `json:"dependsOn,omitempty"`
	Config    contract.Document    `json:"config,omitempty"`
	Policy    execution.StepPolicy `json:"policy,omitempty"`
	Disable   bool                 `json:"disable"`
}

func (s ProductStep) ControlInput() json.RawMessage {
	if len(s.Config) == 0 {
		return json.RawMessage("{}")
	}
	raw, _ := json.Marshal(s.Config)
	return raw
}

func (s ProductStep) Title() string { return cmp.Or(strings.TrimSpace(s.Name), s.Key) }

// TemplateSummary 只确认部署内容，模板配置和脚本正文留在产品版本中。
type TemplateSummary struct {
	Name    string   `json:"name"`
	Version string   `json:"version,omitempty"`
	Steps   []string `json:"steps" required:"true"`
}

// StepTitles 和部署计划共用。只有会执行的步骤出现在确认列表。
func StepTitles(steps []ProductStep) []string {
	var names []string
	for _, st := range steps {
		if !st.Disable {
			names = append(names, st.Title())
		}
	}
	return names
}

func (s *ServiceSpec) deploymentTemplate() (bundledTemplate, error) {
	var tpl bundledTemplate
	if s.TemplateRef == "" {
		return tpl, nil
	}
	if json.Unmarshal(s.TemplateDoc, &tpl) != nil || len(tpl.Steps) == 0 {
		return bundledTemplate{}, fmt.Errorf("服务 %s 的部署模板缺失或已损坏", s.Name)
	}
	for len(tpl.Steps) > 0 && tpl.Steps[len(tpl.Steps)-1].Disable {
		tpl.Steps = tpl.Steps[:len(tpl.Steps)-1]
	}
	if len(tpl.Steps) == 0 {
		return bundledTemplate{}, fmt.Errorf("服务 %s 的部署模板缺少启用步骤", s.Name)
	}
	return tpl, nil
}

// 引入时定下步骤、参数、安装动作与脚本登记的唯一对应关系。同步到环境时只补归属。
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
	defs, err := tpl.parameters(m, svc, visible)
	if err != nil {
		return nil, err
	}
	last, err := tpl.completeAction(m, svc)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	graph := contract.NewStepGraph(nil)
	for i := range tpl.Steps {
		st := &tpl.Steps[i]
		if st.Key == "" {
			st.Key = fmt.Sprintf("step-%d", i+1)
		}
		if st.Config == nil {
			st.Config = contract.Document{}
		}
		var fields httpx.FieldErrors
		issue := fields.Add
		contract.CheckStep(seen, st.Key, st.DependsOn, st.Policy, issue)
		graph.Add(st.Key, st.Key, st.DependsOn, st.Disable)
		if i != last && !st.Disable && (st.Policy.OnFailure == execution.OnFailureContinue || st.Policy.FailureTolerancePercent > 0) {
			issue("policy", "准备步骤失败必须停止，不能继续安装")
		}
		input, _ := json.Marshal(st.Config)
		switch st.Type {
		case "startStep", "sleepStep":
			if _, err := execution.ControlDuration(st.Type, input); err != nil {
				issue("config", err.Error())
			}
		case "sqlTool":
			var sql step.DatabaseScript
			if httpx.StrictJSON(bytes.NewReader(input), &sql) != nil || svc.SQLFile == "" || sql.SQLFile != svc.SQLFile || sql.SQLVersion != cmp.Or(svc.SQLVersion, m.Version) ||
				sql.ForceExecute || len(sql.Replace) > 0 || sql.StatementTimeoutSeconds != 0 || sql.LockTimeoutSeconds != 0 ||
				sql.ConnectionRef != "" && sql.ConnectionRef != "${DB_CONNECTION_REF}" || st.Policy.TimeoutSeconds > 86400 {
				issue("config", "请使用本服务的 SQL 文件、版本与工程连接。独立 SQL 操作请使用环境部署模板")
			}
			sql.CheckSource(issue)
			st.Config["connectionRef"] = "${DB_CONNECTION_REF}"
			tpl.addParam(defs, contract.TemplateParam{Key: "DB_CONNECTION_REF", Type: "string", Required: true, Description: "本环境已登记数据库连接名称"})
		case "script":
			var in contract.ScriptInput
			if !svc.Supports("host") || httpx.StrictJSON(bytes.NewReader(input), &in) != nil || in.ID != "" || in.Content == "" && !sha256HexPattern.MatchString(in.Digest) {
				issue("config", "主机服务请使用本版本的脚本内容或摘要，params 只接受字符串键值")
				break
			}
			if !contract.CheckScriptParams(st.Config, issue) {
				break
			}
			if in.User != "" && !contract.IACFileUserRegex.MatchString(in.User) {
				issue("execUser", "执行账号格式无效")
			}
			if in.Hosts != nil && in.Hosts != "" && in.Hosts != "${TARGET_HOSTS}" {
				issue("hosts", "产品模板由工程分配主机，请留空或引用 TARGET_HOSTS")
			}
			if st.Policy.TimeoutSeconds > agentproto.MaxOperationTimeoutSeconds {
				issue("policy.timeoutSeconds", "超过节点作业的超时上限")
			}
			if !fields.Any() {
				if err := tpl.bindScript(i, i == last, in, m, svc, visible, defs); err != nil {
					issue("script", err.Error())
				}
			}
		default:
			issue("type", "产品模板支持开始、等待、版本脚本和服务 SQL。环境操作请在部署模板中执行")
		}
		if fields.Any() {
			return nil, fmt.Errorf("第 %d 步的 %s 无效，%s", i+1, fields.List()[0].Field, fields.Error())
		}
	}
	if len(graph.Ends()) != 1 {
		return nil, errors.New("最后的部署动作必须等待所有准备步骤")
	}
	for _, ref := range ParamPlaceholder.FindAllSubmatch(raw, -1) {
		key := string(ref[1])
		if _, ok := defs[key]; !ok && !BuiltinPlanningParams[key] && visible[key].Key == "" && !IsPlatformScriptParam(key) {
			return nil, fmt.Errorf("模板引用了清单中未定义的参数 %s", key)
		}
	}
	return json.Marshal(tpl)
}

// 清单已声明的参数由清单给定类型和默认值。仅模板声明的参数属于当前服务。
func (tpl *bundledTemplate) parameters(m *ManifestV2, svc *ServiceSpec, visible map[string]ParamDefinition) (map[string]contract.TemplateParam, error) {
	params, issues := contract.ValidateAndNormalizeTemplateParams(tpl.Parameters)
	if len(issues) > 0 {
		return nil, fmt.Errorf("%s 无效，%s", issues[0].Field, issues[0].Message)
	}
	defs := map[string]contract.TemplateParam{}
	for i := range params {
		p := &params[i]
		switch p.Key {
		case "TARGET_HOSTS", "DB_CONNECTION_REF":
			want := "host"
			if p.Key == "DB_CONNECTION_REF" {
				want = "string"
			}
			if p.Type != want || p.Sensitive || p.DefaultValue != "" {
				return nil, fmt.Errorf("%s 须由部署目标提供", p.Key)
			}
			p.Required = true
		default:
			if p.Sensitive && p.DefaultValue != "" {
				return nil, fmt.Errorf("请在工程中填写敏感参数 %s", p.Key)
			}
			if !agentproto.ValidScriptParamName(p.Key) || IsPlatformScriptParam(p.Key) {
				return nil, fmt.Errorf("模板参数 %s 不是有效的工程参数", p.Key)
			}
			if old, ok := visible[p.Key]; ok {
				if old.IsSensitive() != p.Sensitive || bundledTemplateParamType(old.Type) != p.Type || p.DefaultValue != "" && p.DefaultValue != old.DefaultValue {
					return nil, fmt.Errorf("模板参数 %s 与清单中的定义冲突", p.Key)
				}
				p.Required = old.Required
				if !p.Sensitive {
					p.DefaultValue = old.DefaultValue
				}
			} else {
				typ := p.Type
				if typ == "host" {
					typ = "host_list"
				}
				def := ParamDefinition{Key: p.Key, Scope: "service", Service: svc.Name, Type: typ, Required: p.Required, DefaultValue: p.DefaultValue, Sensitive: p.Sensitive, Description: p.Description}
				if svc.DeployMode == "dual" {
					def.TargetKind = "host"
					if slices.ContainsFunc(m.Parameters, func(other ParamDefinition) bool {
						return other.Service == svc.Name && other.Key == p.Key && other.TargetKind == "container"
					}) {
						return nil, fmt.Errorf("主机模板不能重复声明容器专用参数 %s", p.Key)
					}
				}
				if issue := def.ValueIssue(def.DefaultValue); issue != "" {
					return nil, fmt.Errorf("参数 %s %s", p.Key, issue)
				}
				m.Parameters = append(m.Parameters, def)
				visible[p.Key] = def
			}
		}
		defs[p.Key] = *p
	}
	tpl.Parameters = params
	return defs, nil
}

func (tpl *bundledTemplate) addParam(defs map[string]contract.TemplateParam, p contract.TemplateParam) {
	if _, ok := defs[p.Key]; !ok {
		tpl.Parameters = append(tpl.Parameters, p)
		defs[p.Key] = p
	}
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
