package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/store"
)

const maxOps = 64

// SaveTemplateStackOpsTx checks and replaces the commands and status checks of
// one template version. Read eligible parameters only after locking the template.
func SaveTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, env, actor string, cfg contract.StackOpsConfig) (contract.StackOpsConfig, error) {
	if err := contract.LockModelWrites(ctx, tx, env); err != nil {
		return cfg, err
	}
	var raw []byte
	var revision string
	if err := tx.QueryRowContext(ctx, "SELECT revision,parameters"+editableTemplateSQL, env, cfg.TemplateID, cfg.TemplateVersion).Scan(&revision, &raw); err != nil {
		return cfg, err
	}
	if strings.TrimSpace(cfg.Revision) == "" {
		return cfg, httpx.Reject(422, "缺少运维配置修订号，请重新读取后保存")
	}
	var params []contract.TemplateParam
	if json.Unmarshal(raw, &params) != nil {
		return cfg, ErrCheckConfig
	}
	if err := store.LockScripts(ctx, tx, env, true); err != nil {
		return cfg, err
	}
	current, err := editableStackOps(ctx, tx, env, cfg.TemplateID, cfg.TemplateVersion, revision)
	if err != nil {
		return cfg, err
	}
	if current.Revision != cfg.Revision {
		return cfg, httpx.ReleaseConflict("模板或运维配置已更新，请重新读取后保存")
	}
	scripts, err := scriptRegistry(ctx, tx, env, cfg, false)
	if err != nil {
		return cfg, err
	}
	d := opsDraft{params: params, scripts: scripts}
	d.commands(cfg.Commands)
	d.checks(cfg.StatusChecks)
	if err := d.fe.Err(); err != nil {
		return cfg, err
	}
	// 删除和写入分开执行，保证重用原 ID 的行不会和待删除的行争用唯一键。
	if _, err := tx.ExecContext(ctx, `WITH removed AS (
 DELETE FROM deploy_template_stack_checks WHERE environment_id=$1 AND template_id=$2 AND template_version=$3)
 DELETE FROM deploy_template_stack_commands WHERE environment_id=$1 AND template_id=$2 AND template_version=$3`, env, cfg.TemplateID, cfg.TemplateVersion); err != nil {
		return cfg, err
	}
	if len(cfg.Commands)+len(cfg.StatusChecks) > 0 {
		data, err := json.Marshal(cfg)
		if err != nil {
			return cfg, err
		}
		if _, err = tx.ExecContext(ctx, `WITH commands AS (
 INSERT INTO deploy_template_stack_commands
 (environment_id,id,template_id,template_version,command_name,script_id,param_mappings,timeout_seconds,exec_user,created_by,updated_by)
 SELECT $1,c->>'id',$2,$3,c->>'commandName',c->>'scriptId',c->'paramMappings',(c->>'timeoutSeconds')::int,c->>'execUser',$4,$4
 FROM jsonb_array_elements(nullif($5::jsonb->'commands','null')) c)
 INSERT INTO deploy_template_stack_checks
 (environment_id,id,template_id,template_version,name,check_type,config,timeout_seconds,created_by,updated_by)
 SELECT $1,c->>'id',$2,$3,c->>'name',c->>'checkType',c->'config',(c->>'timeoutSeconds')::int,$4,$4
 FROM jsonb_array_elements(nullif($5::jsonb->'statusChecks','null')) c`, env, cfg.TemplateID, cfg.TemplateVersion, actor, string(data)); err != nil {
			return cfg, err
		}
	}
	return editableStackOps(ctx, tx, env, cfg.TemplateID, cfg.TemplateVersion, revision)
}

// opsDraft fills in and checks the rows being saved. Every problem is reported
// on the field it belongs to.
type opsDraft struct {
	scripts map[string]registeredScript
	params  []contract.TemplateParam
	fe      httpx.FieldErrors
}

func (d *opsDraft) name(field, value string, seen map[string]bool) string {
	value = strings.TrimSpace(value)
	switch {
	case value == "" || utf8.RuneCountInString(value) > 64:
		d.fe.Add(field, "请填写名称，最多 64 个字符")
	case value == "." || value == ".." || strings.ContainsFunc(value, unicode.IsControl):
		d.fe.Add(field, "名称不能是 . 或 ..，也不能包含控制字符")
	case seen[value]:
		d.fe.Add(field, "名称不能重复")
	}
	seen[value] = true
	return value
}

func (d *opsDraft) timeout(field string, value *int, fallback, limit int) {
	if *value == 0 {
		*value = fallback
	}
	if *value < 1 || *value > limit {
		d.fe.Add(field, fmt.Sprintf("超时时间须在 1 至 %d 秒之间", limit))
	}
}

func (d *opsDraft) commands(rows []contract.StackOpsCommand) {
	if len(rows) > maxOps {
		d.fe.Add("commands", fmt.Sprintf("运维命令最多 %d 个", maxOps))
		return
	}
	values := map[string]string{"stackId": ""}
	for _, p := range d.params {
		if p.StackShared() {
			values[p.Key] = ""
		}
	}
	seen := map[string]bool{}
	for i := range rows {
		cmd := &rows[i]
		prefix := fmt.Sprintf("commands[%d]", i)
		if cmd.ID == "" {
			cmd.ID = store.UID()
		}
		cmd.CommandName = d.name(prefix+".commandName", cmd.CommandName, seen)
		d.timeout(prefix+".timeoutSeconds", &cmd.TimeoutSeconds, 300, 86400)
		script := d.script(prefix+".scriptId", cmd.ScriptID)
		if script == nil {
			continue
		}
		// A command always runs as the account registered with its script.
		cmd.ExecUser = script.User
		if script.User == "" {
			d.fe.Add(prefix+".scriptId", "脚本没有登记执行账号，不能作为运维命令，请先在脚本仓库绑定账号")
		}
		if cmd.ParamMappings == nil {
			cmd.ParamMappings = map[string]string{}
		}
		for _, problem := range ScriptParamProblems(script.Rules, cmd.ParamMappings, true) {
			d.fe.Add(prefix+".paramMappings."+problem.Field, problem.Message)
		}
		for _, key := range slices.Sorted(maps.Keys(cmd.ParamMappings)) {
			if _, problem := ExpandCommandParam(cmd.ParamMappings[key], values); problem != "" {
				d.fe.Add(prefix+".paramMappings."+key, problem)
			}
		}
	}
}

func (d *opsDraft) checks(rows []contract.StackOpsCheck) {
	if len(rows) > maxOps {
		d.fe.Add("statusChecks", fmt.Sprintf("状态检查最多 %d 项", maxOps))
		return
	}
	seen := map[string]bool{}
	for i := range rows {
		chk := &rows[i]
		prefix := fmt.Sprintf("statusChecks[%d]", i)
		if chk.ID == "" {
			chk.ID = store.UID()
		}
		chk.Name = d.name(prefix+".name", chk.Name, seen)
		d.timeout(prefix+".timeoutSeconds", &chk.TimeoutSeconds, 15, 120)
		if chk.CheckType == observe.CheckTypeScript {
			script := d.script(prefix+".config.scriptId", chk.Config.ScriptID)
			if script == nil {
				continue
			}
			args := chk.Config.ScriptArgs
			user := strings.TrimSpace(chk.Config.ExecuteUser)
			if script.User != "" {
				user = script.User
			}
			chk.Config = observe.CheckConfig{ScriptID: chk.Config.ScriptID, ExecuteUser: user, ScriptArgs: args,
				TargetHosts: chk.Config.TargetHosts, ExpectExitCode: chk.Config.ExpectExitCode}
			for _, problem := range ScriptParamProblems(script.Rules, args, false) {
				d.fe.Add(prefix+".config.scriptArgs."+problem.Field, problem.Message)
			}
		}
		def := checkDefinition(*chk)
		for _, problem := range observe.ValidateCheck(&def, false).List() {
			if strings.HasPrefix(problem.Field, "config.") || problem.Field == "checkType" {
				d.fe.Add(prefix+"."+problem.Field, problem.Message)
			}
		}
		chk.CheckType, chk.Config = def.CheckType, def.Config
		d.plainText(prefix+".config", chk.Config)
	}
}

var credentialHeader = regexp.MustCompile(`(?i)auth|cookie|token|secret|password|api-?key|session`)

// plainText refuses credentials: a template is exported and shown to readers.
func (d *opsDraft) plainText(prefix string, cfg observe.CheckConfig) {
	if u, err := url.Parse(cfg.URL); err == nil && u.User != nil {
		d.fe.Add(prefix+".url", "模板按明文保存，检查地址不能带账号或口令")
	}
	for name := range cfg.Headers {
		if credentialHeader.MatchString(name) {
			d.fe.Add(prefix+".headers", "模板按明文保存，请求头不能填写认证信息")
			return
		}
	}
}

type registeredScript struct {
	Status, User, Name, Kind, Digest string
	Revision                         int64
	Rules                            map[string]string
}

// 保存时报告每一处未登记的引用。执行时只取检查脚本，在本次事务内核对正文并锁定登记。
func scriptRegistry(ctx context.Context, tx *sql.Tx, env string, cfg contract.StackOpsConfig, checking bool) (map[string]registeredScript, error) {
	var ids []string
	if !checking && len(cfg.Commands) <= maxOps {
		for _, c := range cfg.Commands {
			ids = append(ids, c.ScriptID)
		}
	}
	if len(cfg.StatusChecks) <= maxOps {
		for _, c := range cfg.StatusChecks {
			if c.CheckType == observe.CheckTypeScript {
				ids = append(ids, c.Config.ScriptID)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	query := `SELECT coalesce(jsonb_object_agg(id,to_jsonb(r)-'id'),'{}') FROM (
 SELECT id,script_status AS status,execute_user AS "user",param_rules AS rules,
        script_name AS name,type AS kind,lower(sha256) AS digest,registry_revision AS revision
 FROM ops_scripts WHERE environment_id=$1 AND id=ANY($2::text[])`
	if checking {
		query += ` AND script_status='approved' AND registry_revision>0 AND content ~ '[^[:space:]]'
 AND lower(sha256)=encode(sha256(convert_to(content,'UTF8')),'hex') ORDER BY id FOR SHARE`
	}
	var data []byte
	if err := tx.QueryRowContext(ctx, query+") r", env, pq.Array(ids)).Scan(&data); err != nil {
		return nil, err
	}
	var scripts map[string]registeredScript
	if json.Unmarshal(data, &scripts) != nil {
		return nil, ErrCheckConfig
	}
	return scripts, nil
}

func (d *opsDraft) script(field, id string) *registeredScript {
	s, ok := d.scripts[id]
	switch {
	case id == "":
		d.fe.Add(field, "请选择脚本仓库里的已登记脚本")
	case !ok:
		d.fe.Add(field, "脚本不存在，请前往「运维作业 › 脚本仓库」新建并保存登记")
	case s.Status == "approved":
		return &s
	default:
		d.fe.Add(field, "脚本未处于已登记状态("+s.Status+")，请前往「运维作业 › 脚本仓库」保存登记")
	}
	return nil
}

// ScriptParamProblems compares the given values with the parameters a script
// declares, one problem per parameter. hiops-agent refuses a run whose values
// are not exactly the declared ones. With references, a value that holds a
// ${name} is not compared with its rule yet.
func ScriptParamProblems(rules, values map[string]string, references bool) []httpx.FieldError {
	var out []httpx.FieldError
	add := func(key, message string) { out = append(out, httpx.FieldError{Field: key, Message: message}) }
	for _, key := range slices.Sorted(maps.Keys(rules)) {
		value, given := values[key]
		re, err := agentproto.CompileScriptParamRule(key, rules[key])
		switch {
		case err != nil:
			add(key, "脚本登记的参数 "+key+" 无效，请先修改脚本登记")
		case !given:
			add(key, "请填写脚本登记的参数 "+key)
		case !agentproto.ValidScriptParamValue(value):
			add(key, "参数值最多 2048 字节，不能包含空字符")
		case !(references && strings.Contains(value, "${")) && !re.MatchString(value):
			add(key, "参数值不符合脚本登记的格式")
		}
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if _, ok := rules[key]; !ok {
			add(key, "脚本没有登记这个参数，请移除")
		}
	}
	return out
}

// 命令参数是固定值或单个引用。引用内容不再作为表达式解析。
func ExpandCommandParam(input string, values map[string]string) (string, string) {
	if !strings.Contains(input, "${") {
		return input, ""
	}
	key, start := strings.CutPrefix(input, "${")
	key, end := strings.CutSuffix(key, "}")
	if value, ok := values[key]; start && end && ok {
		return value, ""
	}
	return "", "请选择堆栈编号或单个共享参数，也可以填写固定值"
}
