package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
)

// stepWriteFields checks steps that are saved or copied into a template.
// Availability (e.g. live hosts) is still evaluated at deployment.
func (s *Service) stepWriteFields(r *http.Request, steps []TemplateStep, c stepContext) ([]httpx.FieldError, error) {
	if len(steps) == 0 {
		return nil, nil
	}
	if s.ExecutionService == nil || s.ExecutionService.Registry == nil {
		return []httpx.FieldError{{Field: "steps", Message: "执行内核未初始化"}}, nil
	}
	fillStepKeys(steps)
	c.ctx = r.Context()
	known := map[string]bool{}
	for _, d := range s.ExecutionService.Registry.List() {
		known[d.Type] = listedStep(d)
	}
	var fields httpx.FieldErrors
	env := r.PathValue("environment")
	c.env = env
	var databases map[string]bool
	seenKeys := make(map[string]bool, len(steps))
	for i := range steps {
		st := &steps[i]
		e := atStep(&fields, st, 0, i)
		contract.CheckStep(seenKeys, st.Key, st.DependsOn, st.Policy, e.add)
		e.common()
		if c.component && st.SourceComponent != nil {
			e.add("sourceComponent", "组件不能嵌套其他组件，请先移除来源引用")
		}
		if !known[st.Type] {
			if reason := conditionalStepReason(st.Type, false); reason != "" {
				e.add("type", reason)
			} else {
				e.add("type", fmt.Sprintf("步骤类型 %q 为空、停用或尚未支持，请从步骤库重新选择", st.Type))
			}
			continue
		}
		if hoststep.Fields(st.Type) != nil {
			c.actionInput(e)
			if _, set := st.Config["password"]; set || st.passwordRef != "" {
				switch {
				case c.component:
					e.config("password", "组件不能保存或复用口令，请插入普通模板后设置")
				case keyring.ValidateRequiredCredentialKey(s.CredentialKey) != nil:
					e.config("password", hoststep.MissingKey)
				}
			}
			continue
		}
		var err error
		switch st.Type {
		case execution.APICallType:
			s.prepareAPI(r, e, c, "")
		case "sqlTool":
			cfg := c.databaseInput(e)
			if cfg == nil {
				continue
			}
			if databases == nil {
				databases, err = databaseNames(c.ctx, s.DB, env)
				if err != nil {
					return nil, err
				}
			}
			raw, _ := json.Marshal(cfg)
			checkDatabaseStep(&fields, e.path+".config", e.label, raw, databases)
		case "script", "sendFile":
			if st.Disable {
				continue
			}
			if st.Type == "script" && st.Config["scriptId"] != nil && c.db == nil {
				c.db, err = s.OpenEnvDB(c.ctx, env)
				if err != nil {
					return nil, err
				}
			}
			_, err = c.hostInput(e)
			if err != nil {
				return nil, err
			}
		case "sleepStep":
			if !st.Disable {
				sleepStepInput(e)
			}
		case "containerDeploy":
			containerStepInput(e)
		}
	}
	extra, err := s.configWriteFields(r, steps, c)
	return append(fields.List(), extra...), err
}

// databaseInput 只在部署前展开连接名。模板仍保存引用，凭据始终留在环境中。
func (c stepContext) databaseInput(e stepErrors) map[string]any {
	st := e.st
	if !st.checkSQLShape(e) {
		return nil
	}
	name, _ := st.Config["connectionRef"].(string)
	ref := contract.ParamReference.FindStringSubmatch(name)
	if ref == nil {
		if st.Config == nil {
			return map[string]any{}
		}
		return st.Config
	}
	key := ref[1]
	value, ok := c.scalarParam(key)
	if !ok || !c.component && c.definitions[key].Type != contract.ParamTypeString {
		e.config("connectionRef", "请引用已声明并有值的非敏感文本参数")
		return nil
	}
	if !c.run {
		// 保存草稿时尚未选择目标连接，文件、正文和版本也要检查。
		var script step.DatabaseScript
		if e.decode(&script) {
			script.CheckSource(e.config)
		}
		return nil
	}
	cfg := maps.Clone(st.Config)
	cfg["connectionRef"] = value
	return cfg
}

func (st *TemplateStep) checkSQLShape(e stepErrors) bool {
	cfg := st.Config
	// Validate scalar types here for precise field locations.
	for _, f := range stepFields(st.Type) {
		v, ok := cfg[f.Key]
		if !ok {
			continue
		}
		switch f.Type {
		case "string":
			if _, ok := v.(string); !ok {
				e.config(f.Key, "请输入文本")
				return false
			}
		case "integer":
			var n int
			b, _ := json.Marshal(v)
			if v == nil || json.Unmarshal(b, &n) != nil {
				e.config(f.Key, "请输入整数秒数")
				return false
			}
		case "boolean":
			if _, ok := v.(bool); !ok {
				e.config(f.Key, "请选择是或否")
				return false
			}
		case "replacements":
			rows, ok := v.([]any)
			if !ok {
				e.config(f.Key, "请填写替换键值行")
				return false
			}
			for i, row := range rows {
				m, ok := row.(map[string]any)
				if !ok {
					e.config(fmt.Sprintf("replace[%d]", i), "请填写替换键值行")
					return false
				}
				for _, key := range []string{"key", "value"} {
					if _, ok := m[key].(string); !ok {
						e.config(fmt.Sprintf("replace[%d].%s", i, key), "请输入文本")
						return false
					}
				}
			}
		}
	}
	if path, _ := cfg["kittingFile"].(string); path != "" && !sqlfiles.ValidKittingPath(path) {
		e.config("kittingFile", "请选择齐套目录中的相对 SQL 路径")
		return false
	}
	return true
}

func (c stepContext) hostInput(e stepErrors) (json.RawMessage, error) {
	var out map[string]any
	var err error
	if e.st.Type == "script" {
		out, err = c.script(e)
	} else {
		out, err = c.file(e)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

// fillStepKeys gives every step without a key one from its position.
func fillStepKeys(steps []TemplateStep) {
	for i := range steps {
		if steps[i].Key == "" {
			steps[i].Key = fmt.Sprintf("step-%d", i+1)
		}
	}
}

// specs 将普通模板和组合中的每个模板转换成执行步骤。
func (c stepContext) specs(fields *httpx.FieldErrors, a *stepAvailability, tpl TemplateRecord, member int, prefix string, graph *contract.StepGraph) ([]execution.StepSpec, error) {
	// Templates that came with a product version are not checked when they are saved.
	seenKeys := make(map[string]bool, len(tpl.Steps))
	c.env = a.envID
	var out []execution.StepSpec
	for i := range tpl.Steps {
		st := &tpl.Steps[i]
		e := atStep(fields, st, member, i)
		contract.CheckStep(seenKeys, st.Key, st.DependsOn, st.Policy, e.add)
		// A disabled, supported draft can be skipped. A retired, unknown
		// or unrepresentable step cannot silently disappear from a run.
		if !a.supported[st.Type] {
			a.checkStep(fields, member, i, st.Type, nil)
			continue
		}
		e.common()
		sk := prefix + st.Key
		deps := graph.Add(st.Key, sk, st.DependsOn, st.Disable)
		if st.Disable {
			continue
		}
		typ := st.Type
		cfg := st.Config
		if typ == "sqlTool" {
			cfg = c.databaseInput(e)
			if cfg == nil {
				continue
			}
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			return nil, err
		}
		a.checkStep(fields, member, i, typ, raw)
		switch typ {
		case execution.APICallType:
			raw = nil // only prepareAPISpecs can populate a sealed request
		case "script", "sendFile":
			if a.byType[typ].Available {
				raw, err = c.hostInput(e)
				if err != nil {
					return nil, err
				}
			}
		case "startStep":
			raw = json.RawMessage("{}")
		case "sleepStep":
			raw = sleepStepInput(e)
		case "containerDeploy":
			if a.byType[typ].Available {
				raw = containerStepInput(e)
			}
		}
		if hoststep.Fields(typ) != nil {
			raw = nil
			if a.byType[typ].Available {
				raw, err = c.prepareHost(e, tpl, prefix)
				if err != nil {
					return nil, err
				}
			}
		}
		name := st.Name
		if member > 0 {
			name = tpl.Name + "/" + name
		}
		out = append(out, execution.StepSpec{Key: sk, Name: name, ExecutorType: typ, PreparedHostAction: hoststep.Fields(typ) != nil && raw != nil, DependsOn: deps, Input: raw, Policy: st.Policy})

	}
	if len(out) == 0 && !fields.Any() {
		key := "steps"
		if member > 0 {
			key = fmt.Sprintf("members[%d].steps", member-1)
		}
		fields.Add(key, "模板未包含已启用的步骤，不能创建部署堆栈")
	}
	return out, nil
}

// Resolve declared, non-sensitive values once. A host parameter in a path
// must identify a single host. A sibling's sensitive declaration wins.
func (c stepContext) actionInput(e stepErrors) (contract.Document, []string) {
	st := e.st
	resolve := func(key string) (string, bool) {
		if c.component {
			return "/reference", true
		}
		p := c.definitions[key]
		if p.Sensitive || (p.Type != contract.ParamTypeString && p.Type != contract.ParamTypeHost) {
			return "", false
		}
		if !c.run {
			if p.Type == contract.ParamTypeHost {
				return "host", true
			}
			return "/reference", true
		}
		val := c.values[key]
		if p.Type == contract.ParamTypeHost && !contract.ValidCloudComputeID(val) {
			return "", false
		}
		c.sealedParams[key] = true
		return val, val != ""
	}
	if _, marker := st.Config["passwordSet"]; marker {
		e.config("password", "请重新设置口令，保留原口令须同一模板、来源版本、当前修订、步骤、账号及主机")
	}
	if st.Policy.TimeoutSeconds > agentproto.MaxOperationTimeoutSeconds {
		e.add("policy.timeoutSeconds", fmt.Sprintf("签名脚本执行超时不能超过 %d 秒", agentproto.MaxOperationTimeoutSeconds))
	}
	if st.Policy.RetryCount != 0 {
		e.add("policy.retryCount", "主机文件或账号操作不能自动重发")
	}
	if st.Policy.FailureTolerancePercent != 0 {
		e.add("policy.failureTolerancePercent", "主机操作需逐台核对，不能设置失败容忍比例")
	}
	hosts := c.hosts(e, st.Config["hosts"])
	point := hostaction.Input(st.Type, st.Config, st.passwordRef != "", resolve, e.config)
	if !e.fields.Any() && point != nil {
		// Validation of a reference does not invent a host. Compile after
		// resolution or for an already concrete selection.
		if len(hosts) > 0 {
			list := make([]any, len(hosts))
			for i, h := range hosts {
				list[i] = h
			}
			point["hosts"] = list
			if !c.run {
				if _, err := step.CompileRegisteredAction(st.Type, point); err != nil {
					e.add("type", "该主机操作无法编译，请检查字段和总长度")
				}
			}
		}
	}
	return point, hosts
}

func (c stepContext) prepareHost(e stepErrors, tpl TemplateRecord, prefix string) (json.RawMessage, error) {
	st := e.st
	if tpl.ID == "" || tpl.Version == "" || tpl.Revision == "" {
		e.add("type", "无法确认当前环境模板的固定版本")
		return nil, nil
	}
	point, hosts := c.actionInput(e)
	if e.fields.Any() || len(hosts) == 0 {
		return nil, nil
	}
	script, err := step.CompileRegisteredAction(st.Type, point)
	if err != nil {
		e.add("type", "主机操作编译失败，请检查行数和总长度")
		return nil, nil
	}
	p := hoststep.Plan{Env: c.env, Actor: c.actor, TokenID: c.tokenID, Confirm: c.confirm, Step: prefix + st.Key, Kind: st.Type,
		Template: tpl.ID, Version: tpl.Version, TemplateRevision: tpl.Revision, Member: strings.TrimSuffix(prefix, ":"),
		User: point.String("execUser"), Timeout: st.Policy.TimeoutSeconds, Hosts: hosts}
	if p.Timeout == 0 {
		p.Timeout = 300
	}
	if st.passwordRef != "" {
		digest := stepDigest(*st)
		p.CredentialOwner = PasswordOwner(c.env, tpl.ID, digest)
		err := c.db.QueryRowContext(c.ctx, `SELECT sealed FROM deploy_template_passwords WHERE id=$1 AND template_id=$2 AND step_digest=$3`, st.passwordRef, tpl.ID, digest).Scan(&p.Password)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if keyring.ValidateRequiredCredentialKey(c.key) != nil || err != nil {
			e.config("password", "原口令不可用，请核对密钥并重新设置")
			return nil, nil
		}
	}
	if err := hostaction.Prepare(c.ctx, c.db, &p, script); err != nil {
		e.config("hosts", err.Error())
		return nil, nil
	}
	return json.Marshal(p)
}
