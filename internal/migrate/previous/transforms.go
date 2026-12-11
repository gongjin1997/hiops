package previous

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"hiops/internal/cmdb/host"
	"hiops/internal/iam"
	"hiops/internal/store"
	"hiops/internal/upgrade"
)

const managedSaltFilesPrefix = "/opt/hiops/files/"

// retiredVendorBuiltinDictCodes lists retired vendor product/cloud catalog dictionary codes
// seeded by old installations (P1-07 / 迁移对照第 3 节).
var retiredVendorBuiltinDictCodes = map[string]bool{
	"M028620":        true, // B2B云网关
	"M029241":        true, // ROMA Director
	"M022063":        true, // 文件网关
	"M029523":        true, // APIConnect公共服务
	"M028621":        true,
	"M028622":        true,
	"M029242":        true,
	"M029524":        true,
	"CSB_STACK":      true,
	"ROMA_SERVICE":   true,
	"CLOUD_RESOURCE": true,
}

func (r *runner) stepDataTransforms(ctx context.Context) (map[string]any, error) {
	envs, err := listRegisteredEnvSchemas(ctx, r.db)
	if err != nil {
		return nil, err
	}

	var totalSendAPITpls, totalSendAPISteps int
	var totalSaltRulesRewritten int
	var totalUnsupportedKitting int
	var totalNativeAssets int

	for _, env := range envs {
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		err = store.WithEnvironmentScope(ctx, tx, env.Namespace, func() error {
			// 3a. Migrate sendAPI steps with legacy apigSign=true -> authMigrationStatus="需重新配置认证".
			if existsInTx(ctx, tx, env.Namespace, "deploy_templates") {
				tpls, steps, err := MigrateLegacySendAPIStepsTx(ctx, tx)
				if err != nil {
					return err
				}
				totalSendAPITpls += tpls
				totalSendAPISteps += steps
				if tpls > 0 {
					if err := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
						Migration:     144,
						Category:      "sendapi_reauth",
						EnvironmentID: env.EnvID,
						Source:        env.Namespace + ".deploy_templates",
						ItemKey:       env.EnvID + ":sendapi",
						Reason:        fmt.Sprintf("环境 %s 有 %d 个模板共 %d 个 API 调用步骤曾启用原厂网关签名，已标记“需重新配置认证”", env.EnvID, tpls, steps),
						Payload:       map[string]any{"templates": tpls, "steps": steps},
					}); err != nil {
						return err
					}
				}
			}

			// 3b. Rewrite node_salt_file_rules target paths outside /opt/hiops/files/ and record Minion move leftovers.
			if existsInTx(ctx, tx, env.Namespace, "node_salt_file_rules") {
				rewritten, err := migrateSaltFileRulesTx(ctx, tx, env.EnvID)
				if err != nil {
					return err
				}
				totalSaltRulesRewritten += rewritten
			}

			// 3c. Flag legacy vendor packaging kitting versions as "格式不支持".
			if existsInTx(ctx, tx, env.Namespace, "delivery_package_versions") {
				flagged, err := flagUnsupportedKittingFormatsTx(ctx, tx, env.EnvID)
				if err != nil {
					return err
				}
				totalUnsupportedKitting += flagged
			}
			return nil
		})
		if err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("环境 %s 数据转换失败: %w", env.EnvID, err)
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}

		// 3d. Migrate unmigrated native inventory assets into CMDB tables, writing audit directly to audit_env_events.
		migratedAssets, err := migrateNativeInventoryForEnv(ctx, r.db, env.EnvID, env.Namespace, r.state.InstalledAppID)
		if err != nil {
			return nil, fmt.Errorf("环境 %s 原生资产迁移失败: %w", env.EnvID, err)
		}
		totalNativeAssets += migratedAssets
	}

	r.report.SendAPITemplatesFlagged = totalSendAPITpls
	r.report.SendAPIStepsFlagged = totalSendAPISteps
	r.report.SaltFileRulesRewritten = totalSaltRulesRewritten
	r.report.UnsupportedKittingFlagged = totalUnsupportedKitting
	r.report.NativeAssetsMigrated = totalNativeAssets

	return map[string]any{
		"environmentsProcessed":     len(envs),
		"sendApiTemplatesFlagged":   totalSendAPITpls,
		"sendApiStepsFlagged":       totalSendAPISteps,
		"saltFileRulesRewritten":    totalSaltRulesRewritten,
		"unsupportedKittingFlagged": totalUnsupportedKitting,
		"nativeAssetsMigrated":      totalNativeAssets,
	}, nil
}

func migrateSaltFileRulesTx(ctx context.Context, tx *sql.Tx, envID string) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT app_id, asset_id, source, destination
 FROM node_salt_file_rules
 WHERE NOT starts_with(destination, $1)
 ORDER BY app_id, asset_id, source, destination`, managedSaltFilesPrefix)
	if err != nil {
		return 0, err
	}
	type ruleRow struct{ appID, assetID, source, dest string }
	var items []ruleRow
	for rows.Next() {
		var it ruleRow
		if err := rows.Scan(&it.appID, &it.assetID, &it.source, &it.dest); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	rewritten := 0
	for _, it := range items {
		newDest := rewriteSaltManagedDest(it.dest)
		var clash bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM node_salt_file_rules WHERE app_id=$1 AND asset_id=$2 AND source=$3 AND destination=$4
)`, it.appID, it.assetID, it.source, newDest).Scan(&clash); err != nil {
			return rewritten, err
		}
		if clash {
			if err := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
				Migration:     144,
				Category:      "salt_file_move_required",
				EnvironmentID: envID,
				Source:        "node_salt_file_rules",
				ItemKey:       fmt.Sprintf("%s:%s:%s", envID, it.assetID, it.dest),
				Reason:        fmt.Sprintf("Salt 受管文件目标路径 %s 迁往 %s 时存在同名规则冲突，请人工确认并清理旧目录文件", it.dest, newDest),
				Payload:       map[string]any{"appId": it.appID, "assetId": it.assetID, "source": it.source, "oldDestination": it.dest, "newDestination": newDest, "conflict": true},
			}); err != nil {
				return rewritten, err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE node_salt_file_rules SET destination=$5, updated_at=clock_timestamp()
 WHERE app_id=$1 AND asset_id=$2 AND source=$3 AND destination=$4`, it.appID, it.assetID, it.source, it.dest, newDest); err != nil {
			return rewritten, err
		}
		rewritten++
		if err := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
			Migration:     144,
			Category:      "salt_file_move_required",
			EnvironmentID: envID,
			Source:        "node_salt_file_rules",
			ItemKey:       fmt.Sprintf("%s:%s:%s", envID, it.assetID, it.dest),
			Reason:        fmt.Sprintf("Salt 受管文件规则已迁至 %s，启动后需对 Minion 资产 %s 下发移动作业将原文件 %s 迁入新受管目录", newDest, it.assetID, it.dest),
			Payload:       map[string]any{"appId": it.appID, "assetId": it.assetID, "source": it.source, "oldDestination": it.dest, "newDestination": newDest},
		}); err != nil {
			return rewritten, err
		}
	}
	return rewritten, nil
}

func rewriteSaltManagedDest(dest string) string {
	trimmed := strings.TrimSpace(dest)
	if strings.HasPrefix(trimmed, managedSaltFilesPrefix) {
		return trimmed
	}
	clean := path.Clean("/" + strings.TrimLeft(trimmed, "/"))
	rel := strings.TrimLeft(clean, "/")
	for _, oldPrefix := range []string{"opt/liveops/files/", "var/liveops/files/", "opt/hiops/files/"} {
		if strings.HasPrefix(rel, oldPrefix) {
			rel = strings.TrimPrefix(rel, oldPrefix)
			break
		}
	}
	if rel == "" || rel == "." {
		rel = "migrated"
	}
	return managedSaltFilesPrefix + rel
}

func flagUnsupportedKittingFormatsTx(ctx context.Context, tx *sql.Tx, envID string) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, metadata FROM delivery_package_versions ORDER BY created, id`)
	if err != nil {
		return 0, err
	}
	type pkgRow struct {
		id  string
		raw []byte
	}
	var pkgs []pkgRow
	for rows.Next() {
		var p pkgRow
		if err := rows.Scan(&p.id, &p.raw); err != nil {
			rows.Close()
			return 0, err
		}
		pkgs = append(pkgs, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	flagged := 0
	for _, p := range pkgs {
		var meta map[string]any
		if err := json.Unmarshal(p.raw, &meta); err != nil {
			continue
		}
		if !isLegacyVendorKittingManifest(meta) {
			continue
		}
		if cur, _ := meta["formatStatus"].(string); cur != "格式不支持" {
			meta["formatStatus"] = "格式不支持"
			meta["formatMigrationNote"] = "原厂打包清单格式已下线，请按 docs/交付清单格式.md 重新导出后导入"
			updated, err := json.Marshal(meta)
			if err != nil {
				return flagged, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE delivery_package_versions SET metadata=$2::jsonb WHERE id=$1`, p.id, string(updated)); err != nil {
				return flagged, err
			}
		}
		flagged++
		if err := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
			Migration:     144,
			Category:      "unsupported_kitting_format",
			EnvironmentID: envID,
			Source:        "delivery_package_versions",
			ItemKey:       envID + ":" + p.id,
			Reason:        fmt.Sprintf("齐套版本 %s 使用原厂三级打包格式，已标记为“格式不支持”", p.id),
			Payload:       map[string]any{"packageVersionId": p.id},
		}); err != nil {
			return flagged, err
		}
	}
	return flagged, nil
}

func isLegacyVendorKittingManifest(meta map[string]any) bool {
	if meta == nil {
		return false
	}
	if _, ok := meta["solutionName"]; ok {
		return true
	}
	if _, ok := meta["serviceProducts"]; ok {
		return true
	}
	if fmtVal, _ := meta["manifestFormat"].(string); strings.EqualFold(fmtVal, "legacy") || strings.EqualFold(fmtVal, "vendor") || strings.EqualFold(fmtVal, "3level") {
		return true
	}
	if status, _ := meta["formatStatus"].(string); status == "格式不支持" {
		return true
	}
	return false
}

func migrateNativeInventoryForEnv(ctx context.Context, db *sql.DB, envID, envNS, appID string) (int, error) {
	controlTx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer controlTx.Rollback()

	var hasNative bool
	if err := controlTx.QueryRowContext(ctx, `SELECT to_regclass('cmdb_inventory_assets') IS NOT NULL`).Scan(&hasNative); err != nil || !hasNative {
		return 0, nil
	}
	var assetCount int
	if err := controlTx.QueryRowContext(ctx, `SELECT count(*) FROM cmdb_inventory_assets WHERE project_id=$1`, envID).Scan(&assetCount); err != nil || assetCount == 0 {
		return 0, nil
	}

	envTx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer envTx.Rollback()

	var migrated int
	err = store.WithEnvironmentScope(ctx, envTx, envNS, func() error {
		rep, mErr := host.MigrateNativeInventoryToCMDBTx(ctx, controlTx, envTx, envID, appID, "system")
		if mErr != nil {
			return mErr
		}
		if rep != nil {
			migrated = rep.MigratedInstances
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if err := envTx.Commit(); err != nil {
		return 0, err
	}
	if err := controlTx.Commit(); err != nil {
		return 0, err
	}
	return migrated, nil
}

func (r *runner) stepCleanupBuiltinData(ctx context.Context) (map[string]any, error) {
	envs, err := listRegisteredEnvSchemas(ctx, r.db)
	if err != nil {
		return nil, err
	}
	deleted := 0
	retained := 0

	for _, env := range envs {
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		err = store.WithEnvironmentScope(ctx, tx, env.Namespace, func() error {
			if !existsInTx(ctx, tx, env.Namespace, "config_dictionaries") {
				return nil
			}
			rows, err := tx.QueryContext(ctx, `SELECT id, namespace, code, name, coalesce(parent_code,''), coalesce(created_by,'')
 FROM config_dictionaries
 WHERE created_by='installation'
 ORDER BY id`)
			if err != nil {
				return err
			}
			type dictRow struct{ id, ns, code, name, parentCode, createdBy string }
			var candidates []dictRow
			for rows.Next() {
				var d dictRow
				if err := rows.Scan(&d.id, &d.ns, &d.code, &d.name, &d.parentCode, &d.createdBy); err != nil {
					rows.Close()
					return err
				}
				if isRetiredVendorBuiltinDict(d.code, d.name, d.parentCode) {
					candidates = append(candidates, d)
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()

			for _, d := range candidates {
				referenced, refSource, err := isDictCodeReferencedTx(ctx, tx, env.Namespace, d.code)
				if err != nil {
					return err
				}
				if referenced {
					retained++
					if err := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
						Migration:     144,
						Category:      "referenced_legacy_builtin",
						EnvironmentID: env.EnvID,
						Source:        env.Namespace + ".config_dictionaries",
						ItemKey:       env.EnvID + ":" + d.code,
						Reason:        fmt.Sprintf("旧内置字典项 %s（%s）仍被 %s 引用，已保留并列入升级遗留", d.code, d.name, refSource),
						Payload:       map[string]any{"code": d.code, "name": d.name, "parentCode": d.parentCode, "referencedBy": refSource},
					}); err != nil {
						return err
					}
					continue
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM config_dictionaries WHERE id=$1`, d.id); err != nil {
					return err
				}
				deleted++
			}
			return nil
		})
		if err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("环境 %s 内置数据清理失败: %w", env.EnvID, err)
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}

	r.report.DeletedLegacyBuiltins = deleted
	r.report.RetainedLegacyBuiltins = retained
	return map[string]any{
		"deletedLegacyBuiltins":  deleted,
		"retainedLegacyBuiltins": retained,
	}, nil
}

func isRetiredVendorBuiltinDict(code, name, parentCode string) bool {
	if retiredVendorBuiltinDictCodes[code] {
		return true
	}
	if parentCode == "PROD_CONFIG" && strings.HasPrefix(code, "M0") {
		return true
	}
	lowerName := strings.ToLower(name)
	for _, kw := range []string{"roma", "apiconnect", "b2b云网关", "cloud gateway", "csb"} {
		if strings.Contains(lowerName, kw) {
			return true
		}
	}
	return false
}

func isDictCodeReferencedTx(ctx context.Context, tx *sql.Tx, envNS, code string) (bool, string, error) {
	tables := []string{
		"delivery_services",
		"delivery_projects",
		"delivery_artifact_rules",
		"config_items",
		"deploy_templates",
	}
	for _, tbl := range tables {
		if !existsInTx(ctx, tx, envNS, tbl) {
			continue
		}
		var exists bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+tbl+` t WHERE to_jsonb(t)::text LIKE '%' || $1 || '%')`, code).Scan(&exists)
		if err != nil {
			return false, "", err
		}
		if exists {
			return true, tbl, nil
		}
	}
	return false, "", nil
}

func (r *runner) stepVerifyPermissions(ctx context.Context) (map[string]any, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if err := iam.SeedBuiltinRolesTx(ctx, tx); err != nil {
		return nil, err
	}
	summary := PermissionSummary{BindingsByRole: map[string]int{}}

	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM iam_roles WHERE builtin=true`).Scan(&summary.BuiltinRoles); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM iam_users`).Scan(&summary.Users); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM iam_bindings`).Scan(&summary.Bindings); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM iam_bindings WHERE subject_id='demo-user' OR scope_env_id='demo'`).Scan(&summary.DemoBindingsLeft); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM iam_memberships`).Scan(&summary.MembershipViewRows); err != nil {
		return nil, err
	}

	rows, err := tx.QueryContext(ctx, `SELECT r.code, count(b.id)
 FROM iam_roles r LEFT JOIN iam_bindings b ON b.role_id = r.id
 GROUP BY r.code ORDER BY r.code`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var code string
		var cnt int
		if err := rows.Scan(&code, &cnt); err != nil {
			rows.Close()
			return nil, err
		}
		summary.BindingsByRole[code] = cnt
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	r.report.Permissions = summary
	return map[string]any{
		"builtinRoles":       summary.BuiltinRoles,
		"users":              summary.Users,
		"bindings":           summary.Bindings,
		"membershipViewRows": summary.MembershipViewRows,
		"demoBindingsLeft":   summary.DemoBindingsLeft,
	}, nil
}
