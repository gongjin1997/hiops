package previous

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"hiops/internal/cmdb/host"
	"hiops/internal/iam"
	"hiops/internal/node/salt"
	"hiops/internal/store"
	"hiops/internal/upgrade"
)

const managedSaltFilesPrefix = "/opt/hiops/files/"

var legacySaltManagedRoots = []struct {
	prefix string
	root   string
}{
	{prefix: "liveops/files/", root: "/liveops/files"},
	{prefix: "opt/liveops/files/", root: "/opt/liveops/files"},
	{prefix: "var/liveops/files/", root: "/var/liveops/files"},
}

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
	var curSchema string
	if err := r.db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&curSchema); err != nil {
		return nil, err
	}
	envs, err := listRegisteredEnvSchemas(ctx, r.db)
	if err != nil {
		return nil, err
	}

	var totalSendAPITpls, totalSendAPISteps int
	var totalSaltRulesRewritten int
	var totalSaltFilesMoved, totalSaltFilesFailed int
	var allSaltMoves []SaltFileMoveResult
	var totalUnsupportedKitting int
	var totalNativeAssets int

	for _, env := range envs {
		var pendingSaltRules []rewrittenSaltFileRule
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

			// 3b. Collect node_salt_file_rules target paths outside /opt/hiops/files/ without rewriting yet.
			// Rules are finalized atomically per-item after Minion relocation so an interrupted run never loses oldDest.
			if existsInTx(ctx, tx, env.Namespace, "node_salt_file_rules") {
				rules, err := listPendingSaltFileRulesTx(ctx, tx)
				if err != nil {
					return err
				}
				pendingSaltRules = rules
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

		if len(pendingSaltRules) > 0 {
			moves, rewritten, moved, failed, err := r.relocateSaltFilesForEnv(ctx, curSchema, env, pendingSaltRules)
			if err != nil {
				return nil, fmt.Errorf("环境 %s Salt 受管文件迁移记录失败: %w", env.EnvID, err)
			}
			allSaltMoves = append(allSaltMoves, moves...)
			totalSaltRulesRewritten += rewritten
			totalSaltFilesMoved += moved
			totalSaltFilesFailed += failed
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
	r.report.SaltFilesMoved = totalSaltFilesMoved
	r.report.SaltFilesMoveFailed = totalSaltFilesFailed
	if allSaltMoves == nil {
		allSaltMoves = []SaltFileMoveResult{}
	}
	r.report.SaltFileMoves = allSaltMoves
	r.report.UnsupportedKittingFlagged = totalUnsupportedKitting
	r.report.NativeAssetsMigrated = totalNativeAssets

	return map[string]any{
		"environmentsProcessed":     len(envs),
		"sendApiTemplatesFlagged":   totalSendAPITpls,
		"sendApiStepsFlagged":       totalSendAPISteps,
		"saltFileRulesRewritten":    totalSaltRulesRewritten,
		"saltFilesMoved":            totalSaltFilesMoved,
		"saltFilesMoveFailed":       totalSaltFilesFailed,
		"unsupportedKittingFlagged": totalUnsupportedKitting,
		"nativeAssetsMigrated":      totalNativeAssets,
	}, nil
}

type rewrittenSaltFileRule struct {
	appID          string
	assetID        string
	source         string
	oldDest        string
	newDest        string
	sha256         string
	legacyRoot     string
	grantID        string
	masterRevision int64
	ruleVersion    string
}

func listPendingSaltFileRulesTx(ctx context.Context, tx *sql.Tx) ([]rewrittenSaltFileRule, error) {
	rows, err := tx.QueryContext(ctx, `SELECT app_id, asset_id, source, destination, sha256, grant_id::text, master_revision, rule_version::text
 FROM node_salt_file_rules
 WHERE NOT starts_with(destination, $1)
 ORDER BY app_id, asset_id, source, destination`, managedSaltFilesPrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var pending []rewrittenSaltFileRule
	for rows.Next() {
		var rule rewrittenSaltFileRule
		if err := rows.Scan(&rule.appID, &rule.assetID, &rule.source, &rule.oldDest, &rule.sha256,
			&rule.grantID, &rule.masterRevision, &rule.ruleVersion); err != nil {
			return nil, err
		}
		rule.newDest, rule.legacyRoot = rewriteSaltManagedDest(rule.oldDest)
		pending = append(pending, rule)
	}
	return pending, rows.Err()
}

// describeSaltMoveError maps relocation errors to sanitized, operator-safe Chinese
// summaries without echoing raw database, URL, or Salt master error strings.
func describeSaltMoveError(err error) string {
	switch {
	case errors.Is(err, salt.ErrSaltFileLegacyMissing):
		return "旧目录未找到受管文件"
	case errors.Is(err, salt.ErrSaltFileSourceMismatch):
		return "文件内容摘要与已登记规则不一致，已保留原文件"
	case errors.Is(err, salt.ErrSaltFileConflict):
		return "目标路径已存在内容不同的文件，已保留原文件"
	case errors.Is(err, salt.ErrSaltFileLegacyCleanup):
		return "新路径文件与权限已校验通过，但旧路径文件清理未确认"
	case errors.Is(err, salt.ErrSaltFileInvalid):
		return "受管文件路径、权限或链接类型不符合安全要求"
	case errors.Is(err, salt.ErrSaltFileRejected):
		return "Salt 主控鉴权或访问被拒绝"
	case errors.Is(err, salt.ErrSaltFileLookupUnavailable):
		return "Salt 主控不可达或无法读取文件元数据"
	case errors.Is(err, salt.ErrSaltFileUnconfirmed):
		return "Salt 文件复制或属性校验未确认，已保留原文件"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "Salt 主控迁移操作超时或中断"
	default:
		return "Salt 受管文件自动迁移未完成，请人工核对"
	}
}

func (r *runner) relocateSaltFilesForEnv(ctx context.Context, controlSchema string, env envNamespaceEntry, rules []rewrittenSaltFileRule) ([]SaltFileMoveResult, int, int, int, error) {
	var opts []salt.BackendOption
	if r.opts.SaltHTTPClient != nil {
		opts = append(opts, salt.WithHTTPClient(r.opts.SaltHTTPClient))
	}
	var backend *salt.SaltBackend
	if strings.TrimSpace(r.opts.CredentialKey) != "" {
		backend = salt.NewSaltBackend(env.EnvID, r.opts.CredentialKey, opts...)
	}

	results := make([]SaltFileMoveResult, 0, len(rules))
	rewritten, moved, failed := 0, 0, 0

	finalizeRule := func(rule rewrittenSaltFileRule, rewriteRule bool, leftover *upgrade.LeftoverInput) error {
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := store.WithEnvironmentScope(ctx, tx, env.Namespace, func() error {
			if rewriteRule {
				result, err := tx.ExecContext(ctx, `UPDATE node_salt_file_rules SET destination=$5, updated_at=clock_timestamp()
 WHERE app_id=$1 AND asset_id=$2 AND source=$3 AND destination=$4 AND rule_version=$6::uuid
 AND grant_id=$7::uuid AND master_revision=$8 AND sha256=$9`,
					rule.appID, rule.assetID, rule.source, rule.oldDest, rule.newDest, rule.ruleVersion,
					rule.grantID, rule.masterRevision, rule.sha256)
				if err != nil {
					return err
				}
				if changed, err := result.RowsAffected(); err != nil || changed != 1 {
					return errors.New("受管文件规则在迁移期间已变更，请核对原记录")
				}
			}
			if leftover != nil {
				if err := upgrade.UpsertLeftoverTx(ctx, tx, *leftover); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if rewriteRule {
			rewritten++
		}
		return nil
	}

	recordFailure := func(rule rewrittenSaltFileRule, rewriteRule, conflict bool, minionID, errMsg string, partial *salt.MigratedFileProof) error {
		failed++
		res := SaltFileMoveResult{
			EnvironmentID:   env.EnvID,
			AppID:           rule.appID,
			AssetID:         rule.assetID,
			MinionID:        minionID,
			SourcePath:      strings.TrimSpace(rule.oldDest),
			DestinationPath: rule.newDest,
			Status:          "failed",
			Error:           errMsg,
		}
		payload := map[string]any{
			"appId":          rule.appID,
			"assetId":        rule.assetID,
			"source":         rule.source,
			"oldDestination": strings.TrimSpace(rule.oldDest),
			"newDestination": rule.newDest,
			"error":          errMsg,
		}
		if conflict {
			payload["conflict"] = true
		}
		if minionID != "" {
			payload["minionId"] = minionID
		}
		if partial != nil && partial.SHA256 != "" {
			res.SHA256 = partial.SHA256
			res.Mode = partial.Mode
			res.Owner = partial.Owner
			res.Group = partial.Group
			res.RemovedLegacyCopy = partial.RemovedLegacyCopy
			payload["verifiedDestinationSha256"] = partial.SHA256
			payload["verifiedDestinationMode"] = partial.Mode
			payload["verifiedDestinationOwner"] = partial.Owner
			payload["verifiedDestinationGroup"] = partial.Group
			payload["removedLegacyCopy"] = partial.RemovedLegacyCopy
		}
		results = append(results, res)

		reason := fmt.Sprintf("Salt 受管文件规则已迁至 %s，但 Minion 资产 %s 自动迁移动作未完成（%s），请核对并处理旧目录文件 %s", rule.newDest, rule.assetID, errMsg, strings.TrimSpace(rule.oldDest))
		if conflict {
			reason = fmt.Sprintf("Salt 受管文件目标路径 %s 迁往 %s 时存在同名规则冲突，请人工确认并清理旧目录文件", strings.TrimSpace(rule.oldDest), rule.newDest)
		}
		lo := upgrade.LeftoverInput{
			Migration:     144,
			Category:      "salt_file_move_required",
			EnvironmentID: env.EnvID,
			Source:        "node_salt_file_rules",
			ItemKey:       fmt.Sprintf("%s:%s:%s", env.EnvID, rule.assetID, strings.TrimSpace(rule.oldDest)),
			Reason:        reason,
			Payload:       payload,
		}
		return finalizeRule(rule, rewriteRule, &lo)
	}

	for _, rule := range rules {
		var clash bool
		var target salt.SaltTarget
		var found bool
		var targetErr error
		lookupTx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return results, rewritten, moved, failed, err
		}
		lookupErr := store.WithEnvironmentScope(ctx, lookupTx, env.Namespace, func() error {
			if err := lookupTx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM node_salt_file_rules WHERE app_id=$1 AND asset_id=$2 AND source=$3 AND destination=$4
)`, rule.appID, rule.assetID, rule.source, rule.newDest).Scan(&clash); err != nil {
				return err
			}
			if clash || backend == nil || rule.legacyRoot == "" {
				return nil
			}
			target, found, targetErr = salt.SaltTargetByAsset(ctx, lookupTx, controlSchema, env.EnvID, rule.appID, rule.assetID)
			return nil
		})
		_ = lookupTx.Rollback()
		if lookupErr != nil {
			if err := recordFailure(rule, true, false, "", "读取 Salt 受管文件规则状态失败", nil); err != nil {
				return results, rewritten, moved, failed, err
			}
			continue
		}
		if clash {
			if err := recordFailure(rule, false, true, "", "目标路径已存在同名受管文件规则冲突，已保留原规则与原文件", nil); err != nil {
				return results, rewritten, moved, failed, err
			}
			continue
		}
		if backend == nil {
			if err := recordFailure(rule, true, false, "", "未提供凭据主密钥，无法连接已登记的 Salt 主控执行自动迁移", nil); err != nil {
				return results, rewritten, moved, failed, err
			}
			continue
		}
		if rule.legacyRoot == "" {
			if err := recordFailure(rule, true, false, "", "旧目录路径不在受管历史目录范围内，禁止自动跨目录搬迁", nil); err != nil {
				return results, rewritten, moved, failed, err
			}
			continue
		}
		if targetErr != nil {
			if err := recordFailure(rule, true, false, "", "读取 Salt 主机绑定信息失败", nil); err != nil {
				return results, rewritten, moved, failed, err
			}
			continue
		}
		if !found {
			if err := recordFailure(rule, true, false, "", "未找到可用的 Salt Minion 绑定或 HTTPS 主控", nil); err != nil {
				return results, rewritten, moved, failed, err
			}
			continue
		}

		// Enforce the same grant, master revision and registered file contract
		// as the managed-file API. A new binding must not inherit old approvals.
		if target.Grant != rule.grantID || target.Master.Revision != rule.masterRevision ||
			!salt.ValidSaltFileRule(rule.source, rule.newDest, rule.sha256) {
			if err := recordFailure(rule, true, false, "", "文件登记、绑定或主控版本已失效，请重新核对授权", nil); err != nil {
				return results, rewritten, moved, failed, err
			}
			continue
		}
		moveCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		proof, moveErr := backend.RelocateManagedFile(moveCtx, target, rule.legacyRoot, strings.TrimSpace(rule.oldDest), rule.newDest, rule.sha256)
		cancel()
		if moveErr != nil {
			var partial *salt.MigratedFileProof
			if errors.Is(moveErr, salt.ErrSaltFileLegacyCleanup) {
				partial = &proof
			}
			if err := recordFailure(rule, true, false, target.Minion, describeSaltMoveError(moveErr), partial); err != nil {
				return results, rewritten, moved, failed, err
			}
			continue
		}

		if err := finalizeRule(rule, true, nil); err != nil {
			return results, rewritten, moved, failed, err
		}
		moved++
		status := "moved"
		if proof.AlreadyMigrated {
			status = "already_migrated"
		}
		results = append(results, SaltFileMoveResult{
			EnvironmentID:     env.EnvID,
			AppID:             rule.appID,
			AssetID:           rule.assetID,
			MinionID:          target.Minion,
			SourcePath:        proof.SourcePath,
			DestinationPath:   proof.DestinationPath,
			SHA256:            proof.SHA256,
			Mode:              proof.Mode,
			Owner:             proof.Owner,
			Group:             proof.Group,
			Status:            status,
			AlreadyMigrated:   proof.AlreadyMigrated,
			RemovedLegacyCopy: proof.RemovedLegacyCopy,
		})
	}
	return results, rewritten, moved, failed, nil
}

func rewriteSaltManagedDest(dest string) (string, string) {
	trimmed := strings.TrimSpace(dest)
	if strings.HasPrefix(trimmed, managedSaltFilesPrefix) {
		return trimmed, ""
	}
	clean := path.Clean("/" + strings.TrimLeft(trimmed, "/"))
	rel := strings.TrimLeft(clean, "/")
	legacyRoot := ""
	for _, entry := range legacySaltManagedRoots {
		if strings.HasPrefix(rel, entry.prefix) {
			rel = strings.TrimPrefix(rel, entry.prefix)
			legacyRoot = entry.root
			break
		}
	}
	if legacyRoot == "" && strings.HasPrefix(rel, "opt/hiops/files/") {
		rel = strings.TrimPrefix(rel, "opt/hiops/files/")
	}
	if rel == "" || rel == "." {
		rel = "migrated"
		legacyRoot = ""
	}
	return managedSaltFilesPrefix + rel, legacyRoot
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
