package site

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"hiops/internal/store"
)

// RecordExecutionSuccessTx updates delivery_live_inventory ONLY when an execution or
// confirmed reconciliation succeeds (方案 6.14 / P5-17). Previous version is preserved
// automatically so Scenario ⑤ rollback always knows the exact prior version!
func (s *Service) RecordExecutionSuccessTx(ctx context.Context, tx *sql.Tx, entry LiveInventoryEntry) error {
	if s.OnBeforeRecordInventoryTx != nil {
		if err := s.OnBeforeRecordInventoryTx(ctx, tx, entry); err != nil {
			return err
		}
	}
	if strings.TrimSpace(entry.EnvID) == "" || strings.TrimSpace(entry.ServiceName) == "" || strings.TrimSpace(entry.TargetKey) == "" {
		return errors.New("现网台账记录缺少 envId / serviceName / targetKey")
	}
	if entry.TargetKind != "container" {
		entry.TargetKind = "host"
	}
	if entry.RunningReplicas <= 0 {
		entry.RunningReplicas = 1
	}
	if entry.SourceStatus == "" {
		entry.SourceStatus = LedgerSourceVerified
	}
	specJSON, _ := json.Marshal(entry.RunningSpec)
	if len(entry.RunningSpec) == 0 {
		specJSON = []byte("{}")
	}
	filesJSON, _ := json.Marshal(entry.ManagedFiles)
	if len(entry.ManagedFiles) == 0 {
		filesJSON = []byte("{}")
	}

	// Preserve current version as previous_version when upgrading to a different version!
	var prevVer, prevVerID string
	_ = tx.QueryRowContext(ctx, `SELECT version, version_id FROM delivery_live_inventory
 WHERE env_id=$1 AND service_name=$2 AND target_key=$3`, entry.EnvID, entry.ServiceName, entry.TargetKey).Scan(&prevVer, &prevVerID)
	if prevVer != "" && prevVer != entry.Version {
		entry.PreviousVersion = prevVer
		entry.PreviousVersionID = prevVerID
	}

	_, err := tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory(
 env_id, service_name, target_key, target_kind, product, version, version_id,
 previous_version, previous_version_id, template_ref, template_version, artifact_digest,
 param_snapshot_digest, running_replicas, running_spec, managed_files, expected_process,
 last_execution_id, last_check_status, last_check_at, source_status, updated_at
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,now())
ON CONFLICT(env_id, service_name, target_key) DO UPDATE SET
 target_kind=EXCLUDED.target_kind,
 product=CASE WHEN EXCLUDED.product<>'' THEN EXCLUDED.product ELSE delivery_live_inventory.product END,
 previous_version=CASE WHEN delivery_live_inventory.version<>'' AND delivery_live_inventory.version<>EXCLUDED.version THEN delivery_live_inventory.version ELSE delivery_live_inventory.previous_version END,
 previous_version_id=CASE WHEN delivery_live_inventory.version_id<>'' AND delivery_live_inventory.version_id<>EXCLUDED.version_id THEN delivery_live_inventory.version_id ELSE delivery_live_inventory.previous_version_id END,
 version=EXCLUDED.version,
 version_id=EXCLUDED.version_id,
 template_ref=EXCLUDED.template_ref,
 template_version=EXCLUDED.template_version,
 artifact_digest=EXCLUDED.artifact_digest,
 param_snapshot_digest=EXCLUDED.param_snapshot_digest,
 running_replicas=EXCLUDED.running_replicas,
 running_spec=EXCLUDED.running_spec,
 managed_files=CASE WHEN EXCLUDED.managed_files<>'{}'::jsonb THEN EXCLUDED.managed_files ELSE delivery_live_inventory.managed_files END,
 expected_process=CASE WHEN EXCLUDED.expected_process<>'' THEN EXCLUDED.expected_process ELSE delivery_live_inventory.expected_process END,
 last_execution_id=EXCLUDED.last_execution_id,
 last_check_status=CASE WHEN EXCLUDED.last_check_status<>'' THEN EXCLUDED.last_check_status ELSE delivery_live_inventory.last_check_status END,
 last_check_at=COALESCE(EXCLUDED.last_check_at, delivery_live_inventory.last_check_at),
 source_status=EXCLUDED.source_status,
 updated_at=now()`,
		entry.EnvID, entry.ServiceName, entry.TargetKey, entry.TargetKind, entry.Product, entry.Version, entry.VersionID,
		entry.PreviousVersion, entry.PreviousVersionID, entry.TemplateRef, entry.TemplateVersion, entry.ArtifactDigest,
		entry.ParamSnapshotDigest, entry.RunningReplicas, specJSON, filesJSON, entry.ExpectedProcess,
		entry.LastExecutionID, entry.LastCheckStatus, entry.LastCheckAt, entry.SourceStatus,
	)
	return err
}

// RecordExecutionSuccess opens a transaction and records one verified live inventory entry.
func (s *Service) RecordExecutionSuccess(ctx context.Context, entry LiveInventoryEntry) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.RecordExecutionSuccessTx(ctx, tx, entry); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateCheckStatus updates last_check_status & last_check_at for a service in the live ledger.
func (s *Service) UpdateCheckStatus(ctx context.Context, envID, serviceName, status string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE delivery_live_inventory
 SET last_check_status=$3, last_check_at=now(), updated_at=now()
 WHERE env_id=$1 AND service_name=$2`, envID, serviceName, status)
	return err
}

// ListLiveInventory returns all live inventory ledger entries for an environment (optionally filtered by product/service).
func (s *Service) ListLiveInventory(ctx context.Context, envID, product, serviceName string) ([]LiveInventoryEntry, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT
 env_id, service_name, target_key, target_kind, product, version, version_id,
 previous_version, previous_version_id, template_ref, template_version, artifact_digest,
 param_snapshot_digest, running_replicas, running_spec, managed_files, expected_process,
 last_execution_id, last_check_status, last_check_at, source_status, confirmed_by, confirmed_at, updated_at
FROM delivery_live_inventory
WHERE env_id=$1 AND ($2='' OR product=$2) AND ($3='' OR service_name=$3)
ORDER BY service_name ASC, target_key ASC`, envID, strings.TrimSpace(product), strings.TrimSpace(serviceName))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LiveInventoryEntry{}
	for rows.Next() {
		var e LiveInventoryEntry
		var specRaw, filesRaw []byte
		var chkAt, confAt sql.NullTime
		if err := rows.Scan(
			&e.EnvID, &e.ServiceName, &e.TargetKey, &e.TargetKind, &e.Product, &e.Version, &e.VersionID,
			&e.PreviousVersion, &e.PreviousVersionID, &e.TemplateRef, &e.TemplateVersion, &e.ArtifactDigest,
			&e.ParamSnapshotDigest, &e.RunningReplicas, &specRaw, &filesRaw, &e.ExpectedProcess,
			&e.LastExecutionID, &e.LastCheckStatus, &chkAt, &e.SourceStatus, &e.ConfirmedBy, &confAt, &e.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(specRaw, &e.RunningSpec)
		_ = json.Unmarshal(filesRaw, &e.ManagedFiles)
		if chkAt.Valid {
			t := chkAt.Time
			e.LastCheckAt = &t
		}
		if confAt.Valid {
			t := confAt.Time
			e.ConfirmedAt = &t
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) > 0 {
		evRows, err := s.DB.QueryContext(ctx, `SELECT id, env_id, target_key, source_kind, run_id, summary, actor, at
FROM delivery_live_inventory_events
WHERE env_id=$1 AND acknowledged_at IS NULL
ORDER BY at DESC, id DESC`, envID)
		if err != nil {
			return nil, err
		}
		defer evRows.Close()
		byTarget := map[string][]InventoryExternalEvent{}
		for evRows.Next() {
			var ev InventoryExternalEvent
			if err := evRows.Scan(&ev.ID, &ev.EnvID, &ev.TargetKey, &ev.SourceKind, &ev.RunID, &ev.Summary, &ev.Actor, &ev.At); err != nil {
				return nil, err
			}
			byTarget[ev.TargetKey] = append(byTarget[ev.TargetKey], ev)
		}
		if err := evRows.Err(); err != nil {
			return nil, err
		}
		for i := range out {
			if evs := byTarget[out[i].TargetKey]; len(evs) > 0 {
				out[i].ExternalChanges = len(evs)
				if len(evs) > 3 {
					out[i].RecentExternalEvents = evs[:3]
				} else {
					out[i].RecentExternalEvents = evs
				}
			}
		}
	}
	return out, nil
}

// RecordExternalChangeIfTrackedTx inserts an external change event inside tx when targetKey
// has at least one tracked service instance in delivery_live_inventory (B09).
func (s *Service) RecordExternalChangeIfTrackedTx(ctx context.Context, tx *sql.Tx, envID, targetKey, sourceKind, runID, summary, actor string) error {
	envID = strings.TrimSpace(envID)
	targetKey = strings.TrimSpace(targetKey)
	if envID == "" || targetKey == "" {
		return nil
	}
	switch sourceKind {
	case "release", "deploy_stack", "ops_job", "stack_ops", "delivery_remove":
	default:
		sourceKind = "ops_job"
	}
	var tracked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM delivery_live_inventory WHERE env_id=$1 AND target_key=$2)`, envID, targetKey).Scan(&tracked); err != nil {
		return err
	}
	if !tracked {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory_events(id, env_id, target_key, source_kind, run_id, summary, actor, at)
VALUES($1,$2,$3,$4,$5,$6,$7,now())`,
		store.UID(), envID, targetKey, sourceKind, strings.TrimSpace(runID), strings.TrimSpace(summary), strings.TrimSpace(actor))
	return err
}

// DeleteLiveInventoryWithAuditTx archives a removed service instance into delivery_live_inventory_events
// with source_kind='delivery_remove' (pre-acknowledged as a planned removal) and deletes it from
// delivery_live_inventory inside the same transaction (B13).
func (s *Service) DeleteLiveInventoryWithAuditTx(ctx context.Context, tx *sql.Tx, envID, serviceName, targetKey, runID, summary, actor string) error {
	envID = strings.TrimSpace(envID)
	serviceName = strings.TrimSpace(serviceName)
	targetKey = strings.TrimSpace(targetKey)
	if envID == "" || serviceName == "" || targetKey == "" {
		return nil
	}
	var prevVer, prevKind string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(version,''), coalesce(target_kind,'host')
FROM delivery_live_inventory WHERE env_id=$1 AND service_name=$2 AND target_key=$3`, envID, serviceName, targetKey).Scan(&prevVer, &prevKind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	msg := strings.TrimSpace(summary)
	if msg == "" {
		msg = fmt.Sprintf("下线移除服务实例 %s（原版本 %s，形态 %s）", serviceName, prevVer, prevKind)
	} else {
		msg = fmt.Sprintf("%s（服务 %s，原版本 %s）", msg, serviceName, prevVer)
	}
	who := strings.TrimSpace(actor)
	if who == "" {
		who = "system"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory_events(
 id, env_id, target_key, source_kind, run_id, summary, actor, at, acknowledged_by, acknowledged_at
) VALUES($1,$2,$3,'delivery_remove',$4,$5,$6,now(),$6,now())`,
		store.UID(), envID, targetKey, strings.TrimSpace(runID), msg, who); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM delivery_live_inventory WHERE env_id=$1 AND service_name=$2 AND target_key=$3`,
		envID, serviceName, targetKey)
	return err
}

// RecordExternalChangeIfTracked opens a transaction and records an external change event if tracked (B09).
func (s *Service) RecordExternalChangeIfTracked(ctx context.Context, envID, targetKey, sourceKind, runID, summary, actor string) error {
	if s == nil || s.DB == nil {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.RecordExternalChangeIfTrackedTx(ctx, tx, envID, targetKey, sourceKind, runID, summary, actor); err != nil {
		return err
	}
	return tx.Commit()
}

// AcknowledgeExternalEvents marks all unacknowledged external change events for targetKey in envID as reviewed (B09).
func (s *Service) AcknowledgeExternalEvents(ctx context.Context, envID, targetKey, actorID, actorName, actorType string) (int64, error) {
	targetKey = strings.TrimSpace(targetKey)
	if targetKey == "" {
		return 0, errors.New("目标主机不能为空")
	}
	who := strings.TrimSpace(actorName)
	if who == "" {
		who = strings.TrimSpace(actorID)
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE delivery_live_inventory_events
SET acknowledged_by=$3, acknowledged_at=now()
WHERE env_id=$1 AND target_key=$2 AND acknowledged_at IS NULL`, envID, targetKey, who)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "site.inventory.acknowledge_external", targetKey, map[string]any{
		"targetKey":         targetKey,
		"acknowledgedCount": n,
	})
	return n, nil
}

// GetRunningSpecs summarizes running replica count & resource specs per service directly
// from delivery_live_inventory (driving "规格确认" in P5-03 / P5-19 / P6-04!).
func (s *Service) GetRunningSpecs(ctx context.Context, envID, product string) ([]map[string]any, error) {
	items, err := s.ListLiveInventory(ctx, envID, product, "")
	if err != nil {
		return nil, err
	}
	type agg struct {
		service  string
		kind     string
		version  string
		replicas int
		hosts    []string
		spec     map[string]string
		status   string
	}
	bySvc := map[string]*agg{}
	var order []string
	for _, it := range items {
		a, ok := bySvc[it.ServiceName]
		if !ok {
			a = &agg{
				service: it.ServiceName,
				kind:    it.TargetKind,
				version: it.Version,
				spec:    it.RunningSpec,
				status:  it.SourceStatus,
			}
			bySvc[it.ServiceName] = a
			order = append(order, it.ServiceName)
		}
		if it.TargetKind == "container" {
			a.replicas += it.RunningReplicas
		} else {
			a.replicas++
		}
		a.hosts = append(a.hosts, it.TargetKey)
	}
	out := make([]map[string]any, 0, len(order))
	for _, name := range order {
		a := bySvc[name]
		out = append(out, map[string]any{
			"serviceName":     a.service,
			"targetKind":      a.kind,
			"runningVersion":  a.version,
			"runningReplicas": a.replicas,
			"runningTargets":  a.hosts,
			"runningSpec":     a.spec,
			"sourceStatus":    a.status,
		})
	}
	return out, nil
}

// BootstrapInferredInventory scans historical succeeded delivery_service_logs and deploy_stacks
// in envID and creates live ledger entries marked source_status='inferred' for human confirmation (方案 6.14).
func (s *Service) BootstrapInferredInventory(ctx context.Context, envID, actorID, actorName, actorType string) (int, error) {
	if s.OpenEnvDB == nil {
		return 0, errors.New("未配置环境数据库打开器")
	}
	envDB, _, err := s.OpenEnvDB(ctx, envID)
	if err != nil {
		return 0, err
	}
	type inferredRow struct {
		svcName, version, tplRef, jobID, host string
	}
	var inferred []inferredRow

	// 1. Scan succeeded delivery_service_logs joined with delivery_projects.
	rows, qerr := envDB.QueryContext(ctx, `SELECT l.service_name, coalesce(p.version,'1.0.0'), coalesce(l.template_name,''), coalesce(l.callback_parameter::jsonb->>'jobId','')
FROM delivery_service_logs l
LEFT JOIN delivery_projects p ON p.id=l.project_id
WHERE lower(coalesce(l.status,'')) IN ('success','sucess')
ORDER BY l.id DESC LIMIT 200`)
	if qerr == nil {
		for rows.Next() {
			var svc, ver, tpl, jobID string
			if rows.Scan(&svc, &ver, &tpl, &jobID) == nil && svc != "" {
				inferred = append(inferred, inferredRow{svcName: svc, version: ver, tplRef: tpl, jobID: jobID, host: "inferred-host"})
			}
		}
		_ = rows.Err()
		rows.Close()
	}

	// 2. Enrich target hosts from deploy_stacks if jobID matches.
	for i := range inferred {
		if inferred[i].jobID == "" {
			continue
		}
		var rawHosts []byte
		if envDB.QueryRowContext(ctx, `SELECT coalesce(payload->'targetHosts','[]'::jsonb) FROM deploy_stacks WHERE id=$1 LIMIT 1`, inferred[i].jobID).Scan(&rawHosts) == nil {
			var hs []string
			if json.Unmarshal(rawHosts, &hs) == nil && len(hs) > 0 {
				inferred[i].host = hs[0]
			}
		}
	}

	inserted := 0
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, r := range inferred {
		res, err := tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory(
 env_id, service_name, target_key, target_kind, version, template_ref, last_execution_id, source_status, updated_at
) VALUES($1,$2,$3,'host',$4,$5,$6,$7,now())
ON CONFLICT(env_id, service_name, target_key) DO NOTHING`,
			envID, r.svcName, r.host, r.version, r.tplRef, r.jobID, LedgerSourceInferred,
		)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "site.inventory.bootstrap_inferred", envID, map[string]any{"inserted": inserted})
	return inserted, nil
}

// ConfirmInferredEntry transitions an 'inferred' live inventory row to 'reconciled' with human attribution.
func (s *Service) ConfirmInferredEntry(ctx context.Context, envID, serviceName, targetKey, actorID, actorName, actorType string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE delivery_live_inventory
 SET source_status=$4, confirmed_by=$5, confirmed_at=now(), updated_at=now()
 WHERE env_id=$1 AND service_name=$2 AND target_key=$3`, envID, serviceName, targetKey, LedgerSourceReconciled, actorID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "site.inventory.confirm", serviceName+"@"+targetKey, nil)
	return nil
}

// RunDriftCheck compares every live inventory entry's managed_files SHA-256 digests and
// expected_process against actual host files/processes (via InspectHostFiles hook or local
// file/node_managed_files verification) so manual on-node tampering is immediately detected (P5-17).
func (s *Service) RunDriftCheck(ctx context.Context, envID, product, actorID, actorName, actorType string) (DriftCheckReport, error) {
	items, err := s.ListLiveInventory(ctx, envID, product, "")
	if err != nil {
		return DriftCheckReport{}, err
	}
	report := DriftCheckReport{
		EnvID:     envID,
		Findings:  []DriftFinding{},
		CheckedAt: time.Now().UTC(),
	}

	for _, it := range items {
		report.CheckedCount++
		if len(it.ManagedFiles) == 0 && it.ExpectedProcess == "" {
			continue
		}
		paths := make([]string, 0, len(it.ManagedFiles))
		for p := range it.ManagedFiles {
			paths = append(paths, p)
		}

		var actualDigests map[string]string
		var runningProcs []string
		if s.InspectHostFiles != nil {
			actualDigests, runningProcs, err = s.InspectHostFiles(ctx, envID, it.TargetKey, paths)
			if err != nil {
				report.Findings = append(report.Findings, DriftFinding{
					ServiceName:   it.ServiceName,
					TargetKey:     it.TargetKey,
					Kind:          "inspect_error",
					PathOrProcess: it.TargetKey,
					Message:       "读取主机文件/进程快照失败：" + err.Error(),
				})
				continue
			}
		} else {
			// Fallback: inspect locally accessible paths on disk (for co-located / real local agent roots)
			// or node_managed_files records.
			actualDigests = make(map[string]string, len(paths))
			for _, p := range paths {
				if sum, ok := hashLocalFileIfExists(p); ok {
					actualDigests[p] = sum
				}
			}
		}

		for pathStr, expectedSHA := range it.ManagedFiles {
			actualSHA, exists := actualDigests[pathStr]
			if !exists {
				report.Findings = append(report.Findings, DriftFinding{
					ServiceName:    it.ServiceName,
					TargetKey:      it.TargetKey,
					Kind:           "file_missing",
					PathOrProcess:  pathStr,
					ExpectedDigest: expectedSHA,
					Message:        fmt.Sprintf("受管文件 %s 在目标 %s 上缺失", pathStr, it.TargetKey),
				})
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(actualSHA), strings.TrimSpace(expectedSHA)) {
				report.Findings = append(report.Findings, DriftFinding{
					ServiceName:    it.ServiceName,
					TargetKey:      it.TargetKey,
					Kind:           "file_modified",
					PathOrProcess:  pathStr,
					ExpectedDigest: expectedSHA,
					ActualDigest:   actualSHA,
					Message:        fmt.Sprintf("受管文件 %s 在目标 %s 上已被手工篡改（期望摘要 %s，实际 %s）", pathStr, it.TargetKey, expectedSHA, actualSHA),
				})
			}
		}

		if it.ExpectedProcess != "" && len(runningProcs) > 0 {
			found := false
			for _, proc := range runningProcs {
				if strings.Contains(proc, it.ExpectedProcess) {
					found = true
					break
				}
			}
			if !found {
				report.Findings = append(report.Findings, DriftFinding{
					ServiceName:   it.ServiceName,
					TargetKey:     it.TargetKey,
					Kind:          "process_missing",
					PathOrProcess: it.ExpectedProcess,
					Message:       fmt.Sprintf("预期进程 %s 未在目标 %s 上运行", it.ExpectedProcess, it.TargetKey),
				})
			}
		}
	}

	report.DriftedCount = len(report.Findings)
	report.Drifted = report.DriftedCount > 0
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "site.inventory.drift_check", envID, map[string]any{
		"checkedCount": report.CheckedCount,
		"driftedCount": report.DriftedCount,
	})
	return report, nil
}

func hashLocalFileIfExists(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, 64<<20)); err != nil {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}
