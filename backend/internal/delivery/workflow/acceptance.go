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
)

func rollbackEvidenceError() error {
	return &GateError{Status: http.StatusUnprocessableEntity, Message: "回滚计划、执行记录或交付版本证据缺失或不一致，不能验收"}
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
				return rollbackEvidenceError()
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
	v, err := version.LockProjectVersion(ctx, tx, p.TargetVersionID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return planWriteError()
	}
	if err != nil || v.Product != p.Product || v.Version != p.TargetVersion || !validSHA256(v.ManifestSHA256) {
		return &GateError{Status: http.StatusUnprocessableEntity, Message: "目标产品版本、清单摘要与工程记录缺失或不一致，不能验收"}
	}
	snapshot.ManifestDigest = v.ManifestSHA256
	rows, err := tx.QueryContext(ctx, `SELECT service_name, name, artifact_version, sha256, size_bytes
 FROM delivery_version_artifacts WHERE version_id=$1 ORDER BY service_name, artifact_id FOR SHARE`, p.TargetVersionID)
	if err != nil {
		return planWriteError()
	}
	defer rows.Close()
	for rows.Next() {
		var artifact ReportArtifact
		if err := rows.Scan(&artifact.ServiceName, &artifact.Name, &artifact.Version, &artifact.SHA256, &artifact.Size); err != nil {
			return planWriteError()
		}
		snapshot.Artifacts = append(snapshot.Artifacts, artifact)
	}
	if err := rows.Err(); err != nil {
		return planWriteError()
	}
	return nil
}

// A receipt must belong to the same run, step, service, instance and delivered
// version. SQL starts from the original version and ends at the target ID.
func lockRollbackReceipts(ctx context.Context, tx *sql.Tx, p Project, targets []*PlanItem) error {
	n := len(targets)
	runs, steps := make(pq.StringArray, n), make(pq.StringArray, n)
	keys, hosts := make(pq.StringArray, n), make(pq.StringArray, n)
	kinds, services := make(pq.StringArray, n), make(pq.StringArray, n)
	ids, versions := make(pq.StringArray, n), make(pq.StringArray, n)
	for i, it := range targets {
		key := it.executionStepKey()
		host := it.TargetKey
		if isDatabaseRollback(*it) {
			host = "sqlTool:" + key
		}
		runs[i], steps[i] = it.ExecutionID, it.ExecutionStepID
		keys[i], hosts[i] = key, host
		kinds[i], services[i] = it.TargetKind, it.ServiceName
		ids[i], versions[i] = it.ToVersionID, it.ToVersion
	}

	// exec_targets is unique on (step_id, target_key). Each input row can
	// match at most once, so a missing receipt cannot hide behind another.
	var matched int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
 SELECT t.id FROM unnest($1::text[],$2::text[],$3::text[],$4::text[],$5::text[],$6::text[],$7::text[],$8::text[])
 AS i(run_id,step_id,step_key,target_key,kind,service_name,version_id,version_name)
 JOIN exec_runs r ON r.id=i.run_id
 JOIN exec_steps s ON s.id=i.step_id AND s.run_id=r.id AND s.step_key=i.step_key
 JOIN exec_targets t ON t.run_id=r.id AND t.step_id=s.id AND t.target_key=i.target_key
 WHERE r.environment_id=$9 AND r.source_ref=$10 AND r.kind=$11 AND r.service_name=$12
 AND r.status IN ('succeeded','succeeded_with_warnings','failed','cancelled')
 AND t.status IN ('succeeded','succeeded_with_warnings')
 AND s.input_json->>'envId'=r.environment_id AND s.input_json->>'serviceName'=i.service_name
 AND ((i.kind='database' AND t.target_kind='external' AND s.executor_type='sqlTool'
       AND s.input_json->'isRollback'='true'::jsonb
       AND s.input_json#>>'{rollbackChain,-1,toVersionId}'=i.version_id)
   OR (t.target_kind=i.kind AND s.input_json->>'versionId'=i.version_id
       AND s.input_json->>'version'=i.version_name
       AND ((i.kind='host' AND s.executor_type='script' AND s.input_json->>'action'='rollback')
          OR (i.kind='container' AND s.executor_type='containerDeploy'))))
 ORDER BY r.id,s.id,t.id FOR SHARE OF r,s,t NOWAIT
) AS receipts`, runs, steps, keys, hosts, kinds, services, ids, versions,
		p.EnvID, p.ID, execution.KindDeliveryPlan, p.Product).Scan(&matched)
	if err != nil {
		return executionLockError(err)
	}
	if matched != len(targets) {
		return rollbackEvidenceError()
	}
	return nil
}

// A shared version can serve many services and hosts. Decode its manifest
// once and retain only the bindings used by the report.
type rollbackManifest struct {
	version, digest string
	refs            map[string][]string
	checksums       map[string]string
}

func lockRollbackManifests(ctx context.Context, tx *sql.Tx, product string, ids pq.StringArray) (map[string]rollbackManifest, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,version,manifest_sha256,manifest_json
 FROM delivery_product_versions WHERE product=$1 AND status='ready' AND id=ANY($2::text[])
 ORDER BY id FOR SHARE`, product, ids)
	if err != nil {
		return nil, planWriteError()
	}
	defer rows.Close()
	out := make(map[string]rollbackManifest, len(ids))
	for rows.Next() {
		var id string
		var v rollbackManifest
		var raw []byte
		if err := rows.Scan(&id, &v.version, &v.digest, &raw); err != nil {
			return nil, planWriteError()
		}
		var m version.ManifestV2
		if v.version == "" || !validSHA256(v.digest) || json.Unmarshal(raw, &m) != nil ||
			strings.TrimSpace(m.Product) != product || strings.TrimSpace(m.Version) != v.version {
			return nil, rollbackEvidenceError()
		}
		v.refs = make(map[string][]string, len(m.Services))
		for _, svc := range m.Services {
			name := strings.TrimSpace(svc.Name)
			if _, exists := v.refs[name]; exists {
				return nil, rollbackEvidenceError()
			}
			v.refs[name] = svc.ArtifactRefs
		}
		v.checksums = make(map[string]string, len(m.Artifactory))
		for _, a := range m.Artifactory {
			key := strings.TrimSpace(a.ID)
			if _, exists := v.checksums[key]; exists {
				return nil, rollbackEvidenceError()
			}
			v.checksums[key] = strings.ToLower(strings.TrimSpace(a.ChecksumSHA256))
		}
		out[id] = v
	}
	if rows.Err() != nil {
		return nil, planWriteError()
	}
	if len(out) != len(ids) {
		return nil, rollbackEvidenceError()
	}
	return out, nil
}

// Lock only the (version, service) pairs that actually ran. A service in
// another version may have a completely different ordered list of files.
func lockRollbackServices(ctx context.Context, tx *sql.Tx, keys []version.ServiceKey, manifests map[string]rollbackManifest) error {
	ids, names := make(pq.StringArray, len(keys)), make(pq.StringArray, len(keys))
	for i, key := range keys {
		ids[i], names[i] = key.VersionID, key.Name
	}
	rows, err := tx.QueryContext(ctx, `SELECT version_id,service_name,artifact_refs
 FROM delivery_version_services
 WHERE (version_id,service_name) IN (SELECT * FROM unnest($1::text[],$2::text[]))
 ORDER BY version_id,service_name FOR SHARE`, ids, names)
	if err != nil {
		return planWriteError()
	}
	defer rows.Close()
	matched := 0
	for rows.Next() {
		var id, name string
		var raw []byte
		if err := rows.Scan(&id, &name, &raw); err != nil {
			return planWriteError()
		}
		expected, ok := manifests[id].refs[name]
		var refs []string
		if !ok || json.Unmarshal(raw, &refs) != nil || !slices.Equal(refs, expected) {
			return rollbackEvidenceError()
		}
		matched++
	}
	if rows.Err() != nil {
		return planWriteError()
	}
	if matched != len(keys) {
		return rollbackEvidenceError()
	}
	return nil
}

type rollbackArtifactKey struct{ versionID, ref string }

func lockRollbackArtifacts(ctx context.Context, tx *sql.Tx, keys []version.ServiceKey, manifests map[string]rollbackManifest) (map[rollbackArtifactKey]RollbackArtifact, error) {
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
	rows, err := tx.QueryContext(ctx, `SELECT version_id,artifact_id,name,artifact_version,sha256,size_bytes
 FROM delivery_version_artifacts
 WHERE (version_id,artifact_id) IN (SELECT * FROM unnest($1::text[],$2::text[]))
 ORDER BY version_id,artifact_id FOR SHARE`, ids, refs)
	if err != nil {
		return nil, planWriteError()
	}
	defer rows.Close()
	matched := 0
	for rows.Next() {
		var id string
		var a RollbackArtifact
		if err := rows.Scan(&id, &a.ArtifactID, &a.Name, &a.Version, &a.SHA256, &a.Size); err != nil {
			return nil, planWriteError()
		}
		if !validSHA256(a.SHA256) || a.SHA256 != manifests[id].checksums[a.ArtifactID] {
			return nil, rollbackEvidenceError()
		}
		files[rollbackArtifactKey{id, a.ArtifactID}] = a
		matched++
	}
	if rows.Err() != nil {
		return nil, planWriteError()
	}
	if matched != len(files) {
		return nil, rollbackEvidenceError()
	}
	return files, nil
}

// Materialize in frozen plan order, independent of database lock order.
// Multiple instances can share files while retaining distinct item IDs.
func sealRollbackVersions(ctx context.Context, tx *sql.Tx, p Project, snapshot *AcceptanceSnapshot) error {
	if !p.PlanFrozen || ComputePlanDigest(p.Product, p.Scenario, p.TargetVersionID, snapshot.Items) != p.PlanDigest {
		return rollbackEvidenceError()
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
			return rollbackEvidenceError()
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
	manifests, err := lockRollbackManifests(ctx, tx, p.Product, ids)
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
			return rollbackEvidenceError()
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
