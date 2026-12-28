package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/observe"
)

const maxOps = 64

// SaveTemplateStackOpsTx checks and replaces the commands and status checks of
// one template version. params are the template parameters a command may use.
func SaveTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, app, actor string, cfg contract.StackOpsConfig, params []string) (contract.StackOpsConfig, error) {
	if err := contract.LockModelWrites(ctx, tx); err != nil {
		return cfg, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))`, "basic-script:"+app); err != nil {
		return cfg, err
	}
	d := opsDraft{ctx: ctx, tx: tx, app: app, params: params}
	if err := d.commands(cfg.Commands); err != nil {
		return cfg, err
	}
	if err := d.checks(cfg.StatusChecks); err != nil {
		return cfg, err
	}
	if err := d.fe.Err(); err != nil {
		return cfg, err
	}
	for _, table := range []string{"deploy_template_stack_commands", "deploy_template_stack_checks"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE app_id=$1 AND template_id=$2 AND template_version=$3`, app, cfg.TemplateID, cfg.TemplateVersion); err != nil {
			return cfg, err
		}
	}
	for _, cmd := range cfg.Commands {
		mappings, _ := json.Marshal(cmd.ParamMappings)
		if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_template_stack_commands
 (id,app_id,template_id,template_version,command_name,script_id,script_name,param_mappings,timeout_seconds,exec_user,created_by,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9,$10,$11,$11)`,
			cmd.ID, app, cfg.TemplateID, cfg.TemplateVersion, cmd.CommandName, cmd.ScriptID, cmd.ScriptName, string(mappings), cmd.TimeoutSeconds, cmd.ExecUser, actor); err != nil {
			return cfg, err
		}
	}
	for _, chk := range cfg.StatusChecks {
		config, _ := json.Marshal(chk.Config)
		if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_template_stack_checks
 (id,app_id,template_id,template_version,name,check_type,config,timeout_seconds,created_by,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8,$9,$9)`,
			chk.ID, app, cfg.TemplateID, cfg.TemplateVersion, chk.Name, chk.CheckType, string(config), chk.TimeoutSeconds, actor); err != nil {
			return cfg, err
		}
	}
	return GetTemplateStackOpsTx(ctx, tx, app, cfg.TemplateID, cfg.TemplateVersion)
}

// opsDraft fills in and checks the rows being saved. Every problem is reported
// on the field it belongs to.
type opsDraft struct {
	ctx    context.Context
	tx     *sql.Tx
	app    string
	params []string
	fe     httpx.FieldErrors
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

func (d *opsDraft) commands(rows []contract.StackOpsCommand) error {
	if len(rows) > maxOps {
		d.fe.Add("commands", fmt.Sprintf("运维命令最多 %d 个", maxOps))
		return nil
	}
	values := map[string]string{"stackId": ""}
	for _, key := range d.params {
		values[key] = ""
	}
	seen := map[string]bool{}
	for i := range rows {
		cmd := &rows[i]
		prefix := fmt.Sprintf("commands[%d]", i)
		if cmd.ID == "" {
			cmd.ID = contract.UUID()
		}
		cmd.CommandName = d.name(prefix+".commandName", cmd.CommandName, seen)
		d.timeout(prefix+".timeoutSeconds", &cmd.TimeoutSeconds, 300, 86400)
		script, err := d.script(prefix+".scriptId", cmd.ScriptID)
		if err != nil {
			return err
		}
		if script == nil {
			continue
		}
		// A command always runs as the account registered with its script.
		cmd.ScriptName, cmd.ExecUser = script.name, script.user
		if script.user == "" {
			d.fe.Add(prefix+".scriptId", "脚本没有登记执行账号，不能作为运维命令，请先在脚本仓库绑定账号")
		}
		if cmd.ParamMappings == nil {
			cmd.ParamMappings = map[string]string{}
		}
		for _, problem := range ScriptParamProblems(script.rules, cmd.ParamMappings, true) {
			d.fe.Add(prefix+".paramMappings."+problem.Field, problem.Message)
		}
		for _, key := range slices.Sorted(maps.Keys(cmd.ParamMappings)) {
			if _, problem := ExpandCommandParam(cmd.ParamMappings[key], values); problem != "" {
				d.fe.Add(prefix+".paramMappings."+key, problem)
			}
		}
	}
	return nil
}

func (d *opsDraft) checks(rows []contract.StackOpsCheck) error {
	if len(rows) > maxOps {
		d.fe.Add("statusChecks", fmt.Sprintf("状态检查最多 %d 项", maxOps))
		return nil
	}
	seen := map[string]bool{}
	for i := range rows {
		chk := &rows[i]
		prefix := fmt.Sprintf("statusChecks[%d]", i)
		if chk.ID == "" {
			chk.ID = contract.UUID()
		}
		chk.Name = d.name(prefix+".name", chk.Name, seen)
		d.timeout(prefix+".timeoutSeconds", &chk.TimeoutSeconds, 15, 120)
		if chk.CheckType == observe.CheckTypeScript {
			script, err := d.script(prefix+".config.scriptId", chk.Config.ScriptID)
			if err != nil {
				return err
			}
			if script == nil {
				continue
			}
			args := chk.Config.ScriptArgs
			user := strings.TrimSpace(chk.Config.ExecuteUser)
			if script.user != "" {
				user = script.user
			}
			chk.Config = observe.CheckConfig{ScriptID: chk.Config.ScriptID, ExecuteUser: user, ScriptArgs: args,
				TargetHosts: chk.Config.TargetHosts, ExpectExitCode: chk.Config.ExpectExitCode}
			for _, problem := range ScriptParamProblems(script.rules, args, false) {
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
	return nil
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

func (d *opsDraft) script(field, id string) (*registeredScript, error) {
	if id == "" {
		d.fe.Add(field, "请选择脚本仓库里的已登记脚本")
		return nil, nil
	}
	s, err := readScript(d.ctx, d.tx, d.app, id)
	if err != nil {
		return nil, err
	}
	switch s.status {
	case "approved":
		return &s, nil
	case "missing":
		d.fe.Add(field, "脚本不存在，请前往「运维作业 › 脚本仓库」新建并保存登记")
	default:
		d.fe.Add(field, "脚本未处于已登记状态("+s.status+")，请前往「运维作业 › 脚本仓库」保存登记")
	}
	return nil, nil
}

type registeredScript struct {
	status, name, user string
	rules              map[string]string
}

func readScript(ctx context.Context, tx *sql.Tx, app, id string) (registeredScript, error) {
	var s registeredScript
	var rules []byte
	err := tx.QueryRowContext(ctx, `SELECT coalesce(script_name,''), coalesce(script_status,''), coalesce(execute_user,''), coalesce(param_rules,'{}'::jsonb)
 FROM ops_scripts WHERE appid=$1 AND id=$2`, app, id).Scan(&s.name, &s.status, &s.user, &rules)
	if errors.Is(err, sql.ErrNoRows) {
		return registeredScript{status: "missing"}, nil
	}
	if err != nil {
		return s, err
	}
	s.status = normalizeStackScriptStatus(s.status)
	return s, json.Unmarshal(rules, &s.rules)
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
		re, err := regexp.Compile("^(?:" + rules[key] + ")$")
		switch {
		case !validCheckKey(key) || err != nil:
			add(key, "脚本登记的参数 "+key+" 无效，请先修改脚本登记")
		case !given:
			add(key, "请填写脚本登记的参数 "+key)
		case len(value) > 2048 || strings.ContainsRune(value, 0):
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

var commandReference = regexp.MustCompile(`\$\{[^}]*\}?`)

// ExpandCommandParam replaces the ${name} references of one command parameter.
func ExpandCommandParam(expr string, values map[string]string) (string, string) {
	problem := ""
	out := commandReference.ReplaceAllStringFunc(expr, func(ref string) string {
		value, ok := values[strings.TrimSuffix(strings.TrimPrefix(ref, "${"), "}")]
		if !ok || !strings.HasSuffix(ref, "}") {
			problem = "参数值只能引用 ${stackId} 和模板里非敏感、非主机类型的参数"
		}
		return value
	})
	return out, problem
}
