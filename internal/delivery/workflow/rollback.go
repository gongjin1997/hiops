package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/execution"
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

// Resolve legacy version strings only when they identify one ready version
// visible to this environment. Never fall back from a stale ID to a name.
func instanceVersionID(ctx context.Context, q queryRunner, envID, product, id, name string) (string, error) {
	if id == "" && name == "" {
		return "", errors.New("缺少上一版本信息")
	}
	var matched string
	var count int
	err := q.QueryRowContext(ctx, `SELECT coalesce(min(id),''),count(*) FROM delivery_product_versions
 WHERE product=$1 AND (scope='platform' OR env_id=$2) AND status='ready'
 AND ($3='' OR id=$3) AND ($4='' OR version=$4)`, product, envID, id, name).Scan(&matched, &count)
	if err != nil {
		return "", err
	}
	if count == 0 {
		return "", fmt.Errorf("版本 %s 不存在或与台账不符", name)
	}
	if count != 1 {
		return "", fmt.Errorf("版本 %s 的标识不唯一", name)
	}
	return matched, nil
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
func (s *Service) rollbackHistory(ctx context.Context, live site.LiveInventoryEntry) (map[string]map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT i.to_version_id,i.from_version,i.action
 FROM delivery_v2_plan_items i JOIN delivery_v2_projects p ON p.id=i.project_id AND p.env_id=i.env_id
 JOIN delivery_product_versions v ON v.id=i.to_version_id AND v.product=p.product AND v.version=i.to_version
 WHERE i.env_id=$1 AND p.product=$2 AND i.service_name=$3 AND i.target_key=$4 AND i.target_kind='database'
 AND i.execution_status IN ('succeeded','succeeded_with_warnings') AND NOT i.waived
 AND ((i.action IN ('install','upgrade','scale_out') AND i.from_version<>'' AND i.from_version<>i.to_version)
 OR (i.action='rollback' AND $5<>'' AND i.execution_id=$5))`,
		live.EnvID, live.Product, live.ServiceName, live.TargetKey, live.LastExecutionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prev := map[string]map[string]bool{}
	for rows.Next() {
		var id, from, action string
		if err := rows.Scan(&id, &from, &action); err != nil {
			return nil, err
		}
		if action == ActionRollback {
			// The ledger copies the old current version on any change, including
			// a rollback. That version has just been undone, not installed.
			if live.PreviousVersion == from {
				return nil, errors.New("台账中的上一版本已被回退，不能作为回退目标")
			}
			continue
		}
		if prev[id] == nil {
			prev[id] = map[string]bool{}
		}
		prev[id][from] = true
	}
	return prev, rows.Err()
}

type databaseVersion struct {
	pv                                version.ProductVersion
	svc                               version.ServiceSpec
	sqlVersion, forwardDigest, digest string
}

func (s *Service) databaseVersion(ctx context.Context, id, service string) (databaseVersion, error) {
	pv, err := s.VersionService.GetVersion(ctx, id)
	if err != nil {
		return databaseVersion{}, err
	}
	sv, ok := serviceSpec(pv, service)
	if !ok || strings.TrimSpace(sv.SQLFile) == "" {
		return databaseVersion{}, fmt.Errorf("版本 %s 缺少数据库服务 %s", pv.Version, service)
	}
	file, content, _, err := version.LoadVersionFileContent(ctx, s.DB, id, service, "sql")
	if err != nil || file != sv.SQLFile || strings.TrimSpace(content) == "" {
		return databaseVersion{}, fmt.Errorf("版本 %s 的 SQL 文件缺失或校验失败", pv.Version)
	}
	sqlVer := sv.SQLVersion
	if sqlVer == "" {
		sqlVer = pv.Version
	}
	// Match the normalized text hashed by dispatchKernelSQLTool on installation.
	sum := sha256.Sum256([]byte(strings.TrimSpace(content)))
	return databaseVersion{pv: pv, svc: sv, sqlVersion: sqlVer, forwardDigest: hex.EncodeToString(sum[:]), digest: computeVersionServiceDigests(pv)[service]}, nil
}

func (s *Service) rollbackChain(ctx context.Context, live site.LiveInventoryEntry, targetID string) ([]SQLRollbackStep, error) {
	if live.VersionID == "" || live.Version == "" || live.SourceStatus == site.LedgerSourceInferred {
		return nil, errors.New("现网版本未经核实")
	}
	id, err := instanceVersionID(ctx, s.DB, live.EnvID, live.Product, live.VersionID, live.Version)
	if err != nil {
		return nil, err
	}
	cur, err := s.databaseVersion(ctx, id, live.ServiceName)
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
		var prevID, prevName string
		if len(chain) == 0 {
			prevID, prevName = live.PreviousVersionID, live.PreviousVersion
			if prevID == "" && prevName == "" {
				return nil, errors.New("现网台账缺少上一版本")
			}
		} else {
			for v := range prevs {
				prevName = v
			}
			if prevName == "" {
				return nil, fmt.Errorf("缺少版本 %s 的成功变更历史", cur.pv.Version)
			}
		}
		prevID, err = instanceVersionID(ctx, s.DB, live.EnvID, live.Product, prevID, prevName)
		if err != nil {
			return nil, err
		}
		prev, err := s.databaseVersion(ctx, prevID, live.ServiceName)
		if err != nil {
			return nil, err
		}
		if len(prevs) > 0 && !prevs[prev.pv.Version] {
			return nil, fmt.Errorf("版本 %s 的变更历史与台账冲突", cur.pv.Version)
		}
		if seen[prev.sqlVersion] {
			return nil, errors.New("回退历史循环或 SQL 版本重复")
		}
		conn, ok := version.ResolveServiceConnection(cur.pv, cur.svc)
		if cur.svc.Connection != "" && (!ok || conn.Name != cur.svc.Connection) {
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
			VersionID: cur.pv.ID, Version: cur.pv.Version, ToVersionID: prevID, SQLFile: path,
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

func (s *Service) planDatabaseRollback(ctx context.Context, it *PlanItem, live site.LiveInventoryEntry) {
	it.TargetKind = "database"
	chain, err := s.rollbackChain(ctx, live, it.ToVersionID)
	if err != nil {
		it.Action, it.ExecutionStatus, it.CheckStatus = ActionSkip, execution.StatusSkipped, "passed"
		it.ArtifactRef, it.ArtifactDigest = "", ""
		it.Reason = databaseSkipPrefix + err.Error()
		return
	}
	it.Action = ActionRollback
	it.ScriptName = chain[0].SQLFile
	it.ArtifactRef = chain[0].ArtifactRef
	it.ArtifactDigest = rollbackDigest(chain)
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
		"connectionRef":      first.Connection.RegisteredName(),
		"connectionUrlParam": first.Connection.URLParam, "connectionUserParam": first.Connection.UserParam, "connectionPasswordParam": first.Connection.PasswordParam,
	}
}

// LoadRollbackDispatch verifies the queued chain against both the stored plan
// and current instance history. All files are loaded and hashed before SQL #1.
func (s *Service) LoadRollbackDispatch(ctx context.Context, req execution.DispatchRequest, serviceName, snapshotID string, queued []SQLRollbackStep) ([]SQLRollbackStep, error) {
	var proj Project
	var it PlanItem
	proj.EnvID = req.EnvID
	err := s.DB.QueryRowContext(ctx, `SELECT p.product,i.service_name,i.target_key,i.from_version,i.to_version_id,i.artifact_digest
 FROM delivery_v2_plan_items i JOIN delivery_v2_projects p ON p.id=i.project_id AND p.env_id=i.env_id
 WHERE i.env_id=$1 AND i.execution_id=$2 AND i.execution_step_id=$3 AND i.action='rollback' AND i.target_kind='database'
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
