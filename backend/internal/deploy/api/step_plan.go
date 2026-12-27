package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
)

// checkStepWrites is shared by create, update, import, save-as and component
// creation. Availability (e.g. live hosts) is still evaluated at deployment.
func (s *Service) checkStepWrites(w http.ResponseWriter, r *http.Request, actor string, steps []TemplateStep, defs []TemplateParam, component bool) bool {
	fields, err := s.stepWriteFields(r, steps, stepContext{component: component, definitions: defs, actor: actor})
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if len(fields) != 0 {
		httpx.FailFields(w, fields)
		return false
	}
	return true
}

// Inspection validates stored components without I/O against live script or
// connection registries. Expanding or saving them revalidates those bindings.
func (s *Service) stepWriteFields(r *http.Request, steps []TemplateStep, c stepContext) ([]httpx.FieldError, error) {
	if len(steps) == 0 {
		return nil, nil
	}
	if s.ExecutionService == nil || s.ExecutionService.Registry == nil {
		return []httpx.FieldError{{Field: "steps", Message: "执行内核未初始化"}}, nil
	}
	c.ctx = r.Context()
	known := map[string]bool{}
	for _, d := range s.ExecutionService.Registry.List() {
		known[d.Type] = listedStep(d)
	}
	var fields httpx.FieldErrors
	env := r.PathValue("environment")
	var databases map[string]bool
	for i := range steps {
		st := &steps[i]
		e := atStep(&fields, st, 0, i)
		if st.legacyCustom() {
			e.add("type", legacyCustomReason)
			continue
		}
		e.common()
		if repositorySource(st.Config) {
			if st.Type != "sendFile" || (st.flat && !st.fromStore) {
				e.config("repositoryFileId", "仓库文件只能写在文件分发步骤的 config 里")
				continue
			}
			if !validRepositoryPair(e) {
				continue
			}
		}
		if c.component && st.SourceComponent != nil {
			e.add("sourceComponent", "组件不能嵌套其他组件，请先移除来源引用")
		}
		st.Key = stepKey(*st, i)
		if !known[st.Type] {
			k := "type"
			if st.flat {
				k = "stepType"
			}
			if reason := conditionalStepReason(st.Type, false); reason != "" {
				e.add(k, reason)
			} else {
				e.add(k, fmt.Sprintf("步骤类型 %q 为空、停用或尚未支持，请从步骤库重新选择", st.Type))
			}
			continue
		}
		if hoststep.Fields(st.Type) != nil {
			c.actionInput(e, c.definitions)
			if _, set := st.Config["password"]; set || st.passwordRef != "" {
				switch {
				case c.component:
					e.config("password", "组件不能保存或复用口令，请插入普通模板后设置")
				case keyring.ValidateRequiredCredentialKey(s.ConfigCredentialKey) != nil:
					e.config("password", hoststep.MissingKey)
				}
			}
			continue
		}
		var err error
		switch st.Type {
		case execution.APICallType:
			s.prepareAPI(r, e, c, c.definitions, "")
		case "sqlTool":
			if !c.inspect && databases == nil {
				databases, err = databaseNames(c.ctx, s.ControlDB, env)
				if err != nil {
					return nil, err
				}
			}
			if st.checkSQLShape(st.Config, e) {
				raw, _ := json.Marshal(st.Config)
				prefix := e.path
				if !st.flatErrors() {
					prefix += ".config"
				}
				if c.inspect {
					step.ParseDatabaseScript(raw, prefix, e.label, &fields)
				} else {
					checkDatabaseStep(&fields, prefix, e.label, raw, databases)
				}
			}
		case "script", "sendFile":
			if st.Disable {
				continue
			}
			if !c.inspect && st.Type == "script" && st.Config["scriptId"] != nil && c.db == nil {
				c.db, c.app, err = s.OpenEnvDB(c.ctx, env)
				if err != nil {
					return nil, err
				}
			}
			_, err = c.hostInput(e)
			if err != nil {
				return nil, err
			}
		case "startStep":
			startStepInput(e)
		case "sleepStep":
			if !st.Disable {
				sleepStepInput(e)
			}
		case "containerDeploy":
			containerStepInput(e, false)
		}
	}
	checkStepKeys(&fields, steps, 0)
	return fields.List(), nil
}

func (st *TemplateStep) checkSQLShape(cfg map[string]any, e stepErrors) bool {
	// Additional connection fields are rejected by the D26 parser even in
	// disabled steps. Validate scalar types here for precise field locations.
	allowed := map[string]bool{}
	for _, f := range stepFields(st.Type) {
		allowed[f.Key] = true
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
	for key := range cfg {
		if !allowed[key] {
			e.config("connectionRef", "仅允许登记连接名称和数据库脚本字段")
			return false
		}
	}
	if path, _ := cfg["kittingFile"].(string); path != "" && !validKitPath(path) {
		e.config("kittingFile", "齐套文件须为相对路径")
		return false
	}
	return true
}

var versionParamRefRegex = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_.-]{0,127})\}$`)

func (c stepContext) resolveVersionSQLConfig(e stepErrors, src map[string]any) (map[string]any, bool) {
	cfg := maps.Clone(src)
	if cfg == nil {
		cfg = map[string]any{}
	}
	delete(cfg, "connectionUrl")
	delete(cfg, "username")
	delete(cfg, "password")
	delete(cfg, "paramSnapshotId")
	if rawRef, ok := cfg["connectionRef"].(string); ok {
		if m := versionParamRefRegex.FindStringSubmatch(strings.TrimSpace(rawRef)); m != nil {
			key := m[1]
			for _, p := range c.groupDefs {
				if p.Key == key && (p.Sensitive || p.rawSensitiveInvalid) {
					e.config("connectionRef", "数据库连接引用不能使用敏感模板参数")
					return nil, false
				}
			}
			var def *TemplateParam
			for i := range c.definitions {
				if c.definitions[i].Key == key {
					def = &c.definitions[i]
					break
				}
			}
			if def == nil || def.Sensitive || def.rawSensitiveInvalid || def.Type != ParamTypeString {
				e.config("connectionRef", "数据库连接引用只能使用已声明的非敏感文本参数")
				return nil, false
			}
			cfg["connectionRef"] = strings.TrimSpace(c.values[key])
		}
	}
	return cfg, true
}

type boundVersionSQL struct {
	VersionID string `json:"versionId"`
	SQLFile   string `json:"sqlFile"`
	SHA256    string `json:"sha256"`
}

func loadVersionSQLDigest(ctx context.Context, controlDB *sql.DB, versionID, sqlFile string) (string, string, error) {
	if controlDB == nil || strings.TrimSpace(versionID) == "" || strings.TrimSpace(sqlFile) == "" {
		return "", "来源产品版本中找不到有效的已登记 SQL 文件", nil
	}
	rows, err := controlDB.QueryContext(ctx, `SELECT lower(f.sha256), f.content
FROM delivery_version_files f
JOIN delivery_product_versions v ON v.id = f.version_id
WHERE f.version_id=$1 AND v.status='ready'
  AND f.kind='sql' AND ltrim(f.rel_path, '/')=ltrim($2, '/')
LIMIT 2`, versionID, sqlFile)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	var storedSHA, content string
	count := 0
	for rows.Next() {
		count++
		if count > 1 {
			return "", "来源产品版本中存在多个同名 SQL 文件，无法唯一确定", nil
		}
		if err := rows.Scan(&storedSHA, &content); err != nil {
			return "", "", err
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", err
	}
	if count != 1 {
		return "", "来源产品版本中找不到有效的已登记 SQL 文件", nil
	}
	sum := sha256.Sum256([]byte(content))
	actual := hex.EncodeToString(sum[:])
	if actual != storedSHA {
		return "", "来源产品版本 SQL 文件摘要校验失败", nil
	}
	return actual, "", nil
}

func (c stepContext) verifyVersionSQLFile(e stepErrors, cfg map[string]any) {
	sqlFile, _ := cfg["sqlFile"].(string)
	if strings.TrimSpace(sqlFile) == "" || c.sourceVersionID == "" || c.controlDB == nil {
		return
	}
	_, msg, err := loadVersionSQLDigest(c.ctx, c.controlDB, c.sourceVersionID, sqlFile)
	if err != nil {
		e.config("sqlFile", "无法核实来源产品版本中的已登记 SQL 文件")
		return
	}
	if msg != "" {
		e.config("sqlFile", msg)
	}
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

// Missing keys use the original template position, including disabled steps.
// Only the execution graph adds the member prefix, after resolving local keys.
func stepKey(st TemplateStep, index int) string {
	if st.Key != "" {
		return st.Key
	}
	return fmt.Sprintf("step-%d", index+1)
}

// OpenEnds lists the steps no other step in specs depends on, in order: what a
// later group member has to wait for.
func OpenEnds(specs []execution.StepSpec) []string {
	used := map[string]bool{}
	for _, sp := range specs {
		for _, d := range sp.DependsOn {
			used[d] = true
		}
	}
	var out []string
	for _, sp := range specs {
		if !used[sp.Key] {
			out = append(out, sp.Key)
		}
	}
	return out
}

func checkStepKeys(fields *httpx.FieldErrors, steps []TemplateStep, member int) {
	seen := map[string]bool{}
	for i := range steps {
		st := &steps[i]
		e := atStep(fields, st, member, i)
		key := stepKey(*st, i)
		if key != strings.TrimSpace(key) || seen[key] {
			e.add("key", "步骤标识不能重复或含首尾空格")
		}
		deps := map[string]bool{}
		for j, dep := range st.DependsOn {
			if !seen[dep] || deps[dep] {
				e.add(fmt.Sprintf("dependsOn[%d]", j), "请引用不重复的前序步骤")
			}
			deps[dep] = true
		}
		seen[key] = true
	}
}

// specs projects both stack and group members into the same execution input.
// Disabled steps stay in the template. Explicit dependents inherit their
// predecessors; a step without explicit dependencies waits for every open end
// so far, so after parallel branches it waits for all of them (P-05), and in a
// plain chain that is simply the previous enabled step.
func (c stepContext) specs(fields *httpx.FieldErrors, a *stepAvailability, tpl TemplateRecord, member int, prefix string, base []string) ([]execution.StepSpec, error) {
	checkStepKeys(fields, tpl.Steps, member)
	group := c.definitions
	c.groupDefs = group
	c.definitions = tpl.Parameters
	c.run = true
	c.env = a.envID
	if tpl.ReadOnly && tpl.SourceVersionID != "" {
		c.sourceVersionID = tpl.SourceVersionID
	} else {
		c.sourceVersionID = ""
	}
	var out []execution.StepSpec
	depsByKey := map[string][]string{}
	// tails holds the steps no later step depends on yet, in template order.
	tails := append([]string(nil), base...)
	for i := range tpl.Steps {
		st := &tpl.Steps[i]
		e := atStep(fields, st, member, i)
		// A disabled, supported draft can be skipped. A retired, unknown
		// or unrepresentable step cannot silently disappear from a run.
		if st.legacyCustom() {
			e.add("type", legacyCustomReason)
			continue
		}
		if !a.supported[st.Type] {
			a.checkStep(fields, member, i, st.Type, nil)
			continue
		}
		e.common()
		local := stepKey(*st, i)
		deps := append([]string(nil), tails...)
		if len(st.DependsOn) > 0 {
			deps = nil
			seen := map[string]bool{}
			for _, ref := range st.DependsOn {
				for _, k := range depsByKey[ref] {
					if !seen[k] {
						deps = append(deps, k)
						seen[k] = true
					}
				}
			}
		}
		if st.Disable {
			depsByKey[local] = deps
			continue
		}
		if repositorySource(st.Config) && (tpl.storedApp == "" || tpl.storedApp != c.app || tpl.ReadOnly || tpl.SourceVersionID != "" || st.Type != "sendFile") {
			e.config("repositoryFileId", "仓库文件仅适用于本应用的普通模板文件分发步骤")
			continue
		}
		var raw json.RawMessage
		var err error
		typ := st.Type
		if typ == "sqlTool" {
			cfg := st.Config
			if c.sourceVersionID != "" {
				resolved, ok := c.resolveVersionSQLConfig(e, cfg)
				if !ok {
					continue
				}
				cfg = resolved
			}
			raw, err = json.Marshal(cfg)
			if err != nil {
				return nil, err
			}
			if (st.flat || !legacyDatabaseStep(raw)) && !st.checkSQLShape(cfg, e) {
				continue
			}
			a.checkStep(fields, member, i, typ, raw)
			if c.sourceVersionID != "" {
				c.verifyVersionSQLFile(e, cfg)
			}
		} else {
			raw, err = json.Marshal(st.Config)
			if err != nil {
				return nil, err
			}
			a.checkStep(fields, member, i, typ, raw)
		}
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
			raw = startStepInput(e)
		case "sleepStep":
			raw = sleepStepInput(e)
		case "containerDeploy":
			if a.byType[typ].Available {
				raw = containerStepInput(e, true)
			}
		}
		if hoststep.Fields(typ) != nil {
			raw = nil
			if a.byType[typ].Available {
				raw, err = c.prepareHost(e, group, tpl, prefix, local)
				if err != nil {
					return nil, err
				}
			}
		}
		name := st.Name
		if member > 0 {
			name = tpl.Name + "/" + name
		}
		sk := prefix + local
		out = append(out, execution.StepSpec{Key: sk, Name: name, ExecutorType: typ, PreparedHostAction: hoststep.Fields(typ) != nil && raw != nil, DependsOn: deps, Input: raw, Policy: st.Policy})
		tails = slices.DeleteFunc(tails, func(k string) bool { return slices.Contains(deps, k) })
		tails = append(tails, sk)
		depsByKey[local] = []string{sk}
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
func (c stepContext) actionInput(e stepErrors, group []TemplateParam) (contract.Document, []string) {
	st := e.st
	resolve := func(key string) (string, bool) {
		if c.component {
			return "/reference", true
		}
		for _, p := range group {
			if p.Key == key && (p.Sensitive || p.rawSensitiveInvalid) {
				return "", false
			}
		}
		for _, p := range c.definitions {
			if p.Key != key || p.Sensitive || p.rawSensitiveInvalid || (p.Type != ParamTypeString && p.Type != ParamTypeHost) {
				continue
			}
			if !c.run {
				if p.Type == ParamTypeHost {
					return "host", true
				}
				return "/reference", true
			}
			val := c.values[key]
			if p.Type == ParamTypeHost && !contract.ValidCloudComputeID(val) {
				return "", false
			}
			if c.apiParams != nil {
				c.apiParams[key] = true
			}
			return val, val != ""
		}
		return "", false
	}
	if _, marker := st.Config["passwordSet"]; marker {
		e.config("password", "请重新设置口令，保留原口令须同一模板、来源版本、当前修订、步骤、账号及主机")
	}
	if st.Policy.TimeoutSeconds > 9999 {
		e.add("policy.timeoutSeconds", "签名脚本执行超时不能超过 9999 秒")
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
				if _, err := step.CompileRegisteredAction(point); err != nil {
					e.add("type", "该主机操作无法编译，请检查字段和总长度")
				}
			}
		}
	}
	return point, hosts
}

func (c stepContext) prepareHost(e stepErrors, group []TemplateParam, tpl TemplateRecord, prefix, local string) (json.RawMessage, error) {
	st := e.st
	if tpl.storedApp != c.app || tpl.ID == "" || tpl.Version == "" || tpl.Revision == "" {
		e.add("type", "无法确认当前环境模板的固定版本")
		return nil, nil
	}
	point, hosts := c.actionInput(e, group)
	if e.fields.Any() || len(hosts) == 0 {
		return nil, nil
	}
	script, err := step.CompileRegisteredAction(point)
	if err != nil {
		e.add("type", "主机操作编译失败，请检查行数和总长度")
		return nil, nil
	}
	legacyScript, err := step.CompileLegacyRegisteredAction(point)
	if err != nil {
		e.add("type", "主机操作编译失败，请检查行数和总长度")
		return nil, nil
	}
	p := hoststep.Plan{Env: c.env, App: c.app, Actor: c.actor, TokenID: c.tokenID, Confirm: c.confirm, Step: prefix + local, Kind: st.Type,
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
	if err := hostaction.Prepare(c.ctx, c.db, &p, script, legacyScript); err != nil {
		e.config("hosts", err.Error())
		return nil, nil
	}
	return json.Marshal(p)
}
