package workflow

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/execution"
	"hiops/internal/store"
)

const (
	databaseSkipPrefix = "数据库不自动回退："
	missingRollback    = "版本未提供回退脚本"
)

// SQLRollbackStep is internal sqlTool input. One plan item and one database
// transaction cover all hops. Never put script bodies or credentials in exec_steps.
type SQLRollbackStep struct {
	VersionID              string                 `json:"versionId"`
	Version                string                 `json:"version"`
	ToVersionID            string                 `json:"toVersionId"`
	SQLFile                string                 `json:"sqlFile"`
	RollbackFromSQLVersion string                 `json:"rollbackFromSqlVersion"`
	SQLVersion             string                 `json:"sqlVersion"`
	RollbackDigest         string                 `json:"rollbackDigest"`
	ForwardDigest          string                 `json:"forwardDigest"`
	TargetSQLDigest        string                 `json:"targetSqlDigest"`
	ArtifactRef            string                 `json:"artifactRef"`
	ArtifactDigest         string                 `json:"artifactDigest"`
	TargetArtifactDigest   string                 `json:"targetArtifactDigest"`
	TimeoutSeconds         int                    `json:"timeoutSeconds"`
	Connection             version.ConnectionSpec `json:"connection"`
	Content                string                 `json:"-"`
}

func rollbackDigest(chain []SQLRollbackStep) string {
	data, _ := json.Marshal(chain)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func serviceSpec(pv version.ProductVersion, name string) (version.ServiceSpec, bool) {
	for _, sv := range pv.Services {
		if sv.Name == name {
			return sv, true
		}
	}
	return version.ServiceSpec{}, false
}

func firstArtifact(sv version.ServiceSpec) string {
	if len(sv.ArtifactRefs) > 0 {
		return sv.ArtifactRefs[0]
	}
	return ""
}

// Only successful forward transitions of this exact instance are evidence.
// Import order, version strings and upgradeFrom (allowed paths) cannot prove
// which versions ran. A rollback itself is not a new forward migration.
func (s *Service) rollbackHistory(ctx context.Context, live site.LiveInventoryEntry) (map[string]map[planVersionRef]bool, error) {
	prev := map[string]map[planVersionRef]bool{}
	err := store.EachRow(ctx, s.DB, func(rows *sql.Rows) error {
		var id, action string
		var from planVersionRef
		if err := rows.Scan(&id, &from.id, &from.label, &action); err != nil {
			return err
		}
		if action == ActionRollback {
			// The ledger copies the old current version on any change, including
			// a rollback. That version has just been undone, not installed.
			if live.PreviousVersion == from.label {
				return errors.New("台账中的上一版本已被回退，不能作为回退目标")
			}
			return nil
		}
		if prev[id] == nil {
			prev[id] = map[planVersionRef]bool{}
		}
		prev[id][from] = true
		return nil
	}, `SELECT DISTINCT i.to_version_id,coalesce(src.id,''),i.from_version,i.action
 FROM delivery_v2_plan_items i JOIN delivery_v2_projects p ON p.id=i.project_id AND p.environment_id=i.environment_id
 LEFT JOIN delivery_product_versions src ON src.product=p.product AND src.version=i.from_version AND src.status='ready'
 JOIN delivery_product_versions v ON v.id=i.to_version_id AND v.product=p.product AND v.version=i.to_version
 WHERE i.environment_id=$1 AND p.product=$2 AND i.service_name=$3 AND i.target_key=$4 AND i.target_kind='database'
 AND i.execution_status IN ('succeeded','succeeded_with_warnings')
 AND (NOT i.waived OR i.check_status='waived')
 AND ((i.action IN ('install','upgrade','scale_out') AND i.from_version<>'' AND i.from_version<>i.to_version)
 OR (i.action='rollback' AND $5<>'' AND i.execution_id=$5))`,
		live.EnvID, live.Product, live.ServiceName, live.TargetKey, live.LastExecutionID)
	return prev, err
}

type databaseVersion struct {
	pv                                version.ProductVersion
	svc                               version.ServiceSpec
	sqlVersion, forwardDigest, digest string
}

func (s *Service) databaseVersion(ctx context.Context, product, service string, ref planVersionRef) (databaseVersion, error) {
	if ref.id == "" || ref.label == "" {
		return databaseVersion{}, errors.New("现网台账缺少完整的版本记录")
	}
	pv, err := s.VersionService.GetReadyVersion(ctx, ref.id)
	if err != nil || pv.Product != product || pv.Version != ref.label {
		return databaseVersion{}, fmt.Errorf("版本 %s 不存在或与台账不符", ref.label)
	}
	sv, ok := serviceSpec(pv, service)
	if !ok || strings.TrimSpace(sv.SQLFile) == "" {
		return databaseVersion{}, fmt.Errorf("版本 %s 缺少数据库服务 %s", pv.Version, service)
	}
	file, content, _, err := version.LoadVersionFileContent(ctx, s.DB, ref.id, service, "sql")
	if err != nil || file != sv.SQLFile || strings.TrimSpace(content) == "" {
		return databaseVersion{}, fmt.Errorf("版本 %s 的 SQL 文件缺失或校验失败", pv.Version)
	}
	sqlVer := sv.SQLVersion
	if sqlVer == "" {
		sqlVer = pv.Version
	}
	// Match the normalized text hashed by dispatchKernelSQLTool on installation.
	sum := sha256.Sum256([]byte(strings.TrimSpace(content)))
	return databaseVersion{pv: pv, svc: sv, sqlVersion: sqlVer, forwardDigest: hex.EncodeToString(sum[:]), digest: version.ComputeServiceComponentDigests(pv)[service].Combined}, nil
}

func (s *Service) rollbackChain(ctx context.Context, live site.LiveInventoryEntry, targetID string) ([]SQLRollbackStep, error) {
	cur, err := s.databaseVersion(ctx, live.Product, live.ServiceName, planVersionRef{live.VersionID, live.Version})
	if err != nil {
		return nil, err
	}
	if live.ArtifactDigest != "" && live.ArtifactDigest != cur.digest {
		return nil, errors.New("现网制品摘要与版本不符")
	}
	history, err := s.rollbackHistory(ctx, live)
	if err != nil {
		return nil, err
	}
	var chain []SQLRollbackStep
	seen := map[string]bool{}
	for cur.pv.ID != targetID {
		seen[cur.sqlVersion] = true
		path := strings.TrimSpace(cur.svc.SQLRollbackFile)
		if path == "" {
			if len(chain) == 0 {
				return nil, errors.New(missingRollback)
			}
			return nil, fmt.Errorf("%s（%s）", missingRollback, cur.pv.Version)
		}
		file, content, digest, err := version.LoadVersionFileContent(ctx, s.DB, cur.pv.ID, live.ServiceName, "sql_rollback")
		if err != nil || file != path || strings.TrimSpace(content) == "" {
			return nil, fmt.Errorf("版本 %s 的回退文件缺失或校验失败", cur.pv.Version)
		}
		// The live ledger anchors the first hop. Further hops require one
		// unambiguous successful transition for each intermediate version.
		prevs := history[cur.pv.ID]
		if len(prevs) > 1 {
			return nil, fmt.Errorf("版本 %s 存在多个上一版本", cur.pv.Version)
		}
		ref := planVersionRef{live.PreviousVersionID, live.PreviousVersion}
		if len(chain) > 0 {
			if len(prevs) == 0 {
				return nil, fmt.Errorf("缺少版本 %s 的成功变更历史", cur.pv.Version)
			}
			for ref = range prevs {
				break
			}
		} else if len(prevs) > 0 && !prevs[ref] {
			return nil, fmt.Errorf("版本 %s 的变更历史与台账冲突", cur.pv.Version)
		}
		prev, err := s.databaseVersion(ctx, live.Product, live.ServiceName, ref)
		if err != nil {
			return nil, err
		}
		if seen[prev.sqlVersion] {
			return nil, errors.New("回退历史循环或 SQL 版本重复")
		}
		conn, ok := version.ResolveServiceConnection(cur.pv, cur.svc)
		if !ok {
			return nil, fmt.Errorf("版本 %s 缺少数据库连接声明", cur.pv.Version)
		}
		if len(chain) > 0 && chain[0].Connection != conn {
			return nil, errors.New("跨版本数据库连接声明不一致")
		}
		timeout := cur.svc.DeployTimeoutSeconds
		if timeout <= 0 {
			timeout = 300
		}
		chain = append(chain, SQLRollbackStep{
			VersionID: cur.pv.ID, Version: cur.pv.Version, ToVersionID: prev.pv.ID, SQLFile: path,
			RollbackFromSQLVersion: cur.sqlVersion, SQLVersion: prev.sqlVersion,
			RollbackDigest: digest, ForwardDigest: cur.forwardDigest, TargetSQLDigest: prev.forwardDigest,
			ArtifactRef: firstArtifact(cur.svc), ArtifactDigest: cur.digest, TargetArtifactDigest: prev.digest,
			TimeoutSeconds: timeout, Connection: conn, Content: content,
		})
		cur = prev
	}
	if len(chain) == 0 {
		return nil, errors.New("当前已是目标版本")
	}
	return chain, nil
}

func (it *PlanItem) skipDatabaseRollback(reason string) {
	it.ManualRollback = true
	it.skip(databaseSkipPrefix + reason)
}

func (s *Service) planDatabaseRollback(ctx context.Context, it *PlanItem, live site.LiveInventoryEntry) {
	it.TargetKind = "database"
	chain, err := s.rollbackChain(ctx, live, it.ToVersionID)
	if err != nil {
		it.skipDatabaseRollback(err.Error())
		it.ArtifactRef, it.ArtifactDigest = "", ""
		return
	}
	it.Action = ActionRollback
	it.ScriptName = chain[0].SQLFile
	it.ArtifactRef = chain[0].ArtifactRef
	it.ArtifactDigest = rollbackDigest(chain)
	it.rollbackTimeoutSeconds = rollbackTimeout(chain)
	steps := make([]string, 0, len(chain))
	for _, step := range chain {
		steps = append(steps, step.Version+"（"+step.SQLFile+"）")
	}
	it.Reason = "将依次执行数据库回退脚本：" + strings.Join(steps, " → ") + " → " + it.ToVersion
}

func rollbackTimeout(chain []SQLRollbackStep) int {
	timeout := 0
	for _, step := range chain {
		timeout += step.TimeoutSeconds
	}
	return min(timeout, MaxOverallTimeoutSeconds)
}

func rollbackStepInput(proj Project, it PlanItem, chain []SQLRollbackStep, snapshotID string) map[string]any {
	first, last := chain[0], chain[len(chain)-1]
	return map[string]any{
		"envId": proj.EnvID, "serviceName": it.ServiceName, "versionId": first.VersionID, "sqlFile": first.SQLFile,
		"sqlVersion": last.SQLVersion, "isRollback": true, "rollbackFromSqlVersion": first.RollbackFromSQLVersion,
		"timeoutSeconds": rollbackTimeout(chain), "paramSnapshotId": snapshotID, "rollbackChain": chain,
		"connection": first.Connection,
	}
}

// LoadRollbackDispatch verifies the queued chain against both the stored plan
// and current instance history. All files are loaded and hashed before SQL #1.
func (s *Service) LoadRollbackDispatch(ctx context.Context, req execution.DispatchRequest, serviceName, snapshotID string, queued []SQLRollbackStep) ([]SQLRollbackStep, error) {
	var proj Project
	var it PlanItem
	proj.EnvID = req.EnvID
	err := s.DB.QueryRowContext(ctx, `SELECT p.product,i.service_name,i.target_key,i.from_version,i.to_version_id,i.artifact_digest
 FROM delivery_v2_plan_items i JOIN delivery_v2_projects p ON p.id=i.project_id AND p.environment_id=i.environment_id
 WHERE i.environment_id=$1 AND i.execution_id=$2 AND i.execution_step_id=$3 AND i.action='rollback' AND i.target_kind='database'
 AND i.service_name=$4 AND p.param_snapshot_id=$5 AND p.execution_run_id=i.execution_id`,
		req.EnvID, req.RunID, req.StepID, serviceName, snapshotID).Scan(&proj.Product, &it.ServiceName, &it.TargetKey, &it.FromVersion, &it.ToVersionID, &it.ArtifactDigest)
	if err != nil {
		return nil, fmt.Errorf("找不到已绑定的数据库回退计划项：%w", err)
	}
	live, err := s.readLiveSource(ctx, proj, it)
	if err != nil {
		return nil, err
	}
	chain, err := s.rollbackChain(ctx, live, it.ToVersionID)
	if err != nil {
		return nil, err
	}
	if rollbackDigest(chain) != it.ArtifactDigest || rollbackDigest(queued) != it.ArtifactDigest {
		return nil, staleSource(it, "数据库回退链已变更")
	}
	return chain, nil
}
