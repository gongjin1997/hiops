package previous

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lib/pq"
)

// retiredControlTables lists control-plane tables deleted in P1/P3/P4 that may still exist
// in a pre-refactor database (迁移对照第 3 节、第 4.1 节).
var retiredControlTables = []string{
	"bootstrap_keys",
	"legacy_portal_identity_key",
	"liveops_menu_i18n",
	"relay_legacy_agent_maintenance",
	"relay_node_agent_boot_observations",
	"relay_node_agent_topology",
	"relay_node_role_active",
	"relay_node_role_events",
	"relay_node_role_installs",
	"relay_node_role_operations",
	"relay_node_role_releases",
	"relay_node_role_topology",
	"relay_node_roles",
	"relay_legacy_agent_hosts",
	"relay_legacy_agent_tasks",
}

// retiredEnvTables lists per-environment tables deleted in P1-01/P1-02/P1-03/P3-08/P4-04/P4-12
// that may still exist in public or liveops_env_* schemas of a pre-refactor database.
var retiredEnvTables = []string{
	// 原节点平台 (P1-03)
	"ap_agent_t",
	"ap_business_plugin_t",
	"ap_business_t",
	"ap_host_group_t",
	"ap_hostgroup_agent_t",
	"ap_master_t",
	"ap_operate_log_t",
	"ap_plugin_t",
	"ap_router_t",
	"liveops_agent_cmdb_report",
	"liveops_role_runtime",
	// 服务模型 (P1-02)
	"config_cfg",
	"config_cfg_history",
	"config_env",
	"config_env_history",
	"config_metadata",
	"config_model",
	"config_model_deploy",
	"config_model_detail",
	"config_model_history",
	// 云资源 (P1-01)
	"liveops_appmodel_csb_stack_receipt",
	"liveops_elb_resource_owner",
	// 外部服务注册中心与无用历史表 (P3-08/P4-04/P4-12)
	"application_architecture_t",
	"foundation_notify_message",
	"legacy_cmdb_push",
	"liveops_sql_versions",
	"project_service_config",
	"project_service_config_history",
	"project_service_parameter",
	"project_third_party_dltask",
}

// cloudResourceDocFamilies are retired cloud-resource/order/tenant document families inside liveops_deployment_doc.
var cloudResourceDocFamilies = []string{
	"dp_csb_stack_t",
	"dp_elb_t",
	"dp_cloud_resource_t",
	"dp_iam_account_t",
	"dp_order_t",
	"dp_tenant_t",
	"dp_service_model_t",
}

func (r *runner) stepExportDeletedData(ctx context.Context) (map[string]any, error) {
	var curSchema string
	if err := r.db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&curSchema); err != nil {
		return nil, err
	}
	schemas := []string{curSchema}
	envSchemas, err := listRegisteredEnvSchemas(ctx, r.db)
	if err != nil {
		return nil, err
	}
	seenSchema := map[string]bool{curSchema: true}
	for _, es := range envSchemas {
		if !seenSchema[es.Namespace] {
			seenSchema[es.Namespace] = true
			schemas = append(schemas, es.Namespace)
		}
	}

	// 1. Capture pre-migration row counts across control and all environment schemas.
	preCounts, err := collectSchemaTableCounts(ctx, r.db, schemas)
	if err != nil {
		return nil, err
	}
	r.state.PreTableCounts = preCounts
	r.report.Verification.PreTableCounts = preCounts

	exportRoot := filepath.Join(r.opts.BackupDir, "deleted-data")
	if err := os.MkdirAll(exportRoot, 0700); err != nil {
		return nil, err
	}

	exported := []ExportedTableSummary{}
	totalExportedRows := 0

	// 2. Export retired control-plane tables in current schema.
	for _, tbl := range retiredControlTables {
		sum, ok, err := exportTableJSON(ctx, r.db, curSchema, tbl, exportRoot, "")
		if err != nil {
			return nil, err
		}
		if ok {
			exported = append(exported, sum)
			totalExportedRows += sum.Rows
			if sum.Rows > 0 {
				r.appendPendingLeftover(capturedLeftover{
					Migration:     144,
					Category:      "deleted_table_exported",
					EnvironmentID: "",
					Source:        curSchema + "." + tbl,
					ItemKey:       curSchema + "." + tbl,
					Reason:        fmt.Sprintf("已下线表 %s 已导出至备份目录（共 %d 行）后删除", tbl, sum.Rows),
					Payload:       map[string]any{"rows": sum.Rows, "filePath": sum.FilePath, "sha256": sum.SHA256},
				})
			}
		}
	}

	// 3. Export retired per-environment tables across curSchema and every liveops_env_* / env_* schema.
	for _, sch := range schemas {
		for _, tbl := range retiredEnvTables {
			sum, ok, err := exportTableJSON(ctx, r.db, sch, tbl, exportRoot, "")
			if err != nil {
				return nil, err
			}
			if ok {
				exported = append(exported, sum)
				totalExportedRows += sum.Rows
				if sum.Rows > 0 {
					r.appendPendingLeftover(capturedLeftover{
						Migration:     144,
						Category:      "deleted_table_exported",
						EnvironmentID: sch,
						Source:        sch + "." + tbl,
						ItemKey:       sch + "." + tbl,
						Reason:        fmt.Sprintf("已下线表 %s.%s 已导出至备份目录（共 %d 行）后删除", sch, tbl, sum.Rows),
						Payload:       map[string]any{"rows": sum.Rows, "filePath": sum.FilePath, "sha256": sum.SHA256},
					})
				}
			}
		}
	}

	// 4. Export demo environment rows (projects.id='demo', users.id='demo-user') & cloud resource families in liveops_deployment_doc.
	if sum, ok, err := exportTableJSON(ctx, r.db, curSchema, "projects", exportRoot, `id = 'demo'`); err != nil {
		return nil, err
	} else if ok && sum.Rows > 0 {
		sum.Table = "projects__demo"
		exported = append(exported, sum)
		totalExportedRows += sum.Rows
	}
	if sum, ok, err := exportTableJSON(ctx, r.db, curSchema, "users", exportRoot, `id = 'demo-user'`); err != nil {
		return nil, err
	} else if ok && sum.Rows > 0 {
		sum.Table = "users__demo"
		exported = append(exported, sum)
		totalExportedRows += sum.Rows
	}

	for _, sch := range schemas {
		if tableExistsInSchema(ctx, r.db, sch, "liveops_deployment_doc") {
			quoted := make([]string, len(cloudResourceDocFamilies))
			for i, f := range cloudResourceDocFamilies {
				quoted[i] = "'" + f + "'"
			}
			where := "family IN (" + strings.Join(quoted, ",") + ")"
			if sum, ok, err := exportTableJSON(ctx, r.db, sch, "liveops_deployment_doc", exportRoot, where); err != nil {
				return nil, err
			} else if ok && sum.Rows > 0 {
				sum.Table = "liveops_deployment_doc__cloud_resources"
				exported = append(exported, sum)
				totalExportedRows += sum.Rows
				r.appendPendingLeftover(capturedLeftover{
					Migration:     144,
					Category:      "deleted_cloud_resource_docs",
					EnvironmentID: sch,
					Source:        sch + ".liveops_deployment_doc",
					ItemKey:       sch + ":cloud_resources",
					Reason:        fmt.Sprintf("云资源/租户/订单历史文档（%d 条）已导出并清理", sum.Rows),
					Payload:       map[string]any{"rows": sum.Rows, "filePath": sum.FilePath, "sha256": sum.SHA256},
				})
			}
		}
	}

	// 5. Inspect pre-merge tables BEFORE v112/v115/v119 drop/merge them to capture conflicts for upgrade_leftovers.
	if err := r.capturePreMergeConflicts(ctx, curSchema, schemas); err != nil {
		return nil, err
	}

	r.report.ExportedTables = exported
	r.state.ExportedTables = exported

	return map[string]any{
		"schemasScanned":     len(schemas),
		"preTableCount":      len(preCounts),
		"exportedTables":     len(exported),
		"exportedRows":       totalExportedRows,
		"pendingLeftovers":   len(r.state.PendingLeftovers),
		"exportedDataFolder": exportRoot,
	}, nil
}

func (r *runner) capturePreMergeConflicts(ctx context.Context, curSchema string, schemas []string) error {
	// Capture dictionary merge conflicts (sys_data_dictionary_t vs legacy_deploy_config sharing same code).
	for _, sch := range schemas {
		if tableExistsInSchema(ctx, r.db, sch, "sys_data_dictionary_t") && tableExistsInSchema(ctx, r.db, sch, "legacy_deploy_config") {
			q := fmt.Sprintf(`SELECT d.dic_code, d.dic_name, c.name
 FROM %s.sys_data_dictionary_t d
 JOIN %s.legacy_deploy_config c ON c.code = d.dic_code
 ORDER BY d.dic_code LIMIT 200`, pq.QuoteIdentifier(sch), pq.QuoteIdentifier(sch))
			rows, err := r.db.QueryContext(ctx, q)
			if err == nil {
				for rows.Next() {
					var code, sysName, delName string
					if scanErr := rows.Scan(&code, &sysName, &delName); scanErr == nil {
						r.appendPendingLeftover(capturedLeftover{
							Migration:     112,
							Category:      "dictionary_merge_overlap",
							EnvironmentID: sch,
							Source:        sch + ".sys_data_dictionary_t",
							ItemKey:       sch + ":" + code,
							Reason:        "系统字典与交付字典存在同名编码，已按 space='system'/'delivery' 分空间保留",
							Payload:       map[string]any{"code": code, "systemName": sysName, "deliveryName": delName},
						})
					}
				}
				_ = rows.Err()
				rows.Close()
			}
		}

		// Capture artifact ruleset/rule name overlaps (liveops_path_rule vs delivery_artifact_rules if both exist, or duplicate rule names inside liveops_path_rule).
		if tableExistsInSchema(ctx, r.db, sch, "liveops_path_rule") {
			q := fmt.Sprintf(`SELECT appid, rule_name, count(*)
 FROM %s.liveops_path_rule
 GROUP BY appid, rule_name
 HAVING count(*) > 1
 ORDER BY appid, rule_name LIMIT 200`, pq.QuoteIdentifier(sch))
			rows, err := r.db.QueryContext(ctx, q)
			if err == nil {
				for rows.Next() {
					var appID, name string
					var cnt int
					if scanErr := rows.Scan(&appID, &name, &cnt); scanErr == nil {
						r.appendPendingLeftover(capturedLeftover{
							Migration:     115,
							Category:      "artifact_rule_conflict",
							EnvironmentID: sch,
							Source:        sch + ".liveops_path_rule",
							ItemKey:       sch + ":" + appID + ":" + name,
							Reason:        fmt.Sprintf("制品规则同名冲突（共 %d 条），合并时保留交付侧优先条目", cnt),
							Payload:       map[string]any{"appId": appID, "ruleName": name, "count": cnt},
						})
					}
				}
				_ = rows.Err()
				rows.Close()
			}
		}

		// Capture legacy gateway router/limit conflicts before v119 merge.
		if tableExistsInSchema(ctx, r.db, sch, "legacy_runtime_router") {
			q := fmt.Sprintf(`SELECT count(*) FROM %s.legacy_runtime_router`, pq.QuoteIdentifier(sch))
			var cnt int
			if err := r.db.QueryRowContext(ctx, q).Scan(&cnt); err == nil && cnt > 0 {
				r.appendPendingLeftover(capturedLeftover{
					Migration:     119,
					Category:      "legacy_gateway_merged",
					EnvironmentID: sch,
					Source:        sch + ".legacy_runtime_router",
					ItemKey:       sch + ":legacy_runtime_router",
					Reason:        fmt.Sprintf("原运行时路由表共 %d 条记录已合并至统一 gateway_rules，建议核对上游配置", cnt),
					Payload:       map[string]any{"count": cnt},
				})
			}
		}
	}

	// Capture demo environment & bootstrap_keys present before cleanup.
	if tableExistsInSchema(ctx, r.db, curSchema, "projects") {
		var hasDemo bool
		_ = r.db.QueryRowContext(ctx, fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM %s.projects WHERE id='demo')`, pq.QuoteIdentifier(curSchema))).Scan(&hasDemo)
		if hasDemo {
			r.appendPendingLeftover(capturedLeftover{
				Migration:     144,
				Category:      "demo_environment_removed",
				EnvironmentID: "demo",
				Source:        curSchema + ".projects",
				ItemKey:       "demo",
				Reason:        "演示环境 demo 与演示账号已导出至备份目录并清理（P1-04）",
				Payload:       map[string]any{"projectId": "demo"},
			})
		}
	}
	return nil
}

func (r *runner) appendPendingLeftover(item capturedLeftover) {
	for i := range r.state.PendingLeftovers {
		if r.state.PendingLeftovers[i].Category == item.Category &&
			r.state.PendingLeftovers[i].Source == item.Source &&
			r.state.PendingLeftovers[i].ItemKey == item.ItemKey {
			r.state.PendingLeftovers[i] = item
			return
		}
	}
	r.state.PendingLeftovers = append(r.state.PendingLeftovers, item)
}

func tableExistsInSchema(ctx context.Context, db *sql.DB, schema, table string) bool {
	var ok bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=$1 AND c.relname=$2 AND c.relkind IN ('r','p')
)`, schema, table).Scan(&ok)
	return err == nil && ok
}

func exportTableJSON(ctx context.Context, db *sql.DB, schema, table, exportRoot, whereClause string) (ExportedTableSummary, bool, error) {
	if !tableExistsInSchema(ctx, db, schema, table) {
		return ExportedTableSummary{}, false, nil
	}
	q := fmt.Sprintf(`SELECT row_to_json(t) FROM %s.%s t`, pq.QuoteIdentifier(schema), pq.QuoteIdentifier(table))
	if strings.TrimSpace(whereClause) != "" {
		q += " WHERE " + whereClause
	}
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return ExportedTableSummary{}, false, fmt.Errorf("导出表 %s.%s 失败: %w", schema, table, err)
	}
	defer rows.Close()
	items := []json.RawMessage{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return ExportedTableSummary{}, false, err
		}
		items = append(items, json.RawMessage(append([]byte(nil), raw...)))
	}
	if err := rows.Err(); err != nil {
		return ExportedTableSummary{}, false, err
	}

	schDir := filepath.Join(exportRoot, schema)
	if err := os.MkdirAll(schDir, 0700); err != nil {
		return ExportedTableSummary{}, false, err
	}
	fileName := table + ".json"
	if whereClause != "" {
		fileName = table + "_filtered.json"
	}
	outPath := filepath.Join(schDir, fileName)
	payload, err := json.MarshalIndent(map[string]any{
		"schema": schema,
		"table":  table,
		"where":  whereClause,
		"rows":   len(items),
		"data":   items,
	}, "", "  ")
	if err != nil {
		return ExportedTableSummary{}, false, err
	}
	if err := os.WriteFile(outPath, payload, 0600); err != nil {
		return ExportedTableSummary{}, false, err
	}
	sum := sha256.Sum256(payload)
	return ExportedTableSummary{
		Schema:   schema,
		Table:    table,
		Rows:     len(items),
		FilePath: outPath,
		SHA256:   hex.EncodeToString(sum[:]),
	}, true, nil
}

func collectSchemaTableCounts(ctx context.Context, db *sql.DB, schemas []string) (map[string]int, error) {
	counts := map[string]int{}
	sorted := append([]string(nil), schemas...)
	sort.Strings(sorted)
	for _, sch := range sorted {
		rows, err := db.QueryContext(ctx, `SELECT c.relname
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=$1 AND c.relkind IN ('r','p') AND NOT c.relispartition
 ORDER BY c.relname`, sch)
		if err != nil {
			return nil, err
		}
		var tbls []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return nil, err
			}
			tbls = append(tbls, name)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()

		for _, tbl := range tbls {
			var n int
			q := fmt.Sprintf(`SELECT count(*) FROM %s.%s`, pq.QuoteIdentifier(sch), pq.QuoteIdentifier(tbl))
			if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil {
				return nil, err
			}
			counts[sch+"."+tbl] = n
		}
	}
	return counts, nil
}
