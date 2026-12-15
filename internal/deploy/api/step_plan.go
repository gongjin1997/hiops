package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/httpx"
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
	env := r.PathValue("project")
	var databases map[string]bool
	for i := range steps {
		st := &steps[i]
		e := atStep(&fields, st, 0, i)
		e.common()
		if repositorySource(st.Config) {
			if st.Type != "sendFile" || c.component || st.SourceComponent != nil || (st.flat && !st.fromStore) {
				e.config("repositoryFileId", "仓库文件仅适用于普通模板文件分发步骤的 config")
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
			e.add(k, fmt.Sprintf("步骤类型 %q 为空、停用或尚未支持，请从步骤库重新选择", st.Type))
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
			if st.checkSQLShape(e) {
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

func (st *TemplateStep) checkSQLShape(e stepErrors) bool {
	// Additional connection fields are rejected by the D26 parser even in
	// disabled steps. Validate scalar types here for precise field locations.
	allowed := map[string]bool{}
	for _, f := range stepFields(st.Type) {
		allowed[f.Key] = true
		v, ok := st.Config[f.Key]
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
	for key := range st.Config {
		if !allowed[key] {
			e.config("connectionRef", "仅允许登记连接名称和数据库脚本字段")
			return false
		}
	}
	if path, _ := st.Config["kittingFile"].(string); path != "" && !validKitPath(path) {
		e.config("kittingFile", "齐套文件须为相对路径")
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

// Missing keys use the original template position, including disabled steps.
// Only the execution graph adds the member prefix, after resolving local keys.
func stepKey(st TemplateStep, index int) string {
	if st.Key != "" {
		return st.Key
	}
	return fmt.Sprintf("step-%d", index+1)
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
// predecessors; implicit order simply follows the previous enabled step.
func (c stepContext) specs(fields *httpx.FieldErrors, a *stepAvailability, tpl TemplateRecord, member int, prefix string, base []string) ([]execution.StepSpec, error) {
	checkStepKeys(fields, tpl.Steps, member)
	c.definitions = tpl.Parameters
	c.run = true
	c.env = a.envID
	var out []execution.StepSpec
	depsByKey := map[string][]string{}
	previous := base
	for i := range tpl.Steps {
		st := &tpl.Steps[i]
		e := atStep(fields, st, member, i)
		e.common()
		local := stepKey(*st, i)
		deps := previous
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
		raw, err := json.Marshal(st.Config)
		if err != nil {
			return nil, err
		}
		typ := st.Type
		if typ == "sqlTool" && (st.flat || !legacyDatabaseStep(raw)) && !st.checkSQLShape(e) {
			continue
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
			raw = startStepInput(e)
		case "sleepStep":
			raw = sleepStepInput(e)
		case "containerDeploy":
			if a.byType[typ].Available {
				raw = containerStepInput(e, true)
			}
		}
		name := st.Name
		if member > 0 {
			name = tpl.Name + "/" + name
		}
		sk := prefix + local
		out = append(out, execution.StepSpec{Key: sk, Name: name, ExecutorType: typ, DependsOn: deps, Input: raw, Policy: st.Policy})
		previous = []string{sk}
		depsByKey[local] = previous
	}
	if len(out) == 0 {
		key := "steps"
		if member > 0 {
			key = fmt.Sprintf("members[%d].steps", member-1)
		}
		fields.Add(key, "模板未包含已启用的步骤，不能创建部署堆栈")
	}
	return out, nil
}
