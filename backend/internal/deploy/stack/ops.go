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
func GetTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, app, templateID, templateVersion string) (contract.StackOpsConfig, error) {
	cfg := contract.StackOpsConfig{
		TemplateID:      templateID,
		TemplateVersion: templateVersion,
		Commands:        []contract.StackOpsCommand{},
		StatusChecks:    []contract.StackOpsCheck{},
	}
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
	switch status := strings.ToLower(strings.TrimSpace(raw)); status {
	case "approved", "revoked":
		return status
	default:
		return "unconfirmed"
	}
}

func lookupStackScriptStatusTx(ctx context.Context, tx *sql.Tx, app, scriptID string) (status string, name string, err error) {
	s, err := readScript(ctx, tx, app, scriptID)
	return s.status, s.name, err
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
