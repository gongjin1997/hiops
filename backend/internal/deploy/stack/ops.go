package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/observe"
)

// GetTemplateStackOpsTx reads the "堆栈运维" commands and status checks for a
// deployment template version, annotating each command with its script status.
func GetTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, app, templateID, templateVersion string) (contract.StackOpsConfig, error) {
	cfg := contract.StackOpsConfig{
		TemplateID:      templateID,
		TemplateVersion: templateVersion,
		Commands:        []contract.StackOpsCommand{},
		StatusChecks:    []contract.StackOpsCheck{},
	}
	cmdRows, err := tx.QueryContext(ctx, `SELECT c.id,c.command_name,c.script_id,coalesce(s.script_name,''),s.script_status,s.id IS NOT NULL,
 c.param_mappings,c.timeout_seconds,c.exec_user,c.updated_at
 FROM deploy_template_stack_commands c LEFT JOIN ops_scripts s ON s.appid=c.app_id AND s.id=c.script_id
 WHERE c.app_id=$1 AND c.template_id=$2 AND c.template_version=$3
 ORDER BY c.command_name,c.id`, app, templateID, templateVersion)
	if err != nil {
		return cfg, err
	}
	for cmdRows.Next() {
		var item contract.StackOpsCommand
		var mappingsRaw []byte
		var updatedAt time.Time
		var status sql.NullString
		var registered bool
		item.TemplateID = templateID
		item.TemplateVersion = templateVersion
		if err := cmdRows.Scan(&item.ID, &item.CommandName, &item.ScriptID, &item.ScriptName, &status, &registered, &mappingsRaw, &item.TimeoutSeconds, &item.ExecUser, &updatedAt); err != nil {
			cmdRows.Close()
			return cfg, err
		}
		item.ScriptStatus = "missing"
		if registered {
			item.ScriptStatus = normalizeStackScriptStatus(status.String)
		}
		if json.Unmarshal(mappingsRaw, &item.ParamMappings) != nil || item.ParamMappings == nil {
			cmdRows.Close()
			return cfg, ErrCheckConfig
		}
		item.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
		cfg.Commands = append(cfg.Commands, item)
	}
	if err := cmdRows.Err(); err != nil {
		cmdRows.Close()
		return cfg, err
	}
	cmdRows.Close()

	chkRows, err := tx.QueryContext(ctx, `SELECT id, name, check_type, config, timeout_seconds, updated_at
 FROM deploy_template_stack_checks
 WHERE app_id=$1 AND template_id=$2 AND template_version=$3
 ORDER BY name, id`, app, templateID, templateVersion)
	if err != nil {
		return cfg, err
	}
	defer chkRows.Close()
	for chkRows.Next() {
		var item contract.StackOpsCheck
		var rawCfg []byte
		var updatedAt time.Time
		item.TemplateID = templateID
		item.TemplateVersion = templateVersion
		if err := chkRows.Scan(&item.ID, &item.Name, &item.CheckType, &rawCfg, &item.TimeoutSeconds, &updatedAt); err != nil {
			return cfg, err
		}
		if len(rawCfg) == 0 || json.Unmarshal(rawCfg, &item.Config) != nil {
			return cfg, ErrCheckConfig
		}
		item.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
		cfg.StatusChecks = append(cfg.StatusChecks, item)
	}
	return cfg, chkRows.Err()
}

func normalizeStackScriptStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "approved":
		return "approved"
	case "revoked", "disabled":
		return "revoked"
	case "draft", "pending_approval":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "unconfirmed"
	}
}

var reservedEnvKeys = map[string]bool{
	"PATH": true, "LD_PRELOAD": true, "LD_LIBRARY_PATH": true, "IFS": true,
	"ENV": true, "BASH_ENV": true, "SHELL": true, "HOME": true,
	"USER": true, "LOGNAME": true, "TMPDIR": true, "LC_ALL": true,
	"LANG": true, "PYTHONPATH": true, "PYTHONHOME": true, "PYTHONSTARTUP": true,
	"PERL5OPT": true, "RUBYOPT": true, "NODE_OPTIONS": true, "GCONV_PATH": true,
	"HOSTALIASES": true, "LOCALDOMAIN": true, "RES_OPTIONS": true, "TZ": true,
}

func ValidCommandKey(key string) bool {
	return agentproto.ValidScriptParamName(key) && !reservedEnvKeys[key]
}

// 固定值不插值。引用只接受单个完整的字段。
func CommandField(value string) (string, bool) {
	if !strings.Contains(value, "${") {
		return "", true
	}
	key, prefix := strings.CutPrefix(value, "${")
	key, suffix := strings.CutSuffix(key, "}")
	return key, prefix && suffix && key != "" && !strings.ContainsAny(key, "{}") && key != "hostName" && key != "hostIp"
}

var ErrInvalidTemplateID = contract.ModelError("部署模板版本不存在或为只读")

// SaveTemplateStackOpsTx validates and atomically replaces the "堆栈运维"
// commands and status checks for a deployment template version.
func SaveTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, app, templateID, templateVersion, actor string, commands []contract.StackOpsCommand, checks []contract.StackOpsCheck) (contract.StackOpsConfig, error) {
	if strings.TrimSpace(templateID) == "" || !contract.ValidCloudComputeID(templateID) {
		return contract.StackOpsConfig{}, ErrInvalidTemplateID
	}
	if len(commands) > 64 {
		var fe httpx.FieldErrors
		fe.Add("commands", "堆栈运维命令或状态检查数量超出上限")
		return contract.StackOpsConfig{}, fe.Err()
	}
	if len(checks) > 64 {
		var fe httpx.FieldErrors
		fe.Add("statusChecks", "堆栈运维命令或状态检查数量超出上限")
		return contract.StackOpsConfig{}, fe.Err()
	}
	if err := contract.LockModelWrites(ctx, tx); err != nil {
		return contract.StackOpsConfig{}, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))`, "basic-script:"+app); err != nil {
		return contract.StackOpsConfig{}, err
	}
	ids := make([]string, len(commands))
	for i, c := range commands {
		ids[i] = strings.TrimSpace(c.ScriptID)
	}
	var params, registrations []byte
	err := tx.QueryRowContext(ctx, `SELECT v.parameters, coalesce((
 SELECT jsonb_object_agg(s.id,coalesce(s.script_status,'')) FROM ops_scripts s
 WHERE s.appid=t.app_id AND s.id=ANY($4)
 ),'{}')
 FROM deploy_templates t JOIN deploy_template_versions v ON v.template_id=t.id
 WHERE t.app_id=$1 AND t.id=$2 AND v.version=$3 AND t.source_version_id IS NULL
 AND v.archived_at IS NULL FOR SHARE OF t,v`, app, templateID, templateVersion, pq.Array(ids)).Scan(&params, &registrations)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.StackOpsConfig{}, ErrInvalidTemplateID
	}
	if err != nil {
		return contract.StackOpsConfig{}, err
	}
	var declared []contract.TemplateParam
	var scripts map[string]string
	if json.Unmarshal(params, &declared) != nil || json.Unmarshal(registrations, &scripts) != nil {
		return contract.StackOpsConfig{}, ErrCheckConfig
	}
	fields := map[string]bool{"stackId": true}
	for _, p := range declared {
		if p.StackShared() {
			fields[p.Key] = true
		}
	}

	seenCmd := map[string]bool{}
	cleanCmds := make([]contract.StackOpsCommand, 0, len(commands))
	for i, cmd := range commands {
		prefix := fmt.Sprintf("commands[%d]", i)
		name := strings.TrimSpace(cmd.CommandName)
		if name == "" || utf8.RuneCountInString(name) > 64 {
			var fe httpx.FieldErrors
			fe.Add(prefix+".commandName", "堆栈运维命令名不能为空且不超过 64 个字符")
			return contract.StackOpsConfig{}, fe.Err()
		}
		if seenCmd[name] {
			var fe httpx.FieldErrors
			fe.Add(prefix+".commandName", "同一模板版本内的堆栈运维命令名不能重复: "+name)
			return contract.StackOpsConfig{}, fe.Err()
		}
		seenCmd[name] = true
		scriptID := ids[i]
		if scriptID == "" || len(scriptID) > 128 {
			var fe httpx.FieldErrors
			fe.Add(prefix+".scriptId", "命令["+name+"]必须绑定脚本仓库中的已登记脚本")
			return contract.StackOpsConfig{}, fe.Err()
		}
		status, found := scripts[scriptID]
		if !found {
			var fe httpx.FieldErrors
			fe.Add(prefix+".scriptId", "命令["+name+"]绑定的脚本不存在，请前往「运维作业 › 脚本仓库」新建并保存登记")
			return contract.StackOpsConfig{}, fe.Err()
		}
		if status = normalizeStackScriptStatus(status); status != "approved" {
			var fe httpx.FieldErrors
			fe.Add(prefix+".scriptId", "命令["+name+"]绑定的脚本未处于已登记状态("+status+")，请前往「运维作业 › 脚本仓库」保存登记")
			return contract.StackOpsConfig{}, fe.Err()
		}
		timeout := cmd.TimeoutSeconds
		if timeout == 0 {
			timeout = 300
		}
		if timeout < 1 || timeout > 86400 {
			var fe httpx.FieldErrors
			fe.Add(prefix+".timeoutSeconds", "命令["+name+"]超时时间须在 1 至 86400 秒之间")
			return contract.StackOpsConfig{}, fe.Err()
		}
		execUser := strings.TrimSpace(cmd.ExecUser)
		if execUser != "" && (!contract.VariableRegex.MatchString(execUser) || len(execUser) > 32) {
			var fe httpx.FieldErrors
			fe.Add(prefix+".execUser", "命令["+name+"]执行账号格式无效")
			return contract.StackOpsConfig{}, fe.Err()
		}
		mappings := map[string]string{}
		for k, v := range cmd.ParamMappings {
			field, valid := CommandField(v)
			if !ValidCommandKey(k) || !valid || field != "" && !fields[field] || strings.ContainsRune(v, '\x00') || len(v) > 2048 {
				var fe httpx.FieldErrors
				fe.Add(prefix+".paramMappings", "命令["+name+"]参数映射无效")
				return contract.StackOpsConfig{}, fe.Err()
			}
			mappings[k] = v
		}
		id := strings.TrimSpace(cmd.ID)
		if id == "" {
			id = contract.UUID()
		}
		cleanCmds = append(cleanCmds, contract.StackOpsCommand{
			ID:              id,
			TemplateID:      templateID,
			TemplateVersion: templateVersion,
			CommandName:     name,
			ScriptID:        scriptID,
			ParamMappings:   mappings,
			TimeoutSeconds:  timeout,
			ExecUser:        execUser,
		})
	}

	seenChk := map[string]bool{}
	cleanChecks := make([]contract.StackOpsCheck, 0, len(checks))
	for i, chk := range checks {
		prefix := fmt.Sprintf("statusChecks[%d]", i)
		name := strings.TrimSpace(chk.Name)
		if name == "" || utf8.RuneCountInString(name) > 64 {
			var fe httpx.FieldErrors
			fe.Add(prefix+".name", "状态检查名称不能为空且不超过 64 个字符")
			return contract.StackOpsConfig{}, fe.Err()
		}
		if seenChk[name] {
			var fe httpx.FieldErrors
			fe.Add(prefix+".name", "同一模板版本内的状态检查名称不能重复: "+name)
			return contract.StackOpsConfig{}, fe.Err()
		}
		seenChk[name] = true
		if chk.TimeoutSeconds == 0 {
			chk.TimeoutSeconds = 15
		}
		if chk.TimeoutSeconds < 1 || chk.TimeoutSeconds > 120 {
			var fe httpx.FieldErrors
			fe.Add(prefix+".timeoutSeconds", "状态检查["+name+"]超时时间须在 1 至 120 秒之间")
			return contract.StackOpsConfig{}, fe.Err()
		}
		def := checkDefinition(chk)
		if err := observe.NormalizeAndValidateCheck(&def, false); err != nil {
			var validationErr *observe.CheckValidationError
			if errors.As(err, &validationErr) {
				var fe httpx.FieldErrors
				fe.Add(prefix+".config", fmt.Sprintf("状态检查[%s]配置无效: %s", name, validationErr.Message))
				return contract.StackOpsConfig{}, fe.Err()
			}
			return contract.StackOpsConfig{}, err
		}
		id := strings.TrimSpace(chk.ID)
		if id == "" {
			id = contract.UUID()
		}
		cleanChecks = append(cleanChecks, contract.StackOpsCheck{
			ID:              id,
			TemplateID:      templateID,
			TemplateVersion: templateVersion,
			Name:            name,
			CheckType:       def.CheckType,
			Config:          def.Config,
			TimeoutSeconds:  def.TimeoutSeconds,
		})
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM deploy_template_stack_commands WHERE app_id=$1 AND template_id=$2 AND template_version=$3`, app, templateID, templateVersion); err != nil {
		return contract.StackOpsConfig{}, err
	}
	for _, cmd := range cleanCmds {
		rawMap, _ := json.Marshal(cmd.ParamMappings)
		if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_template_stack_commands
 (id,app_id,template_id,template_version,command_name,script_id,param_mappings,timeout_seconds,exec_user,created_by,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8,$9,$10,$10)`,
			cmd.ID, app, templateID, templateVersion, cmd.CommandName, cmd.ScriptID, string(rawMap), cmd.TimeoutSeconds, cmd.ExecUser, actor); err != nil {
			return contract.StackOpsConfig{}, err
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM deploy_template_stack_checks WHERE app_id=$1 AND template_id=$2 AND template_version=$3`, app, templateID, templateVersion); err != nil {
		return contract.StackOpsConfig{}, err
	}
	for _, chk := range cleanChecks {
		rawCfg, _ := json.Marshal(chk.Config)
		if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_template_stack_checks
 (id,app_id,template_id,template_version,name,check_type,config,timeout_seconds,created_by,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8,$9,$9)`,
			chk.ID, app, templateID, templateVersion, chk.Name, string(chk.CheckType), string(rawCfg), chk.TimeoutSeconds, actor); err != nil {
			return contract.StackOpsConfig{}, err
		}
	}
	return GetTemplateStackOpsTx(ctx, tx, app, templateID, templateVersion)
}

// LockStackCommand checks the exact command selected before waiting for the
// writer. A deletion, replacement or mapping change must abort this request.
func LockStackCommand(ctx context.Context, tx *sql.Tx, app string, c contract.StackOpsCommand) error {
	mapping, err := json.Marshal(c.ParamMappings)
	if err != nil {
		return err
	}
	var id string
	err = tx.QueryRowContext(ctx, `SELECT id FROM deploy_template_stack_commands
       WHERE app_id=$1 AND template_id=$2 AND template_version=$3 AND template_version<>'' AND id=$4 AND command_name=$5
         AND script_id=$6 AND exec_user=$7 AND timeout_seconds=$8 AND param_mappings=$9::jsonb FOR SHARE`,
		app, c.TemplateID, c.TemplateVersion, c.ID, c.CommandName, c.ScriptID, c.ExecUser, c.TimeoutSeconds, string(mapping)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCheckChanged
	}
	return err
}
