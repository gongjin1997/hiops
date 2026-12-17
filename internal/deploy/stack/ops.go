package stack

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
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
			fe.Add(prefix+".scriptId", "命令["+name+"]必须绑定脚本仓库中的已批准脚本")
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
				fe.Add(prefix+".scriptId", "命令["+name+"]绑定的脚本不存在，请前往「运维作业 › 脚本仓库」新建并提交批准")
				return contract.StackOpsConfig{}, fe.Err()
			}
			if status != "approved" {
				var fe httpx.FieldErrors
				fe.Add(prefix+".scriptId", "命令["+name+"]绑定的脚本未处于已批准状态("+status+")，请前往「运维作业 › 脚本仓库」提交并完成批准")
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
		if execUser != "" && (!contract.SaltVariableRegex.MatchString(execUser) || len(execUser) > 32) {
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

// ResolveStackTemplateIdentityTx returns the template ID and version pinned by a stack.
func ResolveStackTemplateIdentityTx(ctx context.Context, tx *sql.Tx, app string, stack contract.Document) (templateID, templateVersion string, err error) {
	return stackTemplateIdentity(ctx, tx, "", app, stack)
}

func stackTemplateIdentity(ctx context.Context, tx *sql.Tx, env, app string, stack contract.Document) (templateID, templateVersion string, err error) {
	templateID, templateVersion = stack.String("appModelId"), stack.String("amVersion")
	if groupID := stack.String("groupId"); groupID != "" {
		group, e := contract.FindDocument(ctx, tx, contract.StackGroupFamily, groupID, "groupId", app, false)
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
			original, e := contract.FindDocument(ctx, tx, contract.ModelJobFamily, job, "jobId", app, false)
			if e != nil {
				return "", "", e
			}
			list, _ := group["appStackId"].([]any)
			if env != "" && !sameScope(original, env, app) || original.String("amId") != owner || original.String("createBy") != o.Actor || !o.owns(stack) ||
				len(list) != 1 || list[0] != job || !runconfig.ModelTaskMember(original, o.Task, contract.CatalogStepType) {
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

// ResolveStackOpsForStackTx loads the stack's pinned template version ops config
// without crossing to an unversioned configuration. Also flags whether a
// newer template version has updated ops config.
func ResolveStackOpsForStackTx(ctx context.Context, tx *sql.Tx, app, stackID string) (contract.Document, contract.StackOpsConfig, error) {
	stack, err := contract.FindDocument(ctx, tx, contract.StackDataFamily, stackID, "stackId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.StackOpsConfig{}, contract.ModelError("运维堆栈不存在或不可访问")
	}
	if err != nil {
		return nil, contract.StackOpsConfig{}, err
	}
	templateID, templateVersion, err := ResolveStackTemplateIdentityTx(ctx, tx, app, stack)
	if err != nil {
		return nil, contract.StackOpsConfig{}, err
	}
	if templateID == "" || templateVersion == "" {
		return stack, contract.StackOpsConfig{TemplateID: templateID, Commands: []contract.StackOpsCommand{}, StatusChecks: []contract.StackOpsCheck{}}, nil
	}
	cfg, err := GetTemplateStackOpsTx(ctx, tx, app, templateID, templateVersion)
	if err != nil {
		return nil, contract.StackOpsConfig{}, err
	}
	if stackOpsTablesExist(ctx, tx) && templateVersion != "" {
		var newer bool
		_ = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM deploy_template_stack_commands WHERE app_id=$1 AND template_id=$2 AND template_version<>'' AND template_version<>$3
 UNION ALL
 SELECT 1 FROM deploy_template_stack_checks WHERE app_id=$1 AND template_id=$2 AND template_version<>'' AND template_version<>$3
)`, app, templateID, templateVersion).Scan(&newer)
		cfg.HasNewerOpsConfig = newer
	}
	return stack, cfg, nil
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

func resolveApprovedScriptTx(ctx context.Context, tx *sql.Tx, app, scriptID, fallbackContent string) (id, scriptType, content, digest string, err error) {
	if !contract.ScriptTableExists(ctx, tx) {
		return "", "", "", "", contract.ModelError("脚本仓库尚未初始化")
	}
	var rawStatus sql.NullString
	var storedDigest sql.NullString
	if scriptID != "" {
		err = tx.QueryRowContext(ctx, `SELECT id, lower(coalesce(type,'shell')), coalesce(content,''), script_status, coalesce(sha256,'') FROM ops_scripts WHERE appid=$1 AND id=$2 FOR SHARE`, app, scriptID).
			Scan(&id, &scriptType, &content, &rawStatus, &storedDigest)
	} else if fallbackContent != "" {
		err = tx.QueryRowContext(ctx, `SELECT id, lower(coalesce(type,'shell')), coalesce(content,''), script_status, coalesce(sha256,'') FROM ops_scripts WHERE appid=$1 AND content=$2 ORDER BY created_date DESC LIMIT 1`, app, fallbackContent).
			Scan(&id, &scriptType, &content, &rawStatus, &storedDigest)
	} else {
		return "", "", "", "", contract.ModelError("未指定要执行的已批准脚本")
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", "", contract.ModelError("命令绑定的脚本未在当前环境脚本仓库中登记")
	}
	if err != nil {
		return "", "", "", "", err
	}
	if strings.ToLower(strings.TrimSpace(rawStatus.String)) != "approved" {
		return "", "", "", "", contract.ModelError("命令绑定的脚本未处于已批准状态，已禁止执行")
	}
	if scriptType == "" {
		scriptType = "shell"
	}
	sum := sha256.Sum256([]byte(content))
	digest = hex.EncodeToString(sum[:])
	if !strings.EqualFold(strings.TrimSpace(storedDigest.String), digest) {
		return "", "", "", "", contract.ModelError("命令绑定的脚本内容与批准时不一致，已禁止执行")
	}
	return id, scriptType, content, digest, nil
}

// UpdateStackCheckResultTx persists the latest DB-configured stack status check result.
func UpdateStackCheckResultTx(ctx context.Context, tx *sql.Tx, app, stackID, verdict string, results []observe.CheckResult) error {
	rawResults, err := json.Marshal(results)
	if err != nil {
		return err
	}
	serviceStatus := "abnormal"
	runningStatus := "abnormal"
	if verdict == observe.VerdictPassed {
		serviceStatus = "normal"
		runningStatus = "running"
	} else if verdict == observe.VerdictPendingConfig {
		serviceStatus = "unknown"
		runningStatus = "unknown"
	}
	now := time.Now().Format(contract.TimeFormat)
	_, err = tx.ExecContext(ctx, `UPDATE deploy_stack_entries
 SET payload = payload || jsonb_build_object(
  'runningStatus', $3::text,
  'serviceStatus', $4::text,
  'lastStatusCheckAt', $5::text,
  'statusCheckResults', $6::jsonb
 )
 WHERE id=$1 AND payload->>'appId'=$2`,
		stackID, app, runningStatus, serviceStatus, now, string(rawResults))
	return err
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
