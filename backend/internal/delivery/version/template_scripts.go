package version

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/ops/scriptread"
)

// 一个服务只有一个交付结果。主机以最后一个脚本为安装动作，数据库以服务 SQL 收尾。
// 只写了控制步骤时，补入清单动作，使独立运行模板和工程交付都执行它一次。
func (tpl *bundledTemplate) completeAction(m *ManifestV2, svc *ServiceSpec) (int, error) {
	last, action := -1, -1
	for i, st := range tpl.Steps {
		if st.Disable {
			continue
		}
		last = i
		switch st.Type {
		case "sqlTool":
			if action >= 0 {
				return -1, errors.New("一个数据库服务只能执行一次本版本 SQL")
			}
			action = i
		case "script":
			action = i
		}
	}
	if last < 0 {
		return -1, errors.New("请启用产品模板中的部署步骤")
	}
	if action >= 0 {
		if action != last {
			return -1, errors.New("安装必须是最后一个启用步骤，安装后检查请使用服务检查")
		}
		return last, nil
	}
	st := ProductStep{Name: "部署 " + svc.Name}
	if svc.SQLFile != "" {
		st.Type = "sqlTool"
		st.Config = contract.Document{"sqlFile": svc.SQLFile, "sqlVersion": svc.SQLVersion}
	} else {
		i := slices.IndexFunc(m.Scripts, func(sc ScriptEntry) bool { return sc.Service == svc.Name && sc.Action == "install" })
		if i < 0 {
			return -1, errors.New("请在模板或清单中提供服务的安装脚本")
		}
		st.Type = "script"
		st.Config = contract.Document{"scriptDigest": m.Scripts[i].SHA256}
	}
	tpl.Steps = append(tpl.Steps, st)
	return len(tpl.Steps) - 1, nil
}

// 产品模板没有环境编号。脚本来自版本包，主机由工程规划指定。
type bundledScript struct {
	Content string            `json:"scriptContent"`
	Digest  string            `json:"scriptDigest"`
	Type    string            `json:"scriptType"`
	User    string            `json:"execUser"`
	Params  map[string]string `json:"params"`
}

// 不把脚本正文复制到执行输入。模板与清单同时提供安装脚本时必须指向同一个摘要。
func (tpl *bundledTemplate) bindScript(i int, terminal bool, in bundledScript, m *ManifestV2, svc *ServiceSpec, visible map[string]ParamDefinition) error {
	typ := agentproto.CanonicalScriptType(in.Type)
	if typ != "" && typ != "shell" && typ != "python" {
		return errors.New("只支持 Shell 或 Python 脚本")
	}
	digest := strings.ToLower(in.Digest)
	if in.Content != "" {
		if strings.TrimSpace(in.Content) == "" || strings.ContainsRune(in.Content, 0) {
			return errors.New("脚本内容不能为空或包含空字符")
		}
		sum := agentproto.ScriptContentDigest(in.Content)
		if digest != "" && digest != sum {
			return errors.New("脚本内容与摘要不一致")
		}
		digest = sum
		if typ == "" {
			typ = "shell"
		}
	}
	st := &tpl.Steps[i]
	action := "prepare"
	if terminal {
		action = "install"
	}
	var sc *ScriptEntry
	name := fmt.Sprintf("%s-template-%d", svc.Name, i+1)
	conflict := false
	for j := range m.Scripts {
		candidate := &m.Scripts[j]
		conflict = conflict || candidate.Name == name
		if candidate.Service != svc.Name {
			continue
		}
		if terminal && candidate.Action == "prepare" && candidate.SHA256 == digest {
			return errors.New("安装脚本不能同时作为准备步骤")
		}
		if candidate.Action == "install" && (candidate.SHA256 == digest) != terminal {
			return errors.New("模板的最后一个脚本必须与清单中的安装脚本一致，不能重复安装")
		}
		if candidate.SHA256 == digest && candidate.Action == action {
			sc = candidate
		}
	}
	if sc == nil {
		if in.Content == "" || conflict {
			return errors.New("请提供本服务的脚本内容或已声明的安装脚本摘要，并避免使用模板自动生成的脚本名")
		}
		m.Scripts = append(m.Scripts, ScriptEntry{Name: name, Service: svc.Name, Type: typ, Action: action, Path: "art-" + svc.TemplateRef + "#" + st.Key, SHA256: digest, inline: in.Content})
		sc = &m.Scripts[len(m.Scripts)-1]
		probe := newScriptParams(m.Parameters)
		_, _ = probe.Write([]byte(sc.inline))
		sc.referenced = probe.used(typ)
	}
	kind := agentproto.CanonicalScriptType(sc.Type)
	if typ != "" && kind != typ {
		return errors.New("模板与版本脚本的语言不一致")
	}
	cfg := st.Config
	// 执行只引用版本脚本，模板摘要通过脚本摘要覆盖正文变化。
	delete(cfg, "scriptContent")
	cfg["scriptType"], cfg["scriptDigest"], cfg["scriptName"] = kind, sc.SHA256, sc.Name

	params := in.Params
	if params == nil {
		params = map[string]string{}
	}
	rules := ComputeScriptParamRules(*sc, m.Parameters)
	extra := false
	declare := func(k string) (string, string) {
		if scriptread.IsPlatformParam(k) {
			return "", ""
		}
		p, ok := visible[k]
		if !ok || p.IsSensitive() {
			return "", "脚本映射只能引用本服务可用的非敏感参数"
		}
		return "", ""
	}
	for _, k := range slices.Sorted(maps.Keys(visible)) {
		if _, ok := rules[k]; !ok || visible[k].IsSensitive() || !sc.uses(k) {
			continue
		}
		if _, ok := params[k]; !ok {
			params[k] = "${" + k + "}"
		}
	}
	for _, k := range slices.Sorted(maps.Keys(params)) {
		if scriptread.IsPlatformParam(k) || visible[k].IsSensitive() {
			return fmt.Errorf("不能改写平台或敏感参数 %s", k)
		}
		if _, _, msg := contract.ResolveScriptValue(params[k], false, declare); msg != "" {
			return fmt.Errorf("参数 %s 无效，%s", k, msg)
		}
		if _, ok := rules[k]; !ok {
			if len(sc.Params) > 0 {
				return fmt.Errorf("脚本没有声明参数 %s", k)
			}
			extra = true
			rules[k] = ""
		}
	}
	if len(rules) > agentproto.MaxScriptParams {
		return fmt.Errorf("脚本参数连同平台内置项不能超过 %d 项", agentproto.MaxScriptParams)
	}
	if len(params) > 0 {
		cfg["params"] = params
	}
	if extra {
		// 额外的映射名也必须进入节点登记规则。模板准备脚本只接收用到的值。
		var keys []string
		for k := range rules {
			if scriptread.IsPlatformParam(k) {
				continue
			}
			if _, mapped := params[k]; !mapped && !sc.uses(k) {
				continue
			}
			keys = append(keys, k)
		}
		slices.Sort(keys)
		sc.Params = keys
	}
	return nil
}

// RequiresHostPort 只检查会展开的表达式。脚本可以自行处理未设置的端口。
func (pv ProductVersion) RequiresHostPort(svc ServiceSpec, rollback bool) bool {
	const ref = "${HIOPS_PORT}"
	for _, check := range svc.Checks {
		if check.AppliesTo("host") && strings.Contains(check.Target, ref) {
			return true
		}
	}
	if !strings.Contains(string(svc.TemplateDoc), ref) {
		return false
	}
	in, err := svc.Rollout()
	if err != nil {
		return false
	}
	steps := in.Steps
	if rollback {
		sc := pv.ScriptForPlan(svc.Name, "rollback")
		if sc == nil {
			return false
		}
		steps = in.RollbackSteps(sc.Name)
	}
	for _, st := range steps {
		if st.Disable {
			continue
		}
		params, _ := st.Config["params"].(map[string]any)
		for _, value := range params {
			if s, ok := value.(string); ok && strings.Contains(s, ref) {
				return true
			}
		}
	}
	return false
}
