package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/store"
)

// 模板配置只对环境中可编辑的当前修订开放。已部署堆栈仍按自身固定的修订读取。
const editableTemplateSQL = ` FROM deploy_template_versions WHERE template_id=$1 AND version=$2 AND live AND source_version_id=''`

// GetTemplateStackOpsTx reads the "堆栈运维" commands and status checks for a
// deployment template version, annotating each command with its script status.
func GetTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, templateID, templateVersion string) (contract.StackOpsConfig, error) {
	var revision string
	if err := tx.QueryRowContext(ctx, "SELECT revision"+editableTemplateSQL, templateID, templateVersion).Scan(&revision); err != nil {
		return contract.StackOpsConfig{}, err
	}
	return editableStackOps(ctx, tx, templateID, templateVersion, revision)
}

// 版本号不变时模板内容和运维配置仍可能变化。修订号来自同一快照中按名称排序的两张列表和模板修订。
func editableStackOps(ctx context.Context, tx *sql.Tx, id, version, revision string) (contract.StackOpsConfig, error) {
	cfg, err := readTemplateStackOps(ctx, tx, id, version, OpsOverview)
	if err != nil {
		return cfg, err
	}
	raw, err := json.Marshal([]any{revision, cfg})
	if err != nil {
		return cfg, err
	}
	cfg.Revision = store.TokenDigest(string(raw))
	return cfg, nil
}

// 下发前在读取原始配置的同一条语句中锁行。脚本按登记编号另行加锁。
func readTemplateStackOps(ctx context.Context, tx *sql.Tx, templateID, templateVersion string, mode OpsRead) (contract.StackOpsConfig, error) {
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
	var err error
	if mode != runChecks {
		cfg.Commands, err = store.Rows(ctx, tx, func(row *sql.Rows, item *contract.StackOpsCommand) error {
			var raw []byte
			var updated time.Time
			if err := row.Scan(&item.ID, &item.CommandName, &item.ScriptID, &item.ScriptName, &item.ScriptStatus, &raw, &item.TimeoutSeconds, &item.ExecUser, &updated); err != nil {
				return err
			}
			if json.Unmarshal(raw, &item.ParamMappings) != nil || item.ParamMappings == nil {
				return ErrCheckConfig
			}
			item.UpdatedAt = updated.UTC().Format(time.RFC3339)
			return nil
		}, `SELECT c.id,c.command_name,c.script_id,coalesce(s.script_name,''),coalesce(s.script_status,'missing'),
 c.param_mappings,c.timeout_seconds,c.exec_user,c.updated_at
 FROM deploy_template_stack_commands c LEFT JOIN ops_scripts s ON s.id=c.script_id
 WHERE c.template_id=$1 AND c.template_version=$2
 ORDER BY c.command_name,c.id`+suffix, templateID, templateVersion)
		if err != nil {
			return cfg, err
		}
	}
	if mode.checks() {
		cfg.StatusChecks, err = store.Rows(ctx, tx, func(row *sql.Rows, item *contract.StackOpsCheck) error {
			var raw []byte
			var updated time.Time
			if err := row.Scan(&item.ID, &item.Name, &item.CheckType, &raw, &item.TimeoutSeconds, &updated); err != nil {
				return err
			}
			config := &item.Config
			if json.Unmarshal(raw, &config) != nil || config == nil {
				return ErrCheckConfig
			}
			item.UpdatedAt = updated.UTC().Format(time.RFC3339)
			return nil
		}, `SELECT id, name, check_type, config, timeout_seconds, updated_at
 FROM deploy_template_stack_checks c
 WHERE template_id=$1 AND template_version=$2
 ORDER BY name, id`+suffix, templateID, templateVersion)
	}
	return cfg, err
}
