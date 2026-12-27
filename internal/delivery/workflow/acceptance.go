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
 WHERE id=$1 AND env_id=$2 AND source_ref=$3 AND kind=$4 FOR SHARE NOWAIT`,
			ref.id, p.EnvID, p.ID, ref.kind).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			if accepting && p.Scenario == ScenarioRollback {
				return rollbackEvidenceError()
			}
			return &GateError{Status: http.StatusConflict, Message: "工程关联的执行或调测记录缺失或不一致，请核对后再操作"}
		}
		if err != nil {
			var state interface{ SQLState() string }
			if errors.As(err, &state) && state.SQLState() == "55P03" {
				return &GateError{Status: http.StatusConflict, Message: "执行或调测记录正在更新，请稍后重试"}
			}
			return planWriteError()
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
	v, err := version.LockProjectVersion(ctx, tx, p.EnvID, p.TargetVersionID)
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

// Read the delivered version under the acceptance transaction. The rollback
// script and SQL chain belong to the source, but the report describes the target.
func rollbackArtifacts(ctx context.Context, tx *sql.Tx, p Project, it PlanItem) (RollbackVersion, error) {
	v := RollbackVersion{VersionID: it.ToVersionID}
	var refsJSON, manifestJSON []byte
	var format int
	err := tx.QueryRowContext(ctx, `SELECT v.version, v.manifest_sha256, v.format_version, v.manifest_json, s.artifact_refs
 FROM delivery_product_versions v JOIN delivery_version_services s ON s.version_id=v.id
 WHERE v.id=$1 AND v.product=$2 AND (v.scope='platform' OR v.env_id=$3) AND v.status='ready' AND s.service_name=$4
 FOR SHARE OF v,s`, v.VersionID, p.Product, p.EnvID, it.ServiceName).Scan(&v.Version, &v.ManifestDigest, &format, &manifestJSON, &refsJSON)
	var refs []string
	if err != nil || v.Version == "" || v.Version != it.ToVersion || !validSHA256(v.ManifestDigest) || json.Unmarshal(refsJSON, &refs) != nil {
		return RollbackVersion{}, rollbackEvidenceError()
	}
	// Verify referenced artifacts against both the imported manifest and the
	// stored version rows. An unrelated artifact from the same product is not evidence.
	expected := make(map[string]string)
	if format == 2 {
		var m version.ManifestV2
		if json.Unmarshal(manifestJSON, &m) != nil || strings.TrimSpace(m.Product) != p.Product || strings.TrimSpace(m.Version) != v.Version {
			return RollbackVersion{}, rollbackEvidenceError()
		}
		idx := slices.IndexFunc(m.Services, func(s version.ServiceSpec) bool { return strings.TrimSpace(s.Name) == it.ServiceName })
		if idx < 0 || !slices.Equal(m.Services[idx].ArtifactRefs, refs) {
			return RollbackVersion{}, rollbackEvidenceError()
		}
		for _, a := range m.Artifactory {
			expected[strings.TrimSpace(a.ID)] = strings.ToLower(strings.TrimSpace(a.ChecksumSHA256))
		}
	}
	for _, ref := range refs {
		a := RollbackArtifact{ArtifactID: ref}
		a.ServiceName = it.ServiceName
		err := tx.QueryRowContext(ctx, `SELECT name, artifact_version, sha256, size_bytes FROM delivery_version_artifacts
 WHERE version_id=$1 AND artifact_id=$2 FOR SHARE`, v.VersionID, ref).Scan(&a.Name, &a.Version, &a.SHA256, &a.Size)
		if err != nil || !validSHA256(a.SHA256) || format == 2 && a.SHA256 != expected[ref] {
			return RollbackVersion{}, rollbackEvidenceError()
		}
		v.Artifacts = append(v.Artifacts, a)
	}
	return v, nil
}

// The execution step key includes the target ID even for SQL rollback, whose
// input versionId is the first *source* of the rollback chain.
func rollbackExecuted(ctx context.Context, tx *sql.Tx, p Project, it PlanItem) bool {
	key := "svc:" + it.ServiceName + ":" + ActionRollback + ":" + it.ToVersionID
	target := it.TargetKey
	if isDatabaseRollback(it) {
		target = "sqlTool:" + key
	}
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT true FROM exec_runs r
 JOIN exec_steps s ON s.run_id=r.id JOIN exec_targets t ON t.run_id=r.id AND t.step_id=s.id
 WHERE r.id=$1 AND r.env_id=$2 AND r.source_ref=$3 AND r.kind=$4 AND r.service_name=$5
 AND s.id=$6 AND s.step_key=$7 AND t.target_key=$8 AND t.status IN ('succeeded','succeeded_with_warnings')
 AND s.input_json->>'envId'=r.env_id AND s.input_json->>'serviceName'=$9
 FOR SHARE OF r,s,t`, it.ExecutionID, p.EnvID, p.ID, execution.KindDeliveryPlan, p.Product,
		it.ExecutionStepID, key, target, it.ServiceName).Scan(&ok)
	return err == nil && ok
}

// Keep one entry per actual target version, in frozen plan order. Several
// instances of the same service share its artifacts but keep distinct item IDs.
func sealRollbackVersions(ctx context.Context, tx *sql.Tx, p Project, snapshot *AcceptanceSnapshot) error {
	if !p.PlanFrozen || ComputePlanDigest(p.Product, p.Scenario, p.TargetVersionID, snapshot.Items) != p.PlanDigest {
		return rollbackEvidenceError()
	}
	index := make(map[string]int)
	seen := make(map[[2]string]bool)
	var names []string
	for _, it := range snapshot.Items {
		if it.Action == ActionSkip || it.Action == ActionCheck || it.Waived || it.ExecutionStatus == execution.StatusSkipped {
			continue
		}
		if it.Action != ActionRollback || !execution.IsSuccessLikeStatus(it.ExecutionStatus) || it.ToVersionID == "" ||
			p.TargetVersionID != "" && p.TargetVersionID != it.ToVersionID || !rollbackExecuted(ctx, tx, p, it) {
			return rollbackEvidenceError()
		}
		id := it.ToVersionID
		key := [2]string{id, it.ServiceName}
		if !seen[key] {
			v, err := rollbackArtifacts(ctx, tx, p, it)
			if err != nil {
				return err
			}
			if i, exists := index[id]; exists {
				snapshot.RollbackVersions[i].Artifacts = append(snapshot.RollbackVersions[i].Artifacts, v.Artifacts...)
			} else {
				index[id] = len(snapshot.RollbackVersions)
				snapshot.RollbackVersions = append(snapshot.RollbackVersions, v)
				names = append(names, v.Version)
			}
			for _, a := range v.Artifacts {
				snapshot.Artifacts = append(snapshot.Artifacts, a.ReportArtifact)
			}
			seen[key] = true
		}
		v := &snapshot.RollbackVersions[index[id]]
		if v.Version != it.ToVersion {
			return rollbackEvidenceError()
		}
		v.PlanItemIDs = append(v.PlanItemIDs, it.ID)
	}
	snapshot.Version, snapshot.VersionID, snapshot.ManifestDigest = strings.Join(names, ", "), "", ""
	if len(snapshot.RollbackVersions) == 1 {
		v := snapshot.RollbackVersions[0]
		snapshot.VersionID, snapshot.ManifestDigest = v.VersionID, v.ManifestDigest
	}
	return nil
}
