package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"hiops/internal/deploy/contract"
)

// GetTemplateStackOpsTx reads the "堆栈运维" commands and status checks for a
// deployment template version, annotating each command with its script status.
func GetTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, env, templateID, templateVersion string) (contract.StackOpsConfig, error) {
	cfg := contract.StackOpsConfig{
		TemplateID:      templateID,
		TemplateVersion: templateVersion,
		Commands:        []contract.StackOpsCommand{},
		StatusChecks:    []contract.StackOpsCheck{},
	}
	cmdRows, err := tx.QueryContext(ctx, `SELECT c.id,c.command_name,c.script_id,coalesce(s.script_name,''),s.script_status,s.id IS NOT NULL,
 c.param_mappings,c.timeout_seconds,c.exec_user,c.updated_at
 FROM deploy_template_stack_commands c LEFT JOIN ops_scripts s ON s.appid=c.environment_id AND s.id=c.script_id
 WHERE c.environment_id=$1 AND c.template_id=$2 AND c.template_version=$3
 ORDER BY c.command_name,c.id`, env, templateID, templateVersion)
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
 WHERE environment_id=$1 AND template_id=$2 AND template_version=$3
 ORDER BY name, id`, env, templateID, templateVersion)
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
	switch status := strings.ToLower(strings.TrimSpace(raw)); status {
	case "approved", "revoked":
		return status
	default:
		return "unconfirmed"
	}
}

// LockStackCommand checks the exact command selected before waiting for the
// writer. A deletion, replacement or mapping change must abort this request.
func LockStackCommand(ctx context.Context, tx *sql.Tx, env string, c contract.StackOpsCommand) error {
	mapping, err := json.Marshal(c.ParamMappings)
	if err != nil {
		return err
	}
	var id string
	err = tx.QueryRowContext(ctx, `SELECT id FROM deploy_template_stack_commands
       WHERE environment_id=$1 AND template_id=$2 AND template_version=$3 AND id=$4 AND command_name=$5
         AND script_id=$6 AND exec_user=$7 AND timeout_seconds=$8 AND param_mappings=$9::jsonb FOR SHARE`,
		env, c.TemplateID, c.TemplateVersion, c.ID, c.CommandName, c.ScriptID, c.ExecUser, c.TimeoutSeconds, string(mapping)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCheckChanged
	}
	return err
}
