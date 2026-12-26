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

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/observe"
)

// StackOpsSchema defines per-environment database tables for deployment template
// "堆栈运维" configurations: commands (commandName -> approved script -> params)
// and status checks (reusing observe service check types).
const StackOpsSchema = `
CREATE TABLE IF NOT EXISTS deploy_template_stack_commands (
 id text PRIMARY KEY,
 app_id text NOT NULL,
 template_id text NOT NULL,
 template_version text NOT NULL DEFAULT '',
 command_name text NOT NULL,
 script_id text NOT NULL,
 script_name text NOT NULL DEFAULT '',
 param_mappings jsonb NOT NULL DEFAULT '{}'::jsonb,
 timeout_seconds integer NOT NULL DEFAULT 300 CHECK (timeout_seconds > 0 AND timeout_seconds <= 86400),
 exec_user text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(app_id, template_id, template_version, command_name)
);
CREATE INDEX IF NOT EXISTS deploy_template_stack_commands_tpl_idx
 ON deploy_template_stack_commands(app_id, template_id, template_version);

CREATE TABLE IF NOT EXISTS deploy_template_stack_checks (
 id text PRIMARY KEY,
 app_id text NOT NULL,
 template_id text NOT NULL,
 template_version text NOT NULL DEFAULT '',
 name text NOT NULL,
 check_type text NOT NULL CHECK (check_type IN ('http','tcp','process','script')),
 config jsonb NOT NULL DEFAULT '{}'::jsonb,
 timeout_seconds integer NOT NULL DEFAULT 15 CHECK (timeout_seconds > 0 AND timeout_seconds <= 300),
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(app_id, template_id, template_version, name)
);
CREATE INDEX IF NOT EXISTS deploy_template_stack_checks_tpl_idx
 ON deploy_template_stack_checks(app_id, template_id, template_version);
`

func stackOpsTablesExist(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('deploy_template_stack_commands') IS NOT NULL AND to_regclass('deploy_template_stack_checks') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

// GetTemplateStackOpsTx reads the "堆栈运维" commands and status checks for a
// deployment template version, annotating each command with its script status.
func GetTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, app, templateID, templateVersion string) (contract.StackOpsConfig, error) {
	cfg := contract.StackOpsConfig{
		TemplateID:      templateID,
		TemplateVersion: templateVersion,
		Commands:        []contract.StackOpsCommand{},
		StatusChecks:    []contract.StackOpsCheck{},
	}
	if !stackOpsTablesExist(ctx, tx) {
		return cfg, nil
	}
	hasScripts := contract.ScriptTableExists(ctx, tx)
	cmdRows, err := tx.QueryContext(ctx, `SELECT id, command_name, script_id, script_name, param_mappings, timeout_seconds, exec_user, updated_at
 FROM deploy_template_stack_commands
 WHERE app_id=$1 AND template_id=$2 AND template_version=$3
 ORDER BY command_name, id`, app, templateID, templateVersion)
	if err != nil {
		return cfg, err
	}
	for cmdRows.Next() {
		var item contract.StackOpsCommand
		var mappingsRaw []byte
		var updatedAt time.Time
		item.TemplateID = templateID
		item.TemplateVersion = templateVersion
		if err := cmdRows.Scan(&item.ID, &item.CommandName, &item.ScriptID, &item.ScriptName, &mappingsRaw, &item.TimeoutSeconds, &item.ExecUser, &updatedAt); err != nil {
			cmdRows.Close()
			return cfg, err
		}
		item.ParamMappings = map[string]string{}
		if len(mappingsRaw) > 0 {
			_ = json.Unmarshal(mappingsRaw, &item.ParamMappings)
		}
		item.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
		cfg.Commands = append(cfg.Commands, item)
	}
	if err := cmdRows.Err(); err != nil {
		cmdRows.Close()
		return cfg, err
	}
	cmdRows.Close()

	if hasScripts {
		for i := range cfg.Commands {
			status, name, err := lookupStackScriptStatusTx(ctx, tx, app, cfg.Commands[i].ScriptID)
			if err != nil {
				return cfg, err
			}
			cfg.Commands[i].ScriptStatus = status
			if name != "" {
				cfg.Commands[i].ScriptName = name
			}
		}
	}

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

func lookupStackScriptStatusTx(ctx context.Context, tx *sql.Tx, app, scriptID string) (status string, name string, err error) {
	var rawStatus sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT coalesce(script_name,''), script_status FROM ops_scripts WHERE appid=$1 AND id=$2`, app, scriptID).Scan(&name, &rawStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return "missing", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return normalizeStackScriptStatus(rawStatus.String), name, nil
}

var (
	ErrStackOpsNotInitialized = contract.ModelError("当前环境尚未初始化堆栈运维配置表")
	ErrInvalidTemplateID      = contract.ModelError("部署模板标识无效")
)

// SaveTemplateStackOpsTx validates and atomically replaces the "堆栈运维"
// commands and status checks for a deployment template version.
func SaveTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, app, templateID, templateVersion, actor string, commands []contract.StackOpsCommand, checks []contract.StackOpsCheck) (contract.StackOpsConfig, error) {
	if !stackOpsTablesExist(ctx, tx) {
		return contract.StackOpsConfig{}, ErrStackOpsNotInitialized
	}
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
	hasScripts := contract.ScriptTableExists(ctx, tx)
	if hasScripts {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))`, "basic-script:"+app); err != nil {
			return contract.StackOpsConfig{}, err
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
		scriptID := strings.TrimSpace(cmd.ScriptID)
		if scriptID == "" || len(scriptID) > 128 {
			var fe httpx.FieldErrors
			fe.Add(prefix+".scriptId", "命令["+name+"]必须绑定脚本仓库中的已登记脚本")
			return contract.StackOpsConfig{}, fe.Err()
		}
		scriptName := strings.TrimSpace(cmd.ScriptName)
		if hasScripts {
			status, foundName, err := lookupStackScriptStatusTx(ctx, tx, app, scriptID)
			if err != nil {
				return contract.StackOpsConfig{}, err
			}
			if status == "missing" {
				var fe httpx.FieldErrors
				fe.Add(prefix+".scriptId", "命令["+name+"]绑定的脚本不存在，请前往「运维作业 › 脚本仓库」新建并保存登记")
				return contract.StackOpsConfig{}, fe.Err()
			}
			if status != "approved" {
				var fe httpx.FieldErrors
				fe.Add(prefix+".scriptId", "命令["+name+"]绑定的脚本未处于已登记状态("+status+")，请前往「运维作业 › 脚本仓库」保存登记")
				return contract.StackOpsConfig{}, fe.Err()
			}
			if foundName != "" {
				scriptName = foundName
			}
		}
		timeout := cmd.TimeoutSeconds
		if timeout <= 0 {
			timeout = 300
		}
		if timeout > 86400 {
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
			k = strings.TrimSpace(k)
			if k == "" || len(k) > 64 || strings.ContainsRune(v, '\x00') || len(v) > 2048 {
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
			ScriptName:      scriptName,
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
		timeout := chk.TimeoutSeconds
		if timeout <= 0 {
			timeout = 15
		}
		if timeout > 300 {
			var fe httpx.FieldErrors
			fe.Add(prefix+".timeoutSeconds", "状态检查["+name+"]超时时间须在 1 至 300 秒之间")
			return contract.StackOpsConfig{}, fe.Err()
		}
		def := observe.CheckDefinition{
			ScopeType:            observe.ScopeStack,
			Name:                 name,
			CheckType:            chk.CheckType,
			Executor:             observe.ExecutorNode,
			Config:               chk.Config,
			TimeoutSeconds:       timeout,
			Attempts:             1,
			IntervalSeconds:      1,
			PassThresholdPercent: 100,
			Status:               observe.CheckStatusActive,
		}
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
			TimeoutSeconds:  timeout,
		})
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM deploy_template_stack_commands WHERE app_id=$1 AND template_id=$2 AND template_version=$3`, app, templateID, templateVersion); err != nil {
		return contract.StackOpsConfig{}, err
	}
	for _, cmd := range cleanCmds {
		rawMap, _ := json.Marshal(cmd.ParamMappings)
		if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_template_stack_commands
 (id,app_id,template_id,template_version,command_name,script_id,script_name,param_mappings,timeout_seconds,exec_user,created_by,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9,$10,$11,$11)`,
			cmd.ID, app, templateID, templateVersion, cmd.CommandName, cmd.ScriptID, cmd.ScriptName, string(rawMap), cmd.TimeoutSeconds, cmd.ExecUser, actor); err != nil {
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

// oldEngineRecord reads one stack group or run that the retired deployment engine saved.
func oldEngineRecord(ctx context.Context, tx *sql.Tx, query, id, idKey, app string) (contract.Document, error) {
	var raw []byte
	if err := tx.QueryRowContext(ctx, query, id, app).Scan(&raw); err != nil {
		return nil, err
	}
	doc, err := contract.DecodeDocument(raw)
	if err == nil {
		doc[idKey] = id
	}
	return doc, err
}

func stackTemplateIdentity(ctx context.Context, tx *sql.Tx, env, app string, stack contract.Document) (templateID, templateVersion string, err error) {
	templateID, templateVersion = stack.String("appModelId"), stack.String("amVersion")
	if groupID := stack.String("groupId"); groupID != "" {
		group, e := oldEngineRecord(ctx, tx, `SELECT payload FROM deploy_stack_groups WHERE id=$1 AND payload->>'appId'=$2`, groupID, "groupId", app)
		if e != nil {
			return "", "", e
		}
		owner, version := group.String("appModelId"), group.String("amVersion")
		if env != "" && !sameScope(group, env, app) || owner == "" || templateID != "" && owner != templateID || version != "" && templateVersion != "" && version != templateVersion {
			return "", "", sql.ErrNoRows
		}
		templateID = owner
		if templateVersion == "" {
			templateVersion = version
		}
		if job := stack.String("modelJobId"); job != "" {
			o := ModelStackOrigin{App: app, Actor: stack.String("createBy"), Job: job, Task: stack.String("modelTaskId"), Model: owner}
			logID := stack.String("modelHostLogId")
			if logID == "" || o.groupID() != groupID || !o.owns(group) || stack.String("modelGroupId") != groupID ||
				stack.String("stackId") != contract.ResourceNetworkID("model-stack-host-v1", groupID, logID)[:32] {
				return "", "", sql.ErrNoRows
			}
			original, e := oldEngineRecord(ctx, tx, `SELECT payload FROM deploy_stacks WHERE family='`+contract.ModelJobFamily+`' AND id=$1 AND payload->>'appId'=$2`, job, "jobId", app)
			if e != nil {
				return "", "", e
			}
			list, _ := group["appStackId"].([]any)
			if env != "" && !sameScope(original, env, app) || original.String("amId") != owner || original.String("createBy") != o.Actor || !o.owns(stack) ||
				len(list) != 1 || list[0] != job || !createdByTask(original, o.Task) {
				return "", "", sql.ErrNoRows
			}
			if v := original.String("amVersion"); v != "" {
				if templateVersion != "" && v != templateVersion {
					return "", "", sql.ErrNoRows
				}
				templateVersion = v
			}
		} else {
			members, _ := group["appStackId"].([]any)
			matches := 0
			for _, member := range members {
				if member == stack.String("stackId") {
					matches++
				}
			}
			if matches != 1 || group.String("modelJobId") != "" {
				return "", "", sql.ErrNoRows
			}
		}
	}
	// Missing version evidence must not follow a moving template head.
	return templateID, templateVersion, nil
}

// ResolveStackParamMappings resolves stack command parameter mappings against
// stack fields (${hostName}, ${hostIp}, ${port}, ${workPath}, ${logPath}, ${runUser}, ${stackId})
// or literal values.
func ResolveStackParamMappings(stack contract.Document, mappings map[string]string) map[string]string {
	if len(mappings) == 0 {
		return nil
	}
	replacer := strings.NewReplacer(
		"${stackId}", stack.String("stackId"),
		"${hostName}", stack.String("hostName"),
		"${hostIp}", stack.String("hostIp"),
		"${port}", stack.String("port"),
		"${workPath}", stack.String("workPath"),
		"${logPath}", stack.String("logPath"),
		"${runUser}", stack.String("runUser"),
		"${processRule}", stack.String("processRule"),
	)
	out := make(map[string]string, len(mappings))
	for k, v := range mappings {
		out[k] = replacer.Replace(v)
	}
	return out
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
