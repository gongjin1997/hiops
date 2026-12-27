package site

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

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
 WHERE environment_id=$1 AND service_name=$2 AND target_key=$3`, entry.EnvID, entry.ServiceName, entry.TargetKey).Scan(&prevVer, &prevVerID)
	if prevVer != "" && prevVer != entry.Version {
		entry.PreviousVersion = prevVer
		entry.PreviousVersionID = prevVerID
	}

	_, err := tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory(
 environment_id, service_name, target_key, target_kind, product, version, version_id,
 previous_version, previous_version_id, template_ref, template_version, artifact_digest,
 param_snapshot_digest, running_replicas, running_spec, managed_files, expected_process,
 last_execution_id, last_check_status, last_check_at, updated_at
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,now())
ON CONFLICT(environment_id, service_name, target_key) DO UPDATE SET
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
 updated_at=now()`,
		entry.EnvID, entry.ServiceName, entry.TargetKey, entry.TargetKind, entry.Product, entry.Version, entry.VersionID,
		entry.PreviousVersion, entry.PreviousVersionID, entry.TemplateRef, entry.TemplateVersion, entry.ArtifactDigest,
		entry.ParamSnapshotDigest, entry.RunningReplicas, specJSON, filesJSON, entry.ExpectedProcess,
		entry.LastExecutionID, entry.LastCheckStatus, entry.LastCheckAt,
	)
	return err
}

// RecordExecutionSuccess opens a transaction and records one live inventory entry.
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

// ListLiveInventory returns all live inventory ledger entries for an environment (optionally filtered by product/service).
func (s *Service) ListLiveInventory(ctx context.Context, envID, product, serviceName string) ([]LiveInventoryEntry, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT
 environment_id, service_name, target_key, target_kind, product, version, version_id,
 previous_version, previous_version_id, template_ref, template_version, artifact_digest,
 param_snapshot_digest, running_replicas, running_spec, managed_files, expected_process,
 last_execution_id, last_check_status, last_check_at, updated_at
FROM delivery_live_inventory
WHERE environment_id=$1 AND ($2='' OR product=$2) AND ($3='' OR service_name=$3)
ORDER BY service_name ASC, target_key ASC`, envID, strings.TrimSpace(product), strings.TrimSpace(serviceName))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LiveInventoryEntry{}
	for rows.Next() {
		var e LiveInventoryEntry
		var specRaw, filesRaw []byte
		var chkAt sql.NullTime
		if err := rows.Scan(
			&e.EnvID, &e.ServiceName, &e.TargetKey, &e.TargetKind, &e.Product, &e.Version, &e.VersionID,
			&e.PreviousVersion, &e.PreviousVersionID, &e.TemplateRef, &e.TemplateVersion, &e.ArtifactDigest,
			&e.ParamSnapshotDigest, &e.RunningReplicas, &specRaw, &filesRaw, &e.ExpectedProcess,
			&e.LastExecutionID, &e.LastCheckStatus, &chkAt, &e.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(specRaw, &e.RunningSpec)
		_ = json.Unmarshal(filesRaw, &e.ManagedFiles)
		if chkAt.Valid {
			t := chkAt.Time
			e.LastCheckAt = &t
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) > 0 {
		evRows, err := s.DB.QueryContext(ctx, `SELECT id, environment_id, target_key, source_kind, run_id, summary, actor, at
FROM delivery_live_inventory_events
WHERE environment_id=$1 AND acknowledged_at IS NULL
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
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM delivery_live_inventory WHERE environment_id=$1 AND target_key=$2)`, envID, targetKey).Scan(&tracked); err != nil {
		return err
	}
	if !tracked {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory_events(id, environment_id, target_key, source_kind, run_id, summary, actor, at)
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
FROM delivery_live_inventory WHERE environment_id=$1 AND service_name=$2 AND target_key=$3`, envID, serviceName, targetKey).Scan(&prevVer, &prevKind)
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
 id, environment_id, target_key, source_kind, run_id, summary, actor, at, acknowledged_by, acknowledged_at
) VALUES($1,$2,$3,'delivery_remove',$4,$5,$6,now(),$6,now())`,
		store.UID(), envID, targetKey, strings.TrimSpace(runID), msg, who); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM delivery_live_inventory WHERE environment_id=$1 AND service_name=$2 AND target_key=$3`,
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
WHERE environment_id=$1 AND target_key=$2 AND acknowledged_at IS NULL`, envID, targetKey, who)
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
		})
	}
	return out, nil
}
