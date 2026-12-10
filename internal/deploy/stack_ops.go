package deploy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/exec"
	"hiops/internal/observe"
	"hiops/internal/store"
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

// StackOpsCommand binds a logical command name on a deployment template to an
// approved script in ops_script_t with parameter mappings and timeout.
type StackOpsCommand struct {
	ID              string            `json:"id"`
	TemplateID      string            `json:"templateId"`
	TemplateVersion string            `json:"templateVersion"`
	CommandName     string            `json:"commandName"`
	ScriptID        string            `json:"scriptId"`
	ScriptName      string            `json:"scriptName"`
	ScriptStatus    string            `json:"scriptStatus,omitempty"` // approved / pending / revoked / missing
	ParamMappings   map[string]string `json:"paramMappings"`
	TimeoutSeconds  int               `json:"timeoutSeconds"`
	ExecUser        string            `json:"execUser,omitempty"`
	UpdatedAt       string            `json:"updatedAt,omitempty"`
}

// StackOpsCheck configures one node-side status check for stacks deployed from
// a template, reusing observe service check types (http, tcp, process, script).
type StackOpsCheck struct {
	ID              string              `json:"id"`
	TemplateID      string              `json:"templateId"`
	TemplateVersion string              `json:"templateVersion"`
	Name            string              `json:"name"`
	CheckType       string              `json:"checkType"`
	Config          observe.CheckConfig `json:"config"`
	TimeoutSeconds  int                 `json:"timeoutSeconds"`
	UpdatedAt       string              `json:"updatedAt,omitempty"`
}

// StackOpsConfig represents the complete "堆栈运维" tab configuration of a template version.
type StackOpsConfig struct {
	TemplateID        string            `json:"templateId"`
	TemplateVersion   string            `json:"templateVersion"`
	Commands          []StackOpsCommand `json:"commands"`
	StatusChecks      []StackOpsCheck   `json:"statusChecks"`
	HasNewerOpsConfig bool              `json:"hasNewerOpsConfig,omitempty"`
}

// StackCommandRequest carries a resolved stack command to the unified execution channel.
type StackCommandRequest struct {
	JobID       string
	App         string
	Actor       string
	StackID     string
	CommandName string
	HostName    string
	Address     string
	ExecUser    string
	ScriptID    string
	ScriptType  string
	Script      string
	Digest      string
	Parameters  map[string]string
	TimeoutSec  int
	Request     *http.Request
}

// StackCommandStatus reports the current or terminal state of a unified stack command.
type StackCommandStatus struct {
	Status   string
	Channel  exec.Channel
	ExitCode *int
	Message  string
	Outputs  map[string]string
}

// StackCommandBackend routes stack ops commands onto internal/exec (Go Agent or Salt).
type StackCommandBackend struct {
	Queue func(ctx context.Context, tx *sql.Tx, req StackCommandRequest) (exec.Receipt, error)
	State func(ctx context.Context, tx *sql.Tx, jobID, app string) (StackCommandStatus, error)
}

// StackCheckRunner executes DB-configured status checks on a stack host using
// the observe service check runner (node-side HTTP/TCP/process/script).
type StackCheckRunner func(ctx context.Context, app, actor, stackID, hostName, address string, checks []StackOpsCheck) ([]observe.CheckResult, string, error)

func stackOpsTablesExist(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('deploy_template_stack_commands') IS NOT NULL AND to_regclass('deploy_template_stack_checks') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func scriptTableExists(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('ops_script_t') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

// GetTemplateStackOpsTx reads the "堆栈运维" commands and status checks for a
// deployment template version, annotating each command with its script status.
func GetTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, app, templateID, templateVersion string) (StackOpsConfig, error) {
	cfg := StackOpsConfig{
		TemplateID:      templateID,
		TemplateVersion: templateVersion,
		Commands:        []StackOpsCommand{},
		StatusChecks:    []StackOpsCheck{},
	}
	if !stackOpsTablesExist(ctx, tx) {
		return cfg, nil
	}
	hasScripts := scriptTableExists(ctx, tx)
	cmdRows, err := tx.QueryContext(ctx, `SELECT id, command_name, script_id, script_name, param_mappings, timeout_seconds, exec_user, updated_at
 FROM deploy_template_stack_commands
 WHERE app_id=$1 AND template_id=$2 AND template_version=$3
 ORDER BY command_name, id`, app, templateID, templateVersion)
	if err != nil {
		return cfg, err
	}
	for cmdRows.Next() {
		var item StackOpsCommand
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
		var item StackOpsCheck
		var rawCfg []byte
		var updatedAt time.Time
		item.TemplateID = templateID
		item.TemplateVersion = templateVersion
		if err := chkRows.Scan(&item.ID, &item.Name, &item.CheckType, &rawCfg, &item.TimeoutSeconds, &updatedAt); err != nil {
			return cfg, err
		}
		if len(rawCfg) > 0 {
			_ = json.Unmarshal(rawCfg, &item.Config)
		}
		item.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
		cfg.StatusChecks = append(cfg.StatusChecks, item)
	}
	return cfg, chkRows.Err()
}

func lookupStackScriptStatusTx(ctx context.Context, tx *sql.Tx, app, scriptID string) (status string, name string, err error) {
	var rawStatus sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT coalesce(script_name,''), script_status FROM ops_script_t WHERE appid=$1 AND id=$2`, app, scriptID).Scan(&name, &rawStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return "missing", "", nil
	}
	if err != nil {
		return "", "", err
	}
	switch strings.ToLower(strings.TrimSpace(rawStatus.String)) {
	case "approved":
		return "approved", name, nil
	case "revoked", "disabled":
		return "revoked", name, nil
	case "draft", "pending_approval":
		return strings.ToLower(strings.TrimSpace(rawStatus.String)), name, nil
	default:
		return "unconfirmed", name, nil
	}
}

// SaveTemplateStackOpsTx validates and atomically replaces the "堆栈运维"
// commands and status checks for a deployment template version.
func SaveTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, app, templateID, templateVersion, actor string, commands []StackOpsCommand, checks []StackOpsCheck) (StackOpsConfig, error) {
	if !stackOpsTablesExist(ctx, tx) {
		return StackOpsConfig{}, modelError("当前环境尚未初始化堆栈运维配置表")
	}
	if strings.TrimSpace(templateID) == "" || !validCloudComputeID(templateID) {
		return StackOpsConfig{}, modelError("部署模板标识无效")
	}
	if len(commands) > 64 || len(checks) > 64 {
		return StackOpsConfig{}, modelError("堆栈运维命令或状态检查数量超出上限")
	}
	hasScripts := scriptTableExists(ctx, tx)
	seenCmd := map[string]bool{}
	cleanCmds := make([]StackOpsCommand, 0, len(commands))
	for _, cmd := range commands {
		name := strings.TrimSpace(cmd.CommandName)
		if name == "" || utf8.RuneCountInString(name) > 64 {
			return StackOpsConfig{}, modelError("堆栈运维命令名不能为空且不超过 64 个字符")
		}
		if seenCmd[name] {
			return StackOpsConfig{}, modelError("同一模板版本内的堆栈运维命令名不能重复: " + name)
		}
		seenCmd[name] = true
		scriptID := strings.TrimSpace(cmd.ScriptID)
		if scriptID == "" || len(scriptID) > 128 {
			return StackOpsConfig{}, modelError("命令[" + name + "]必须绑定脚本仓库中的已批准脚本")
		}
		scriptName := strings.TrimSpace(cmd.ScriptName)
		if hasScripts {
			status, foundName, err := lookupStackScriptStatusTx(ctx, tx, app, scriptID)
			if err != nil {
				return StackOpsConfig{}, err
			}
			if status == "missing" {
				return StackOpsConfig{}, modelError("命令[" + name + "]绑定的脚本不存在，请前往「运维作业 › 脚本仓库」新建并提交批准")
			}
			if status != "approved" {
				return StackOpsConfig{}, modelError("命令[" + name + "]绑定的脚本未处于已批准状态(" + status + ")，请前往「运维作业 › 脚本仓库」提交并完成批准")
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
			return StackOpsConfig{}, modelError("命令[" + name + "]超时时间须在 1 至 86400 秒之间")
		}
		execUser := strings.TrimSpace(cmd.ExecUser)
		if execUser != "" && (!saltVariable.MatchString(execUser) || len(execUser) > 32) {
			return StackOpsConfig{}, modelError("命令[" + name + "]执行账号格式无效")
		}
		mappings := map[string]string{}
		for k, v := range cmd.ParamMappings {
			k = strings.TrimSpace(k)
			if k == "" || len(k) > 64 || strings.ContainsRune(v, '\x00') || len(v) > 2048 {
				return StackOpsConfig{}, modelError("命令[" + name + "]参数映射无效")
			}
			mappings[k] = v
		}
		id := strings.TrimSpace(cmd.ID)
		if id == "" {
			id = uuid()
		}
		cleanCmds = append(cleanCmds, StackOpsCommand{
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
	cleanChecks := make([]StackOpsCheck, 0, len(checks))
	for _, chk := range checks {
		name := strings.TrimSpace(chk.Name)
		if name == "" || utf8.RuneCountInString(name) > 64 {
			return StackOpsConfig{}, modelError("状态检查名称不能为空且不超过 64 个字符")
		}
		if seenChk[name] {
			return StackOpsConfig{}, modelError("同一模板版本内的状态检查名称不能重复: " + name)
		}
		seenChk[name] = true
		timeout := chk.TimeoutSeconds
		if timeout <= 0 {
			timeout = 15
		}
		if timeout > 300 {
			return StackOpsConfig{}, modelError("状态检查[" + name + "]超时时间须在 1 至 300 秒之间")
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
			return StackOpsConfig{}, modelError(fmt.Sprintf("状态检查[%s]配置无效: %s", name, err.Error()))
		}
		id := strings.TrimSpace(chk.ID)
		if id == "" {
			id = uuid()
		}
		cleanChecks = append(cleanChecks, StackOpsCheck{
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
		return StackOpsConfig{}, err
	}
	for _, cmd := range cleanCmds {
		rawMap, _ := json.Marshal(cmd.ParamMappings)
		if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_template_stack_commands
 (id,app_id,template_id,template_version,command_name,script_id,script_name,param_mappings,timeout_seconds,exec_user,created_by,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9,$10,$11,$11)`,
			cmd.ID, app, templateID, templateVersion, cmd.CommandName, cmd.ScriptID, cmd.ScriptName, string(rawMap), cmd.TimeoutSeconds, cmd.ExecUser, actor); err != nil {
			return StackOpsConfig{}, err
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM deploy_template_stack_checks WHERE app_id=$1 AND template_id=$2 AND template_version=$3`, app, templateID, templateVersion); err != nil {
		return StackOpsConfig{}, err
	}
	for _, chk := range cleanChecks {
		rawCfg, _ := json.Marshal(chk.Config)
		if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_template_stack_checks
 (id,app_id,template_id,template_version,name,check_type,config,timeout_seconds,created_by,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8,$9,$9)`,
			chk.ID, app, templateID, templateVersion, chk.Name, string(chk.CheckType), string(rawCfg), chk.TimeoutSeconds, actor); err != nil {
			return StackOpsConfig{}, err
		}
	}
	return GetTemplateStackOpsTx(ctx, tx, app, templateID, templateVersion)
}

// ResolveStackTemplateIdentityTx returns the template ID and version pinned by a stack.
func ResolveStackTemplateIdentityTx(ctx context.Context, tx *sql.Tx, app string, stack document) (templateID, templateVersion string, err error) {
	templateID = strings.TrimSpace(stack.string("appModelId"))
	templateVersion = strings.TrimSpace(stack.string("amVersion"))
	if templateID == "" {
		groupID := strings.TrimSpace(stack.string("groupId"))
		if groupID != "" {
			group, gerr := findDocument(ctx, tx, stackGroupFamily, groupID, "groupId", app, false)
			if gerr != nil && !errors.Is(gerr, sql.ErrNoRows) {
				return "", "", gerr
			}
			if group != nil {
				templateID = strings.TrimSpace(group.string("appModelId"))
				if templateVersion == "" {
					templateVersion = strings.TrimSpace(group.string("amVersion"))
				}
			}
		}
	}
	if templateID != "" && templateVersion == "" {
		model, merr := findDocument(ctx, tx, modelFamily, templateID, "amId", app, true)
		if merr != nil && !errors.Is(merr, sql.ErrNoRows) {
			return "", "", merr
		}
		if model != nil {
			templateVersion = strings.TrimSpace(model.string("amVersion"))
		}
	}
	return templateID, templateVersion, nil
}

// ResolveStackOpsForStackTx loads the stack's pinned template version ops config
// (falling back to template_version=” when unversioned) and flags whether a
// newer template version has updated ops config.
func ResolveStackOpsForStackTx(ctx context.Context, tx *sql.Tx, app, stackID string) (document, StackOpsConfig, error) {
	stack, err := findDocument(ctx, tx, stackDataFamily, stackID, "stackId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, StackOpsConfig{}, modelError("运维堆栈不存在或不可访问")
	}
	if err != nil {
		return nil, StackOpsConfig{}, err
	}
	templateID, templateVersion, err := ResolveStackTemplateIdentityTx(ctx, tx, app, stack)
	if err != nil {
		return nil, StackOpsConfig{}, err
	}
	if templateID == "" {
		return stack, StackOpsConfig{Commands: []StackOpsCommand{}, StatusChecks: []StackOpsCheck{}}, nil
	}
	cfg, err := GetTemplateStackOpsTx(ctx, tx, app, templateID, templateVersion)
	if err != nil {
		return nil, StackOpsConfig{}, err
	}
	if len(cfg.Commands) == 0 && len(cfg.StatusChecks) == 0 && templateVersion != "" {
		fallback, err := GetTemplateStackOpsTx(ctx, tx, app, templateID, "")
		if err != nil {
			return nil, StackOpsConfig{}, err
		}
		if len(fallback.Commands) > 0 || len(fallback.StatusChecks) > 0 {
			cfg = fallback
		}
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
func ResolveStackParamMappings(stack document, mappings map[string]string) map[string]string {
	if len(mappings) == 0 {
		return nil
	}
	replacer := strings.NewReplacer(
		"${stackId}", stack.string("stackId"),
		"${hostName}", stack.string("hostName"),
		"${hostIp}", stack.string("hostIp"),
		"${port}", stack.string("port"),
		"${workPath}", stack.string("workPath"),
		"${logPath}", stack.string("logPath"),
		"${runUser}", stack.string("runUser"),
		"${processRule}", stack.string("processRule"),
	)
	out := make(map[string]string, len(mappings))
	for k, v := range mappings {
		out[k] = replacer.Replace(v)
	}
	return out
}

func resolveApprovedScriptTx(ctx context.Context, tx *sql.Tx, app, scriptID, fallbackContent string) (id, scriptType, content, digest string, err error) {
	if !scriptTableExists(ctx, tx) {
		return "", "", "", "", modelError("脚本仓库尚未初始化")
	}
	var rawStatus sql.NullString
	var storedDigest sql.NullString
	if scriptID != "" {
		err = tx.QueryRowContext(ctx, `SELECT id, lower(coalesce(type,'shell')), coalesce(content,''), script_status, coalesce(sha256,'') FROM ops_script_t WHERE appid=$1 AND id=$2`, app, scriptID).
			Scan(&id, &scriptType, &content, &rawStatus, &storedDigest)
	} else if fallbackContent != "" {
		err = tx.QueryRowContext(ctx, `SELECT id, lower(coalesce(type,'shell')), coalesce(content,''), script_status, coalesce(sha256,'') FROM ops_script_t WHERE appid=$1 AND content=$2 ORDER BY created_date DESC LIMIT 1`, app, fallbackContent).
			Scan(&id, &scriptType, &content, &rawStatus, &storedDigest)
	} else {
		return "", "", "", "", modelError("未指定要执行的已批准脚本")
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", "", modelError("命令绑定的脚本未在当前环境脚本仓库中登记")
	}
	if err != nil {
		return "", "", "", "", err
	}
	if strings.ToLower(strings.TrimSpace(rawStatus.String)) != "approved" {
		return "", "", "", "", modelError("命令绑定的脚本未处于已批准状态，已禁止执行")
	}
	if scriptType == "" {
		scriptType = "shell"
	}
	sum := sha256.Sum256([]byte(content))
	digest = hex.EncodeToString(sum[:])
	if !strings.EqualFold(strings.TrimSpace(storedDigest.String), digest) {
		return "", "", "", "", modelError("命令绑定的脚本内容与批准时不一致，已禁止执行")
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
	now := time.Now().Format(timeFormat)
	_, err = tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`deployment_doc
 SET payload = payload || jsonb_build_object(
  'runningStatus', $4::text,
  'serviceStatus', $5::text,
  'lastStatusCheckAt', $6::text,
  'statusCheckResults', $7::jsonb
 )
 WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`,
		stackDataFamily, stackID, app, runningStatus, serviceStatus, now, string(rawResults))
	return err
}
