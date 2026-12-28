package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"hiops/internal/deploy/contract"
)

// GetTemplateStackOpsTx reads the "堆栈运维" commands and status checks for a
// deployment template version, annotating each command with its script status.
func GetTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, env, templateID, templateVersion string) (contract.StackOpsConfig, error) {
	return readTemplateStackOps(ctx, tx, env, templateID, templateVersion, OpsOverview)
}

// 下发前在读取原始配置的同一条语句中锁行。脚本按登记编号另行加锁。
func readTemplateStackOps(ctx context.Context, tx *sql.Tx, env, templateID, templateVersion string, mode OpsRead) (contract.StackOpsConfig, error) {
	suffix := ""
	if mode.locks() {
		suffix = " FOR SHARE OF c"
	}
	cfg := contract.StackOpsConfig{
		TemplateID:      templateID,
		TemplateVersion: templateVersion,
		Commands:        []contract.StackOpsCommand{},
		StatusChecks:    []contract.StackOpsCheck{},
	}
	if mode != runChecks {
		cmdRows, err := tx.QueryContext(ctx, `SELECT c.id,c.command_name,c.script_id,coalesce(s.script_name,''),coalesce(s.script_status,'missing'),
 c.param_mappings,c.timeout_seconds,c.exec_user,c.updated_at
 FROM deploy_template_stack_commands c LEFT JOIN ops_scripts s ON s.appid=c.environment_id AND s.id=c.script_id
 WHERE c.environment_id=$1 AND c.template_id=$2 AND c.template_version=$3
 ORDER BY c.command_name,c.id`+suffix, env, templateID, templateVersion)
		if err != nil {
			return cfg, err
		}
		for cmdRows.Next() {
			var item contract.StackOpsCommand
			var mappingsRaw []byte
			var updatedAt time.Time
			if err := cmdRows.Scan(&item.ID, &item.CommandName, &item.ScriptID, &item.ScriptName, &item.ScriptStatus, &mappingsRaw, &item.TimeoutSeconds, &item.ExecUser, &updatedAt); err != nil {
				cmdRows.Close()
				return cfg, err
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
	}
	if !mode.checks() {
		return cfg, nil
	}
	chkRows, err := tx.QueryContext(ctx, `SELECT id, name, check_type, config, timeout_seconds, updated_at
 FROM deploy_template_stack_checks c
 WHERE environment_id=$1 AND template_id=$2 AND template_version=$3
 ORDER BY name, id`+suffix, env, templateID, templateVersion)
	if err != nil {
		return cfg, err
	}
	defer chkRows.Close()
	for chkRows.Next() {
		var item contract.StackOpsCheck
		var rawCfg []byte
		var updatedAt time.Time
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
