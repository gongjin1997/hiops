package workflow

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/delivery/version"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

func reportEvidenceError() error {
	return &GateError{Status: http.StatusUnprocessableEntity, Message: "验收所需的计划、执行记录、版本清单或制品信息缺失或不一致，请核对后重试"}
}

// Call with the project locked. A kernel writer can hold its run while
// waiting for the same project, so never wait for that run. Requiring
// both rows to stay terminal prevents a concurrent retry during closure or verification.
func lockTerminalProjectRuns(ctx context.Context, tx *sql.Tx, p Project, accepting bool) error {
	for _, ref := range []struct{ id, kind string }{
		{p.ExecutionRunID, execution.KindDeliveryPlan},
		{p.VerifyRunID, execution.KindDeliveryVerify},
	} {
		if ref.id == "" {
			continue
		}
		var status string
		err := tx.QueryRowContext(ctx, `SELECT status FROM exec_runs
 WHERE id=$1 AND environment_id=$2 AND source_ref=$3 AND kind=$4 FOR SHARE NOWAIT`,
			ref.id, p.EnvID, p.ID, ref.kind).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			if accepting && p.Scenario == ScenarioRollback {
				return reportEvidenceError()
			}
			return &GateError{Status: http.StatusConflict, Message: "工程关联的执行或调测记录缺失或不一致，请核对后再操作"}
		}
		if err != nil {
			return executionLockError(err)
		}
		if !execution.IsTerminalStatus(status) {
			return &GateError{
				Status: http.StatusConflict, Message: "工程仍有在途执行尚未结束",
				Violations: []httpx.GateViolation{{
					Code:    "execution_in_flight",
					Message: "执行 " + ref.id + " 尚未结束（状态：" + status + "），请先停止执行或处理待核对项",
				}},
			}
		}
	}
	return nil
}

func executionLockError(err error) error {
	var state interface{ SQLState() string }
	if errors.As(err, &state) && state.SQLState() == "55P03" {
		return &GateError{Status: http.StatusConflict, Message: "执行或调测记录正在更新，请稍后重试"}
	}
	return planWriteError()
}

func validSHA256(value string) bool {
	_, err := hex.DecodeString(value)
	return len(value) == sha256.Size*2 && err == nil
}

// Seal the exact target of this project in the acceptance transaction.
// A version disabled for new projects remains valid historical evidence.
func sealReportVersion(ctx context.Context, tx *sql.Tx, p Project, snapshot *AcceptanceSnapshot) error {
	if p.Scenario == ScenarioRollback {
		return sealRollbackVersions(ctx, tx, p, snapshot)
	}
	if p.TargetVersionID == "" {
		return nil
	}
	manifests, err := lockReportManifests(ctx, tx, p.Product, pq.StringArray{p.TargetVersionID})
	if err != nil {
		return err
	}
	v := manifests[p.TargetVersionID]
	if v.version != p.TargetVersion {
		return reportEvidenceError()
	}
	snapshot.ManifestDigest = v.digest
	err = readReportArtifacts(ctx, tx, manifests, func(_ string, a RollbackArtifact) {
		snapshot.Artifacts = append(snapshot.Artifacts, a.ReportArtifact)
	}, `version_id=$1 ORDER BY service_name,artifact_id`, p.TargetVersionID)
	if err == nil && len(snapshot.Artifacts) != len(v.files) {
		return reportEvidenceError()
	}
	return err
}

// A receipt must belong to the same run, step, service, instance and delivered
// version. SQL starts from the original version and ends at the target ID.
func lockRollbackReceipts(ctx context.Context, tx *sql.Tx, p Project, targets []*PlanItem) error {
	ids, keys := make(pq.StringArray, len(targets)), make(pq.StringArray, len(targets))
	for i, it := range targets {
		ids[i], keys[i] = it.ID, it.executionStepKey()
	}

	// 一条计划项最多匹配一条 (step_id, target_key) 回执。环境一律以工程和执行记录为准。
	// 主机及 SQL 步骤还携带环境，容器执行器从执行上下文取环境，实际应用结果保存在 output_json。
	var matched int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
 SELECT t.id FROM unnest($1::text[],$2::text[]) AS planned(id,step_key)
 JOIN delivery_v2_plan_items i ON i.id=planned.id AND i.environment_id=$3 AND i.project_id=$4
 JOIN exec_runs r ON r.id=i.execution_id AND r.environment_id=i.environment_id AND r.source_ref=i.project_id
 JOIN exec_steps s ON s.id=i.execution_step_id AND s.run_id=r.id AND s.step_key=planned.step_key
 JOIN exec_targets t ON t.run_id=r.id AND t.step_id=s.id
   AND t.target_key=CASE WHEN i.target_kind='database' THEN 'sqlTool:'||s.step_key ELSE i.target_key END
 WHERE r.kind=$5 AND r.service_name=$6 AND i.action='rollback'
 AND r.status IN ('succeeded','succeeded_with_warnings','failed','cancelled')
 AND t.status IN ('succeeded','succeeded_with_warnings')
 AND s.input_json->>'serviceName'=i.service_name
 AND CASE i.target_kind
   WHEN 'database' THEN t.target_kind='external' AND s.executor_type='sqlTool'
     AND s.input_json->>'envId'=r.environment_id AND s.input_json->'isRollback'='true'::jsonb
     AND s.input_json#>>'{rollbackChain,-1,toVersionId}'=i.to_version_id
   WHEN 'host' THEN t.target_kind=i.target_kind AND s.executor_type='script'
     AND s.input_json->>'envId'=r.environment_id AND s.input_json->>'action'='rollback'
     AND s.input_json->>'versionId'=i.to_version_id AND s.input_json->>'version'=i.to_version
   WHEN 'container' THEN t.target_kind=i.target_kind AND s.executor_type='containerDeploy'
     AND s.input_json->'managedByWorkflow'='true'::jsonb AND s.input_json->>'product'=r.service_name
     AND s.input_json->>'versionId'=i.to_version_id AND s.input_json->>'version'=i.to_version
     AND i.manifest_revision_id<>'' AND s.input_json->>'manifestRevisionId'=i.manifest_revision_id
     AND i.render_digest<>'' AND s.input_json->>'expectedRenderDigest'=i.render_digest
     AND t.output_json->>'revisionId'=i.manifest_revision_id AND t.output_json->>'renderDigest'=i.render_digest
     AND coalesce(t.output_json->'rolledBack','false'::jsonb)='false'::jsonb
   ELSE false END
 ORDER BY r.id,s.id,t.id FOR SHARE OF i,r,s,t NOWAIT
) AS receipts`, ids, keys, p.EnvID, p.ID, execution.KindDeliveryPlan, p.Product).Scan(&matched)
	if err != nil {
		return executionLockError(err)
	}
	if matched != len(targets) {
		return reportEvidenceError()
	}
	return nil
}

// A shared version can serve many services and hosts. Decode its manifest
// once and retain only the bindings used by the report.
type reportManifest struct {
	version, digest string
	refs            map[string][]string
	files           map[string]ReportArtifact
}

func readEvidence(ctx context.Context, tx *sql.Tx, read func(*sql.Rows) error, query string, args ...any) error {
	err := store.EachRow(ctx, tx, read, query, args...)
	if _, ok := errors.AsType[*GateError](err); err != nil && !ok {
		return planWriteError()
	}
	return err
}

func lockReportManifests(ctx context.Context, tx *sql.Tx, product string, ids pq.StringArray) (map[string]reportManifest, error) {
	out := make(map[string]reportManifest, len(ids))
	err := readEvidence(ctx, tx, func(rows *sql.Rows) error {
		var id string
		var v reportManifest
		var raw []byte
		if err := rows.Scan(&id, &v.version, &v.digest, &raw); err != nil {
			return err
		}
		var m version.ManifestV2
		if v.version == "" || !validSHA256(v.digest) || json.Unmarshal(raw, &m) != nil || m.FormatVersion != 2 ||
			strings.TrimSpace(m.Product) != product || strings.TrimSpace(m.Version) != v.version {
			return reportEvidenceError()
		}
		v.refs = make(map[string][]string, len(m.Services))
		for _, svc := range m.Services {
			name := strings.TrimSpace(svc.Name)
			if _, exists := v.refs[name]; exists {
				return reportEvidenceError()
			}
			v.refs[name] = svc.ArtifactRefs
		}
		v.files = make(map[string]ReportArtifact, len(m.Artifactory))
		for _, a := range m.Artifactory {
			key := strings.TrimSpace(a.ID)
			if _, exists := v.files[key]; key == "" || exists {
				return reportEvidenceError()
			}
			v.files[key] = ReportArtifact{ServiceName: strings.TrimSpace(a.ServiceName), Name: a.Name, Version: a.Version, SHA256: strings.ToLower(strings.TrimSpace(a.ChecksumSHA256))}
		}
		out[id] = v
		return nil
	}, `SELECT id,version,manifest_sha256,manifest_json FROM delivery_product_versions
 WHERE product=$1 AND status='ready' AND id=ANY($2::text[]) ORDER BY id FOR SHARE`, product, ids)
	if err != nil {
		return nil, err
	}
	if len(out) != len(ids) {
		return nil, reportEvidenceError()
	}
	return out, nil
}

// Lock only the (version, service) pairs that actually ran. A service in
// another version may have a completely different ordered list of files.
func lockRollbackServices(ctx context.Context, tx *sql.Tx, keys []version.ServiceKey, manifests map[string]reportManifest) error {
	ids, names := make(pq.StringArray, len(keys)), make(pq.StringArray, len(keys))
	for i, key := range keys {
		ids[i], names[i] = key.VersionID, key.Name
	}
	matched := 0
	err := readEvidence(ctx, tx, func(rows *sql.Rows) error {
		var id, name string
		var refs pq.StringArray
		if err := rows.Scan(&id, &name, &refs); err != nil {
			return planWriteError()
		}
		expected, ok := manifests[id].refs[name]
		if !ok || !slices.Equal([]string(refs), expected) {
			return reportEvidenceError()
		}
		matched++
		return nil
	}, `SELECT version_id,service_name,artifact_refs FROM delivery_version_services
 WHERE (version_id,service_name) IN (SELECT * FROM unnest($1::text[],$2::text[]))
 ORDER BY version_id,service_name FOR SHARE`, ids, names)
	if err != nil {
		return err
	}
	if matched != len(keys) {
		return reportEvidenceError()
	}
	return nil
}

// 普通验收读取整个目标版本，回滚只读取实际交付的文件。大小取导入时的实测值。
func readReportArtifacts(ctx context.Context, tx *sql.Tx, manifests map[string]reportManifest, collect func(string, RollbackArtifact), filter string, args ...any) error {
	return readEvidence(ctx, tx, func(rows *sql.Rows) error {
		var id string
		var a RollbackArtifact
		if err := rows.Scan(&id, &a.ArtifactID, &a.ServiceName, &a.Name, &a.Version, &a.SHA256, &a.Size); err != nil {
			return err
		}
		want, ok := manifests[id].files[a.ArtifactID]
		want.Size = a.Size
		if !ok || a.Size < 0 || !validSHA256(a.SHA256) || want != a.ReportArtifact {
			return reportEvidenceError()
		}
		collect(id, a)
		return nil
	}, `SELECT version_id,artifact_id,service_name,name,artifact_version,sha256,size_bytes
 FROM delivery_version_artifacts WHERE `+filter+` FOR SHARE`, args...)
}

type rollbackArtifactKey struct{ versionID, ref string }

func lockRollbackArtifacts(ctx context.Context, tx *sql.Tx, keys []version.ServiceKey, manifests map[string]reportManifest) (map[rollbackArtifactKey]RollbackArtifact, error) {
	var ids, refs pq.StringArray
	files := make(map[rollbackArtifactKey]RollbackArtifact)
	for _, key := range keys {
		for _, ref := range manifests[key.VersionID].refs[key.Name] {
			k := rollbackArtifactKey{key.VersionID, ref}
			if _, exists := files[k]; exists {
				continue
			}
			files[k] = RollbackArtifact{}
			ids = append(ids, key.VersionID)
			refs = append(refs, ref)
		}
	}
	if len(files) == 0 {
		return files, nil
	}
	matched := 0
	err := readReportArtifacts(ctx, tx, manifests, func(id string, a RollbackArtifact) {
		files[rollbackArtifactKey{id, a.ArtifactID}] = a
		matched++
	}, `(version_id,artifact_id) IN (SELECT * FROM unnest($1::text[],$2::text[]))
 ORDER BY version_id,artifact_id`, ids, refs)
	if err != nil {
		return nil, err
	}
	if matched != len(files) {
		return nil, reportEvidenceError()
	}
	return files, nil
}

// Materialize in frozen plan order, independent of database lock order.
// Multiple instances can share files while retaining distinct item IDs.
func sealRollbackVersions(ctx context.Context, tx *sql.Tx, p Project, snapshot *AcceptanceSnapshot) error {
	if !p.PlanFrozen || ComputePlanDigest(p.Product, p.Scenario, p.TargetVersionID, snapshot.Items) != p.PlanDigest {
		return reportEvidenceError()
	}
	targets := make([]*PlanItem, 0, len(snapshot.Items))
	var ids pq.StringArray
	var keys []version.ServiceKey
	index := make(map[string]int)
	seen := make(map[version.ServiceKey]bool)
	for i := range snapshot.Items {
		it := &snapshot.Items[i]
		if it.Action == ActionSkip || it.Action == ActionCheck || it.executionWaived() || it.ExecutionStatus == execution.StatusSkipped {
			continue
		}
		if it.Action != ActionRollback || !execution.IsSuccessLikeStatus(it.ExecutionStatus) || it.ToVersionID == "" ||
			p.TargetVersionID != "" && p.TargetVersionID != it.ToVersionID {
			return reportEvidenceError()
		}
		targets = append(targets, it)
		id := it.ToVersionID
		if _, ok := index[id]; !ok {
			index[id] = len(ids)
			ids = append(ids, id)
		}
		key := version.ServiceKey{VersionID: id, Name: it.ServiceName}
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	snapshot.Version, snapshot.VersionID, snapshot.ManifestDigest = "", "", ""
	if len(targets) == 0 {
		return nil
	}
	if err := lockRollbackReceipts(ctx, tx, p, targets); err != nil {
		return err
	}
	manifests, err := lockReportManifests(ctx, tx, p.Product, ids)
	if err != nil {
		return err
	}
	if err := lockRollbackServices(ctx, tx, keys, manifests); err != nil {
		return err
	}
	files, err := lockRollbackArtifacts(ctx, tx, keys, manifests)
	if err != nil {
		return err
	}

	names := make([]string, len(ids))
	versions := make([]RollbackVersion, len(ids))
	for i, id := range ids {
		m := manifests[id]
		names[i] = m.version
		versions[i] = RollbackVersion{VersionID: id, Version: m.version, ManifestDigest: m.digest}
	}
	for _, it := range targets {
		v := &versions[index[it.ToVersionID]]
		if v.Version != it.ToVersion {
			return reportEvidenceError()
		}
		v.PlanItemIDs = append(v.PlanItemIDs, it.ID)
	}
	for _, key := range keys {
		v := &versions[index[key.VersionID]]
		for _, ref := range manifests[key.VersionID].refs[key.Name] {
			a := files[rollbackArtifactKey{key.VersionID, ref}]
			a.ServiceName = key.Name
			v.Artifacts = append(v.Artifacts, a)
			snapshot.Artifacts = append(snapshot.Artifacts, a.ReportArtifact)
		}
	}
	snapshot.RollbackVersions = versions
	snapshot.Version = strings.Join(names, ", ")
	if len(versions) == 1 {
		snapshot.VersionID, snapshot.ManifestDigest = versions[0].VersionID, versions[0].ManifestDigest
	}
	return nil
}
