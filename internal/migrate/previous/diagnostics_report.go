package previous

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"sort"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/urlrule"
	"hiops/internal/store"
	"hiops/internal/upgrade"
)

func (r *runner) stepDiagnosticsAndTargetDB(ctx context.Context) (map[string]any, error) {
	diag := DiagnosticLists{
		UnconfirmedScripts:      []map[string]any{},
		ObjectStoresV2Backfill:  []map[string]any{},
		InvalidAPICallRules:     []map[string]any{},
		SendAPITemplatesReauth:  []map[string]any{},
		NodesMissingSigningKey:  []map[string]any{},
		TargetDBLegacySQLTables: []map[string]any{},
	}

	envs, err := listRegisteredEnvSchemas(ctx, r.db)
	if err != nil {
		return nil, err
	}

	for _, env := range envs {
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		err = store.WithEnvironmentScope(ctx, tx, env.Namespace, func() error {
			// 7a. Blank or unconfirmed scripts
			if existsInTx(ctx, tx, env.Namespace, "ops_scripts") {
				rows, err := tx.QueryContext(ctx, `SELECT id, coalesce(appid,''), coalesce(script_name,''), coalesce(type,''), coalesce(script_status,'')
 FROM ops_scripts
 WHERE lower(coalesce(trim(script_status),'')) IN ('', 'unconfirmed')
 ORDER BY id`)
				if err != nil {
					return err
				}
				for rows.Next() {
					var id, appID, name, typ, st string
					if err := rows.Scan(&id, &appID, &name, &typ, &st); err != nil {
						rows.Close()
						return err
					}
					diag.UnconfirmedScripts = append(diag.UnconfirmedScripts, map[string]any{
						"environmentId": env.EnvID, "id": id, "appId": appID, "name": name, "type": typ, "status": st,
					})
				}
				if err := rows.Err(); err != nil {
					rows.Close()
					return err
				}
				rows.Close()
			}

			// 7b. Object store configs with signature_version='v2' (backfilled from blank)
			if existsInTx(ctx, tx, env.Namespace, "delivery_object_stores") {
				rows, err := tx.QueryContext(ctx, `SELECT id, name, host, coalesce(signature_version,'')
 FROM delivery_object_stores
 WHERE lower(coalesce(trim(signature_version),'')) IN ('', 'v2')
 ORDER BY id`)
				if err != nil {
					return err
				}
				for rows.Next() {
					var id, name, host, sig string
					if err := rows.Scan(&id, &name, &host, &sig); err != nil {
						rows.Close()
						return err
					}
					diag.ObjectStoresV2Backfill = append(diag.ObjectStoresV2Backfill, map[string]any{
						"environmentId": env.EnvID, "id": id, "name": name, "host": host, "signatureVersion": sig,
					})
				}
				if err := rows.Err(); err != nil {
					rows.Close()
					return err
				}
				rows.Close()
			}

			// 7c. API call rules failing new structural urlrule validation
			if existsInTx(ctx, tx, env.Namespace, "env_api_call_rules") {
				rows, err := tx.QueryContext(ctx, `SELECT id, app_id, name, https_prefix, auth_type FROM env_api_call_rules ORDER BY id`)
				if err != nil {
					return err
				}
				for rows.Next() {
					var id, appID, name, prefix, authType string
					if err := rows.Scan(&id, &appID, &name, &prefix, &authType); err != nil {
						rows.Close()
						return err
					}
					if _, parseErr := urlrule.ParseHTTPSPrefix(prefix); parseErr != nil {
						diag.InvalidAPICallRules = append(diag.InvalidAPICallRules, map[string]any{
							"environmentId": env.EnvID, "id": id, "appId": appID, "name": name, "httpsPrefix": prefix, "error": parseErr.Error(),
						})
						if err := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
							Migration:     144,
							Category:      "invalid_api_call_rule",
							EnvironmentID: env.EnvID,
							Source:        env.Namespace + ".env_api_call_rules",
							ItemKey:       env.EnvID + ":" + id,
							Reason:        fmt.Sprintf("接口调用规则 %s（%s）不符合新结构化匹配规则：%v", name, prefix, parseErr),
							Payload:       map[string]any{"id": id, "prefix": prefix},
						}); err != nil {
							rows.Close()
							return err
						}
					}
				}
				if err := rows.Err(); err != nil {
					rows.Close()
					return err
				}
				rows.Close()
			}

			// 7d. Deployment templates with sendAPI steps needing auth reconfiguration or failing structural URL validation
			if existsInTx(ctx, tx, env.Namespace, "deploy_templates") {
				rows, err := tx.QueryContext(ctx, `SELECT id, payload FROM deploy_templates WHERE family='dp_appmodel_t' ORDER BY id`)
				if err != nil {
					return err
				}
				type tplEntry struct {
					id  string
					raw []byte
				}
				var tpls []tplEntry
				for rows.Next() {
					var te tplEntry
					if err := rows.Scan(&te.id, &te.raw); err != nil {
						rows.Close()
						return err
					}
					tpls = append(tpls, te)
				}
				if err := rows.Err(); err != nil {
					rows.Close()
					return err
				}
				rows.Close()

				for _, te := range tpls {
					var doc map[string]any
					if err := json.Unmarshal(te.raw, &doc); err != nil {
						continue
					}
					tplName, _ := doc["name"].(string)
					issues := inspectSendAPISteps(doc["steps"])
					for _, iss := range issues {
						iss["environmentId"] = env.EnvID
						iss["templateId"] = te.id
						iss["templateName"] = tplName
						diag.SendAPITemplatesReauth = append(diag.SendAPITemplatesReauth, iss)
					}
					if hasSQLExecuteStep(doc["steps"]) {
						diag.TargetDBLegacySQLTables = append(diag.TargetDBLegacySQLTables, map[string]any{
							"environmentId": env.EnvID,
							"templateId":    te.id,
							"templateName":  tplName,
							"status":        "template_uses_sql_execute_verify_target_db",
						})
					}
				}
			}
			return nil
		})
		if err != nil {
			_ = tx.Rollback()
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}

	// 7e. Nodes lacking a provisioned script signing key
	if tableExistsInSchema(ctx, r.db, "public", "node_agents") || existsInControl(ctx, r.db, "node_agents") {
		rows, err := r.db.QueryContext(ctx, `SELECT id, project_id, name, address, coalesce(script_signing_key_version, 0), script_signing_key_delivered_at
 FROM node_agents
 WHERE retired_at IS NULL AND disabled_at IS NULL
   AND (script_signing_key_enc IS NULL OR length(script_signing_key_enc) = 0 OR script_signing_key_delivered_at IS NULL)
 ORDER BY project_id, id`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, proj, name, addr string
			var keyVer int
			var delivered sql.NullTime
			if err := rows.Scan(&id, &proj, &name, &addr, &keyVer, &delivered); err != nil {
				rows.Close()
				return nil, err
			}
			diag.NodesMissingSigningKey = append(diag.NodesMissingSigningKey, map[string]any{
				"nodeId": id, "environmentId": proj, "name": name, "address": addr,
				"keyVersion": keyVer, "delivered": delivered.Valid,
			})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()

		if len(diag.NodesMissingSigningKey) > 0 {
			tx, err := r.db.BeginTx(ctx, nil)
			if err != nil {
				return nil, err
			}
			for _, node := range diag.NodesMissingSigningKey {
				nodeID := fmt.Sprint(node["nodeId"])
				envID := fmt.Sprint(node["environmentId"])
				if err := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
					Migration:     144,
					Category:      "node_missing_signing_key",
					EnvironmentID: envID,
					Source:        "node_agents",
					ItemKey:       nodeID,
					Reason:        fmt.Sprintf("节点 %s（%s）尚未领取脚本签名密钥，升级启动后将自动一次性下发或请检查节点在线状态", node["name"], node["address"]),
					Payload:       node,
				}); err != nil {
					_ = tx.Rollback()
					return nil, err
				}
			}
			if err := tx.Commit(); err != nil {
				return nil, err
			}
		}
	}

	// 7f. Target databases: detect and rename legacy sql_version / liveops_sql_versions -> hiops_sql_versions (方案 5.6).
	targetDSNs, err := loadTargetDBURLs(r.opts.TargetDBURLFile, r.opts.TargetDBURLs)
	if err != nil {
		return nil, err
	}
	for _, dsn := range targetDSNs {
		entries, err := migrateTargetDBSQLVersionTables(ctx, dsn)
		if err != nil {
			return nil, fmt.Errorf("迁移目标库 SQL 版本表失败: %w", err)
		}
		diag.TargetDBLegacySQLTables = append(diag.TargetDBLegacySQLTables, entries...)
	}

	r.report.Diagnostics = diag
	return map[string]any{
		"unconfirmedScripts":      len(diag.UnconfirmedScripts),
		"objectStoresV2Backfill":  len(diag.ObjectStoresV2Backfill),
		"invalidApiCallRules":     len(diag.InvalidAPICallRules),
		"sendApiTemplatesReauth":  len(diag.SendAPITemplatesReauth),
		"nodesMissingSigningKey":  len(diag.NodesMissingSigningKey),
		"targetDbLegacySqlTables": len(diag.TargetDBLegacySQLTables),
	}, nil
}

func inspectSendAPISteps(raw any) []map[string]any {
	steps, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []map[string]any
	for _, entry := range steps {
		st, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if stepType, _ := st["stepType"].(string); stepType == "sendAPI" {
			stepName, _ := st["name"].(string)
			apiURL, _ := st["url"].(string)
			status, _ := st["authMigrationStatus"].(string)
			if status == apicall.SendAPIAuthMigrationRequired {
				out = append(out, map[string]any{
					"stepName": stepName, "url": apiURL, "reason": "原厂网关签名已移除，需重新配置认证",
				})
			} else if strings.TrimSpace(apiURL) != "" {
				if err := urlrule.ValidateTemplateSyntax(apiURL, true); err != nil {
					out = append(out, map[string]any{
						"stepName": stepName, "url": apiURL, "reason": "请求地址不符合新匹配规则: " + err.Error(),
					})
				}
			}
		}
		out = append(out, inspectSendAPISteps(st["steps"])...)
	}
	return out
}

func hasSQLExecuteStep(raw any) bool {
	steps, ok := raw.([]any)
	if !ok {
		return false
	}
	for _, entry := range steps {
		st, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if stepType, _ := st["stepType"].(string); stepType == "sqlExecute" {
			return true
		}
		if hasSQLExecuteStep(st["steps"]) {
			return true
		}
	}
	return false
}

func loadTargetDBURLs(filePath string, extra []string) ([]string, error) {
	var out []string
	for _, u := range extra {
		if s := strings.TrimSpace(u); s != "" {
			out = append(out, s)
		}
	}
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return out, nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("读取目标库连接文件 (%s) 失败: %w", filePath, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out, sc.Err()
}

func migrateTargetDBSQLVersionTables(ctx context.Context, dsn string) ([]map[string]any, error) {
	tdb, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	defer tdb.Close()

	tx, err := tdb.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var curSchema string
	if err := tx.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&curSchema); err != nil {
		return nil, err
	}
	var results []map[string]any

	for _, legacyName := range []string{"sql_version", "liveops_sql_versions"} {
		if !existsInTx(ctx, tx, curSchema, legacyName) {
			continue
		}
		hasNew := existsInTx(ctx, tx, curSchema, "hiops_sql_versions")
		var rowsBefore int
		if err := tx.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.%s`, pq.QuoteIdentifier(curSchema), pq.QuoteIdentifier(legacyName))).Scan(&rowsBefore); err != nil {
			return nil, err
		}
		if !hasNew {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s.%s RENAME TO hiops_sql_versions`, pq.QuoteIdentifier(curSchema), pq.QuoteIdentifier(legacyName))); err != nil {
				return nil, err
			}
			results = append(results, map[string]any{
				"schema": curSchema, "legacyTable": legacyName, "newTable": "hiops_sql_versions",
				"rows": rowsBefore, "status": "renamed",
			})
		} else {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s.hiops_sql_versions(sql_version, file_name, shasum, execute_type, execute_date)
 SELECT sql_version, coalesce(file_name,''), coalesce(shasum,''), coalesce(execute_type,''), coalesce(execute_date,'')
 FROM %s.%s ON CONFLICT (sql_version) DO NOTHING`, pq.QuoteIdentifier(curSchema), pq.QuoteIdentifier(curSchema), pq.QuoteIdentifier(legacyName))); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DROP TABLE %s.%s`, pq.QuoteIdentifier(curSchema), pq.QuoteIdentifier(legacyName))); err != nil {
				return nil, err
			}
			results = append(results, map[string]any{
				"schema": curSchema, "legacyTable": legacyName, "newTable": "hiops_sql_versions",
				"rows": rowsBefore, "status": "merged_and_dropped",
			})
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return results, nil
}

func existsInControl(ctx context.Context, db *sql.DB, table string) bool {
	var ok bool
	err := db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&ok)
	return err == nil && ok
}

func (r *runner) stepVerifyAndReport(ctx context.Context) (map[string]any, error) {
	var curSchema string
	if err := r.db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&curSchema); err != nil {
		return nil, err
	}
	envs, err := listRegisteredEnvSchemas(ctx, r.db)
	if err != nil {
		return nil, err
	}
	schemas := []string{curSchema}
	for _, e := range envs {
		if e.Namespace != curSchema {
			schemas = append(schemas, e.Namespace)
		}
	}

	postCounts, err := collectSchemaTableCounts(ctx, r.db, schemas)
	if err != nil {
		return nil, err
	}

	// Check for remaining legacy-prefixed tables or schemas.
	remainingLegacyTables := []string{}
	for fullName := range postCounts {
		_, tbl, _ := strings.Cut(fullName, ".")
		if strings.HasPrefix(tbl, "liveops_") || strings.HasPrefix(tbl, "legacy_") || strings.HasPrefix(tbl, "relay_") ||
			strings.HasPrefix(tbl, "ap_") || strings.HasSuffix(tbl, "_t") {
			remainingLegacyTables = append(remainingLegacyTables, fullName)
		}
	}
	sort.Strings(remainingLegacyTables)

	remainingLegacySchemas := []string{}
	sRows, err := r.db.QueryContext(ctx, `SELECT nspname FROM pg_namespace WHERE nspname LIKE 'liveops_env_%' ORDER BY nspname`)
	if err != nil {
		return nil, err
	}
	for sRows.Next() {
		var ns string
		if err := sRows.Scan(&ns); err != nil {
			sRows.Close()
			return nil, err
		}
		remainingLegacySchemas = append(remainingLegacySchemas, ns)
	}
	if err := sRows.Err(); err != nil {
		sRows.Close()
		return nil, err
	}
	sRows.Close()

	// Referential & structural integrity checks.
	integrityIssues := []string{}
	if len(remainingLegacyTables) > 0 {
		integrityIssues = append(integrityIssues, fmt.Sprintf("仍存在旧命名规范表：%s", strings.Join(remainingLegacyTables, ", ")))
	}
	if len(remainingLegacySchemas) > 0 {
		integrityIssues = append(integrityIssues, fmt.Sprintf("仍存在旧环境 schema：%s", strings.Join(remainingLegacySchemas, ", ")))
	}
	var orphanBindings int
	if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM iam_bindings b LEFT JOIN iam_roles r ON r.id=b.role_id WHERE r.id IS NULL`).Scan(&orphanBindings); err != nil {
		return nil, err
	}
	if orphanBindings > 0 {
		integrityIssues = append(integrityIssues, fmt.Sprintf("存在 %d 条孤立的角色绑定（iam_bindings）", orphanBindings))
	}
	var missingEnvSchemas int
	if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM env_storages s WHERE NOT EXISTS (SELECT 1 FROM pg_namespace n WHERE n.nspname = s.namespace)`).Scan(&missingEnvSchemas); err != nil {
		return nil, err
	}
	if missingEnvSchemas > 0 {
		integrityIssues = append(integrityIssues, fmt.Sprintf("存在 %d 条指向不存在 schema 的 env_storages 记录", missingEnvSchemas))
	}
	var auditPartCount int
	if err := r.db.QueryRowContext(ctx, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=current_schema() AND c.relname IN ('audit_platform_logs','audit_env_events') AND c.relkind='p'`).Scan(&auditPartCount); err != nil {
		return nil, err
	}
	if auditPartCount != 2 {
		integrityIssues = append(integrityIssues, fmt.Sprintf("统一审计表未处于分区状态（实际分区表数=%d）", auditPartCount))
	}

	r.report.Verification = VerificationSummary{
		PreTableCounts:            r.state.PreTableCounts,
		PostTableCounts:           postCounts,
		RemainingLegacyTables:     remainingLegacyTables,
		RemainingLegacyEnvSchemas: remainingLegacySchemas,
		IntegrityIssues:           integrityIssues,
		Passed:                    len(integrityIssues) == 0,
	}

	// Load all recorded upgrade_leftovers for the report.
	leftoversResp, err := upgrade.ListLeftovers(ctx, r.db, upgrade.LeftoverFilter{IncludeResolved: true, Limit: 200})
	if err != nil {
		return nil, err
	}
	r.report.Leftovers = leftoversResp.Items

	// Record signed platform audit event for the upgrade run.
	r.ensureAuditReady(ctx)
	if err := audit.RecordPlatform(ctx, r.db, audit.Event{
		ActorType:    "system",
		ActorID:      "hiops-migrate",
		ActorName:    "hiops-migrate",
		Action:       "system.upgrade.from_previous",
		ResourceType: "platform_upgrade",
		ResourceID:   r.report.RunID,
		Outcome:      boolOutcome(r.report.Verification.Passed),
		Detail: map[string]any{
			"runId":                  r.report.RunID,
			"installedEnvironment":   r.report.InstalledEnvironment,
			"v125AuditPartitionMs":   r.report.V125AuditPartitionMs,
			"exportedTables":         len(r.report.ExportedTables),
			"droppedRetiredTables":   len(r.report.DroppedRetiredTables),
			"saltFileRulesRewritten": r.report.SaltFileRulesRewritten,
			"saltFilesMoved":         r.report.SaltFilesMoved,
			"saltFilesMoveFailed":    r.report.SaltFilesMoveFailed,
			"leftoverCount":          len(r.report.Leftovers),
			"integrityPassed":        r.report.Verification.Passed,
		},
	}); err != nil {
		return nil, fmt.Errorf("写入升级平台审计失败: %w", err)
	}

	if !r.report.Verification.Passed {
		return map[string]any{"passed": false, "issues": integrityIssues},
			fmt.Errorf("升级后完整性校验未通过：%s", strings.Join(integrityIssues, "；"))
	}

	return map[string]any{
		"passed":         true,
		"postTableCount": len(postCounts),
		"leftoverCount":  len(r.report.Leftovers),
		"jsonReportPath": r.report.JSONReportPath,
		"htmlReportPath": r.report.HTMLReportPath,
	}, nil
}

// Serialize the completed verification result before marking the step durable.
// The duration covers verification and audit, excluding publication of the report itself.
func (r *runner) writeReports() error {
	data, err := json.MarshalIndent(r.report, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(r.report.JSONReportPath, data, 0600); err != nil {
		return err
	}
	return os.WriteFile(r.report.HTMLReportPath, []byte(renderHTMLReport(r.report)), 0600)
}

func boolOutcome(ok bool) string {
	if ok {
		return "success"
	}
	return "failure"
}

func renderHTMLReport(rep *Report) string {
	var b strings.Builder
	b.WriteString("<!DOCTYPE html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">")
	b.WriteString("<title>Hand Infra OPS 升级迁移报告</title>")
	b.WriteString("<style>body{font-family:system-ui,sans-serif;max-width:1100px;margin:24px auto;padding:0 16px;color:#1f2937}h1,h2{color:#111827}table{border-collapse:collapse;width:100%;margin:12px 0 24px}th,td{border:1px solid #d1d5db;padding:6px 10px;text-align:left;font-size:13px}th{background:#f3f4f6}.ok{color:#059669;font-weight:600}.bad{color:#dc2626;font-weight:600}</style>")
	b.WriteString("</head><body>")
	fmt.Fprintf(&b, "<h1>Hand Infra OPS 升级迁移报告</h1>")
	statusClass := "ok"
	statusText := "通过"
	if !rep.Verification.Passed {
		statusClass = "bad"
		statusText = "存在异常"
	}
	fmt.Fprintf(&b, "<p>任务编号：<code>%s</code> | 安装环境：<code>%s</code> | 校验结论：<span class=\"%s\">%s</span> | 迁移 v125（审计表转分区）耗时：<strong>%d ms</strong></p>",
		html.EscapeString(rep.RunID), html.EscapeString(rep.InstalledEnvironment), statusClass, statusText, rep.V125AuditPartitionMs)

	b.WriteString("<h2>一、升级步骤与耗时</h2><table><tr><th>步骤</th><th>状态</th><th>耗时 (ms)</th><th>续跑</th></tr>")
	for _, st := range rep.Steps {
		fmt.Fprintf(&b, "<tr><td>%s</td><td>%s</td><td>%d</td><td>%t</td></tr>",
			html.EscapeString(st.Step), html.EscapeString(st.Status), st.DurationMs, st.Resumed)
	}
	b.WriteString("</table>")

	b.WriteString("<h2>二、已导出并清理的历史数据表</h2><table><tr><th>Schema</th><th>表名</th><th>导出行数</th><th>SHA-256</th></tr>")
	for _, ex := range rep.ExportedTables {
		fmt.Fprintf(&b, "<tr><td>%s</td><td>%s</td><td>%d</td><td><code>%s</code></td></tr>",
			html.EscapeString(ex.Schema), html.EscapeString(ex.Table), ex.Rows, html.EscapeString(ex.SHA256))
	}
	b.WriteString("</table>")

	b.WriteString("<h2>三、升级后诊断与待核对清单</h2><ul>")
	fmt.Fprintf(&b, "<li>未确认/状态为空脚本：%d 条</li>", len(rep.Diagnostics.UnconfirmedScripts))
	fmt.Fprintf(&b, "<li>显式回填签名版本 v2 的对象存储配置：%d 条</li>", len(rep.Diagnostics.ObjectStoresV2Backfill))
	fmt.Fprintf(&b, "<li>不符合新匹配规则的接口调用规则：%d 条</li>", len(rep.Diagnostics.InvalidAPICallRules))
	fmt.Fprintf(&b, "<li>需重新配置认证或修正地址的 sendAPI 模板步骤：%d 条</li>", len(rep.Diagnostics.SendAPITemplatesReauth))
	fmt.Fprintf(&b, "<li>尚未领取脚本签名密钥的在线节点：%d 个</li>", len(rep.Diagnostics.NodesMissingSigningKey))
	fmt.Fprintf(&b, "<li>数据库脚本目标库旧版本表检测/改名记录：%d 条</li>", len(rep.Diagnostics.TargetDBLegacySQLTables))
	b.WriteString("</ul>")

	b.WriteString("<h2>四、配置迁移与丢弃项</h2>")
	fmt.Fprintf(&b, "<p>导入集成：%s | 导入系统设置：%d 项 | 接口调用规则：%d | 堆栈检查：%d | 堆栈命令：%d | 未能自动导入堆栈项：%d</p>",
		html.EscapeString(strings.Join(rep.ConfigMigration.ImportedIntegrations, ", ")),
		len(rep.ConfigMigration.ImportedSystemSettings),
		rep.ConfigMigration.ImportedAPICallRules,
		rep.ConfigMigration.ImportedStackChecks,
		rep.ConfigMigration.ImportedStackCommands,
		rep.ConfigMigration.UnimportedStackItems)
	if rep.ConfigMigration.DraftConfigPath != "" {
		fmt.Fprintf(&b, "<p>新启动配置草稿：<code>%s</code></p>", html.EscapeString(rep.ConfigMigration.DraftConfigPath))
	}
	if len(rep.ConfigMigration.DiscardedKeys) > 0 {
		fmt.Fprintf(&b, "<p>已丢弃旧配置项：%s</p>", html.EscapeString(strings.Join(rep.ConfigMigration.DiscardedKeys, ", ")))
	}

	b.WriteString("<h2>五、权限迁移汇总</h2>")
	fmt.Fprintf(&b, "<p>内置角色：%d | 用户数：%d | 角色绑定数：%d | 成员只读视图行数：%d | 演示绑定残留：%d</p>",
		rep.Permissions.BuiltinRoles, rep.Permissions.Users, rep.Permissions.Bindings, rep.Permissions.MembershipViewRows, rep.Permissions.DemoBindingsLeft)

	if rep.SaltFileRulesRewritten > 0 || len(rep.SaltFileMoves) > 0 {
		b.WriteString("<h2>五（续）、Salt 受管文件迁移</h2>")
		fmt.Fprintf(&b, "<p>规则改写：%d | Minion 自动迁移成功：%d | 失败并转入升级遗留：%d</p>",
			rep.SaltFileRulesRewritten, rep.SaltFilesMoved, rep.SaltFilesMoveFailed)
		if len(rep.SaltFileMoves) > 0 {
			b.WriteString("<table><tr><th>环境</th><th>资产</th><th>Minion</th><th>原路径</th><th>新路径</th><th>权限/属主</th><th>SHA-256</th><th>状态</th></tr>")
			for _, mv := range rep.SaltFileMoves {
				permOwner := ""
				if mv.Mode != "" || mv.Owner != "" || mv.Group != "" {
					permOwner = fmt.Sprintf("%s %s:%s", mv.Mode, mv.Owner, mv.Group)
				}
				status := mv.Status
				if mv.Error != "" {
					status = status + " (" + mv.Error + ")"
				}
				fmt.Fprintf(&b, "<tr><td>%s</td><td>%s</td><td>%s</td><td><code>%s</code></td><td><code>%s</code></td><td>%s</td><td><code>%s</code></td><td>%s</td></tr>",
					html.EscapeString(mv.EnvironmentID), html.EscapeString(mv.AssetID), html.EscapeString(mv.MinionID),
					html.EscapeString(mv.SourcePath), html.EscapeString(mv.DestinationPath),
					html.EscapeString(permOwner), html.EscapeString(mv.SHA256), html.EscapeString(status))
			}
			b.WriteString("</table>")
		}
	}

	b.WriteString("<h2>六、升级遗留记录（upgrade_leftovers）</h2><table><tr><th>ID</th><th>类别</th><th>环境</th><th>来源</th><th>条目</th><th>说明</th></tr>")
	for _, lo := range rep.Leftovers {
		fmt.Fprintf(&b, "<tr><td>%d</td><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td>%s</td></tr>",
			lo.ID, html.EscapeString(lo.Category), html.EscapeString(lo.EnvironmentID), html.EscapeString(lo.Source), html.EscapeString(lo.ItemKey), html.EscapeString(lo.Reason))
	}
	b.WriteString("</table>")

	b.WriteString("</body></html>")
	return b.String()
}
