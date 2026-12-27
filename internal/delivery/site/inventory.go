package site

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/store"
)

const inventoryInsert = `INSERT INTO delivery_live_inventory(
 env_id, service_name, target_key, target_kind, product, version, version_id,
 previous_version, previous_version_id, template_ref, template_version, artifact_digest,
 param_snapshot_digest, running_replicas, running_spec, managed_files, expected_process,
 last_execution_id, last_check_status, last_check_at, source_status, updated_at
) `

// Select both rollback fields from the same locked row. Two imports can
// share a version label. Fall back to labels only when a historical
// entry has no version ID. Replaying a receipt must keep the prior pair.
const inventoryVersionChanged = `(CASE WHEN delivery_live_inventory.version_id<>'' AND EXCLUDED.version_id<>''
        THEN delivery_live_inventory.version_id<>EXCLUDED.version_id
        ELSE delivery_live_inventory.version<>'' AND delivery_live_inventory.version<>EXCLUDED.version END)`

// A check and its time describe one deployment. A new install, including
// a reinstall of the same version, starts without the previous result.
// Replaying the original receipt must preserve a later health check.
const replaceInventoryCheck = `(EXCLUDED.last_check_status<>'' OR EXCLUDED.last_check_at IS NOT NULL
 OR EXCLUDED.target_kind<>delivery_live_inventory.target_kind
 OR (EXCLUDED.product<>'' AND EXCLUDED.product<>delivery_live_inventory.product)
 OR (EXCLUDED.last_execution_id<>'' AND EXCLUDED.last_execution_id<>delivery_live_inventory.last_execution_id)
 OR ` + inventoryVersionChanged + `)`

const inventoryConflict = `
ON CONFLICT(env_id, service_name, target_key) DO UPDATE SET
 target_kind=EXCLUDED.target_kind,
 product=CASE WHEN EXCLUDED.product<>'' THEN EXCLUDED.product ELSE delivery_live_inventory.product END,
 previous_version=CASE WHEN ` + inventoryVersionChanged + ` THEN delivery_live_inventory.version ELSE delivery_live_inventory.previous_version END,
 previous_version_id=CASE WHEN ` + inventoryVersionChanged + ` THEN delivery_live_inventory.version_id ELSE delivery_live_inventory.previous_version_id END,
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
 last_check_status=CASE WHEN ` + replaceInventoryCheck + ` THEN EXCLUDED.last_check_status ELSE delivery_live_inventory.last_check_status END,
 last_check_at=CASE WHEN ` + replaceInventoryCheck + ` THEN EXCLUDED.last_check_at ELSE delivery_live_inventory.last_check_at END,
 source_status=EXCLUDED.source_status,
 confirmed_by=CASE WHEN EXCLUDED.source_status='reconciled' THEN delivery_live_inventory.confirmed_by ELSE '' END,
 confirmed_at=CASE WHEN EXCLUDED.source_status='reconciled' THEN delivery_live_inventory.confirmed_at ELSE NULL END,
 updated_at=now()`

func (s *Service) prepareInventoryEntryTx(ctx context.Context, tx *sql.Tx, entry *LiveInventoryEntry) error {
	if s.OnBeforeRecordInventoryTx != nil {
		if err := s.OnBeforeRecordInventoryTx(ctx, tx, *entry); err != nil {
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
	return nil
}

// RecordExecutionSuccessTx records a successful execution or confirmed
// reconciliation, preserving the previous version and its ID for rollback.
func (s *Service) RecordExecutionSuccessTx(ctx context.Context, tx *sql.Tx, entry LiveInventoryEntry) error {
	if err := s.prepareInventoryEntryTx(ctx, tx, &entry); err != nil {
		return err
	}
	// Avoid encoding 21 one-element PostgreSQL arrays for a single receipt.
	result, err := tx.ExecContext(ctx, inventoryInsert+`VALUES (
 $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15::jsonb,$16::jsonb,$17,$18,$19,$20,$21,now())`+inventoryConflict,
		entry.EnvID, entry.ServiceName, entry.TargetKey, entry.TargetKind, entry.Product, entry.Version, entry.VersionID,
		entry.PreviousVersion, entry.PreviousVersionID, entry.TemplateRef, entry.TemplateVersion, entry.ArtifactDigest,
		entry.ParamSnapshotDigest, entry.RunningReplicas, inventoryMapJSON(entry.RunningSpec), inventoryMapJSON(entry.ManagedFiles),
		entry.ExpectedProcess, entry.LastExecutionID, entry.LastCheckStatus, entry.LastCheckAt, entry.SourceStatus)
	return requireSiteWrite(result, err)
}

// RecordExecutionSuccessBatchTx stores one transition per service instance.
// A plan's (project, service, target) constraint makes its instances unique.
// Keep the inventory locks in a consistent order across overlapping plans.
func (s *Service) RecordExecutionSuccessBatchTx(ctx context.Context, tx *sql.Tx, entries []LiveInventoryEntry) error {
	switch len(entries) {
	case 0:
		return nil
	case 1:
		return s.RecordExecutionSuccessTx(ctx, tx, entries[0])
	}
	column := func() pq.StringArray { return make(pq.StringArray, len(entries)) }
	envs, services, keys, kinds := column(), column(), column(), column()
	products, versions, versionIDs := column(), column(), column()
	previous, previousIDs, templates, templateVersions := column(), column(), column(), column()
	artifacts, params, specs, files := column(), column(), column(), column()
	processes, runs, checks, sources := column(), column(), column(), column()
	replicas := make(pq.Int64Array, len(entries))
	checkTimes := make([]*time.Time, len(entries))
	for i, entry := range entries {
		if err := s.prepareInventoryEntryTx(ctx, tx, &entry); err != nil {
			return err
		}
		envs[i], services[i], keys[i], kinds[i] = entry.EnvID, entry.ServiceName, entry.TargetKey, entry.TargetKind
		products[i], versions[i], versionIDs[i] = entry.Product, entry.Version, entry.VersionID
		previous[i], previousIDs[i] = entry.PreviousVersion, entry.PreviousVersionID
		templates[i], templateVersions[i] = entry.TemplateRef, entry.TemplateVersion
		artifacts[i], params[i] = entry.ArtifactDigest, entry.ParamSnapshotDigest
		replicas[i] = int64(entry.RunningReplicas)
		specs[i], files[i] = inventoryMapJSON(entry.RunningSpec), inventoryMapJSON(entry.ManagedFiles)
		processes[i], runs[i] = entry.ExpectedProcess, entry.LastExecutionID
		checks[i], checkTimes[i], sources[i] = entry.LastCheckStatus, entry.LastCheckAt, entry.SourceStatus
	}

	result, err := tx.ExecContext(ctx, inventoryInsert+`SELECT row_data.*, now() FROM unnest(
 $1::text[],$2::text[],$3::text[],$4::text[],$5::text[],$6::text[],$7::text[],
 $8::text[],$9::text[],$10::text[],$11::text[],$12::text[],$13::text[],$14::int[],
 $15::jsonb[],$16::jsonb[],$17::text[],$18::text[],$19::text[],$20::timestamptz[],$21::text[]
) AS row_data ORDER BY 1,2,3`+inventoryConflict,
		envs, services, keys, kinds, products, versions, versionIDs,
		previous, previousIDs, templates, templateVersions, artifacts, params, replicas,
		specs, files, processes, runs, checks, pq.Array(checkTimes), sources)
	return requireSiteWrites(result, err, len(entries))
}

func inventoryMapJSON(m map[string]string) string {
	if len(m) == 0 {
		return "{}"
	}
	data, _ := json.Marshal(m)
	return string(data)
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

// ListInventoryInstances reads deployment state without fetching unrelated
// event history. Planning and running-spec summaries need only these rows.
func (s *Service) ListInventoryInstances(ctx context.Context, envID, product, serviceName string) ([]LiveInventoryEntry, error) {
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
	return out, nil
}

// ListLiveInventory reports every unacknowledged change in the count, but
// only needs to transfer three events per distinct target to the API.
func (s *Service) ListLiveInventory(ctx context.Context, envID, product, serviceName string) ([]LiveInventoryEntry, error) {
	items, err := s.ListInventoryInstances(ctx, envID, product, serviceName)
	if err != nil || len(items) == 0 {
		return items, err
	}
	targets := make([]string, 0, len(items))
	type history struct {
		count  int
		recent []InventoryExternalEvent
	}
	byTarget := make(map[string]*history, len(items))
	for i := range items {
		key := items[i].TargetKey
		if _, ok := byTarget[key]; !ok {
			targets = append(targets, key)
			byTarget[key] = &history{}
		}
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT counts.total,ev.id,ev.target_key,ev.source_kind,ev.run_id,ev.summary,ev.actor,ev.at
 FROM (
    SELECT target_key,count(*) AS total FROM delivery_live_inventory_events
    WHERE env_id=$1 AND acknowledged_at IS NULL AND target_key=ANY($2::text[])
    GROUP BY target_key
 ) counts
 CROSS JOIN LATERAL (
    SELECT id,target_key,source_kind,run_id,summary,actor,at FROM delivery_live_inventory_events
    WHERE env_id=$1 AND acknowledged_at IS NULL AND target_key=counts.target_key
    ORDER BY at DESC,id DESC LIMIT 3
 ) ev
 ORDER BY ev.target_key,ev.at DESC,ev.id DESC`, envID, pq.StringArray(targets))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ev InventoryExternalEvent
		var total int
		if err := rows.Scan(&total, &ev.ID, &ev.TargetKey, &ev.SourceKind, &ev.RunID, &ev.Summary, &ev.Actor, &ev.At); err != nil {
			return nil, err
		}
		ev.EnvID = envID
		h := byTarget[ev.TargetKey]
		h.count = total
		h.recent = append(h.recent, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range items {
		h := byTarget[items[i].TargetKey]
		items[i].ExternalChanges = h.count
		items[i].RecentExternalEvents = h.recent
	}
	return items, nil
}

// ExternalChange describes one host target reported by an external run.
type ExternalChange struct {
	TargetKey string
	Summary   string
}

// RecordExternalChangeIfTrackedTx records a single host report (B09).
func (s *Service) RecordExternalChangeIfTrackedTx(ctx context.Context, tx *sql.Tx, envID, targetKey, sourceKind, runID, summary, actor string) error {
	return s.RecordExternalChangesIfTrackedTx(ctx, tx, envID, sourceKind, runID, actor, []ExternalChange{{TargetKey: targetKey, Summary: summary}})
}

// RecordExternalChangesIfTrackedTx emits one event per reported change, even
// when multiple service instances are tracked on the same host. A later step
// on that host is a separate change and keeps its own summary.
func (s *Service) RecordExternalChangesIfTrackedTx(ctx context.Context, tx *sql.Tx, envID, sourceKind, runID, actor string, changes []ExternalChange) error {
	envID = strings.TrimSpace(envID)
	if envID == "" || len(changes) == 0 {
		return nil
	}
	ids := make([]string, 0, len(changes))
	keys := make([]string, 0, len(changes))
	summaries := make([]string, 0, len(changes))
	for _, change := range changes {
		key := strings.TrimSpace(change.TargetKey)
		if key == "" {
			continue
		}
		ids = append(ids, store.UID())
		keys = append(keys, key)
		summaries = append(summaries, strings.TrimSpace(change.Summary))
	}
	if len(ids) == 0 {
		return nil
	}
	switch sourceKind {
	case "release", "deploy_stack", "ops_job", "stack_ops", "delivery_remove":
	default:
		sourceKind = "ops_job"
	}
	// Take one statement snapshot. No tracked instance is a normal no-op,
	// while a missing event for a tracked instance must abort the caller.
	var complete bool
	err := tx.QueryRowContext(ctx, `WITH tracked AS (
 SELECT c.* FROM unnest($1::text[], $2::text[], $3::text[]) WITH ORDINALITY AS c(id, target_key, summary, ord)
 WHERE EXISTS (SELECT FROM delivery_live_inventory i WHERE i.env_id=$4 AND i.target_key=c.target_key)
), recorded AS (
 INSERT INTO delivery_live_inventory_events(id,env_id,target_key,source_kind,run_id,summary,actor,at)
 SELECT id,$4,target_key,$5,$6,summary,$7,now() FROM tracked ORDER BY ord RETURNING 1
)
SELECT (SELECT count(*) FROM tracked)=(SELECT count(*) FROM recorded)`,
		pq.Array(ids), pq.Array(keys), pq.Array(summaries), envID, sourceKind, strings.TrimSpace(runID), strings.TrimSpace(actor)).Scan(&complete)
	if err != nil {
		return err
	}
	if !complete {
		return errors.New("未能登记现网台账外部变更")
	}
	return nil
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
FROM delivery_live_inventory WHERE env_id=$1 AND service_name=$2 AND target_key=$3 FOR UPDATE`, envID, serviceName, targetKey).Scan(&prevVer, &prevKind)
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
	if err := requireSiteWrite(tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory_events(
 id, env_id, target_key, source_kind, run_id, summary, actor, at, acknowledged_by, acknowledged_at
) VALUES($1,$2,$3,'delivery_remove',$4,$5,$6,now(),$6,now())`,
		store.UID(), envID, targetKey, strings.TrimSpace(runID), msg, who)); err != nil {
		return err
	}
	return requireSiteWrite(tx.ExecContext(ctx, `DELETE FROM delivery_live_inventory WHERE env_id=$1 AND service_name=$2 AND target_key=$3`,
		envID, serviceName, targetKey))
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
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Lock and count the exact set this reviewer is acknowledging. Changes
	// arriving after the statement snapshot remain for the next review.
	var pending, n int64
	if err := tx.QueryRowContext(ctx, `WITH pending AS MATERIALIZED (
 SELECT id FROM delivery_live_inventory_events
 WHERE env_id=$1 AND target_key=$2 AND acknowledged_at IS NULL ORDER BY id FOR UPDATE
), reviewed AS (
 UPDATE delivery_live_inventory_events e SET acknowledged_by=$3, acknowledged_at=now()
 FROM pending p WHERE e.id=p.id RETURNING e.id
) SELECT (SELECT count(*) FROM pending),count(*) FROM reviewed`, envID, targetKey, who).Scan(&pending, &n); err != nil {
		return 0, err
	}
	if pending != n {
		return 0, errors.New("未能完整确认台账外部变更")
	}
	if err := recordSiteAudit(ctx, tx, envID, actorID, actorName, actorType, "site.inventory.acknowledge_external", targetKey, map[string]any{
		"targetKey":         targetKey,
		"acknowledgedCount": n,
	}); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

// GetRunningSpecs summarizes running replica count & resource specs per service directly
// from delivery_live_inventory (driving "规格确认" in P5-03 / P5-19 / P6-04!).
func (s *Service) GetRunningSpecs(ctx context.Context, envID, product string) ([]map[string]any, error) {
	items, err := s.ListInventoryInstances(ctx, envID, product, "")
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

// ErrBootstrapNeedsProduct reports a bootstrap request without a product.
var ErrBootstrapNeedsProduct = errors.New("请先选择产品版本再推断存量")

// BootstrapResult counts what one inference pass wrote and left out.
type BootstrapResult struct {
	Inserted int `json:"inserted"`
	// Skipped counts services of this product whose history names no host.
	Skipped int `json:"skipped"`
}

// BootstrapInferredInventory scans successful historical deployments and their stack or release receipts
// in envID and creates live ledger entries marked source_status='inferred' for human confirmation (方案 6.14).
// Only services of product are inferred, each on the hosts its deploy stack ran on, with the
// product version the historical project names, so a confirmed entry can feed later plans.
func (s *Service) BootstrapInferredInventory(ctx context.Context, envID, product, actorID, actorName, actorType string) (BootstrapResult, error) {
	product = strings.TrimSpace(product)
	if product == "" {
		return BootstrapResult{}, ErrBootstrapNeedsProduct
	}
	if s.OpenEnvDB == nil {
		return BootstrapResult{}, errors.New("未配置环境数据库打开器")
	}
	if s.VersionService == nil {
		return BootstrapResult{}, errors.New("未配置产品版本服务")
	}
	refs, err := s.VersionService.EnvironmentProductServices(ctx, envID, product)
	if err != nil {
		return BootstrapResult{}, err
	}
	// service -> version text -> version id, newest version first.
	known := map[string]map[string]string{}
	for _, r := range refs {
		if known[r.ServiceName] == nil {
			known[r.ServiceName] = map[string]string{}
		}
		if _, ok := known[r.ServiceName][r.Version]; !ok {
			known[r.ServiceName][r.Version] = r.VersionID
		}
	}
	envDB, _, err := s.OpenEnvDB(ctx, envID)
	if err != nil {
		return BootstrapResult{}, err
	}
	type inferredRow struct {
		svcName, version, versionID, tplRef, jobID       string
		serviceID, projectID, app, releaseID, releaseKey string
		hosts                                            []string
	}
	var inferred []inferredRow
	seen := map[string]bool{}

	// 1. The newest succeeded run of each service of this product.
	rows, err := envDB.QueryContext(ctx, `SELECT l.id,l.project_id,l.app_id,coalesce(l.service_name,''),coalesce(p.version,''),coalesce(l.template_name,''),coalesce(l.callback_parameter,'')
FROM delivery_service_logs l
LEFT JOIN delivery_projects p ON p.id=l.project_id
WHERE lower(coalesce(l.status,'')) IN ('success','sucess')
ORDER BY coalesce(l.end_time, l.last_updated_time, l.created_time) DESC NULLS LAST, l.id DESC LIMIT 2000`)
	if err != nil {
		return BootstrapResult{}, err
	}
	for rows.Next() {
		var r inferredRow
		var raw []byte
		if err := rows.Scan(&r.serviceID, &r.projectID, &r.app, &r.svcName, &r.version, &r.tplRef, &raw); err != nil {
			rows.Close()
			return BootstrapResult{}, err
		}
		r.svcName = strings.TrimSpace(r.svcName)
		r.version = strings.TrimSpace(r.version)
		if r.svcName == "" || seen[r.svcName] || known[r.svcName] == nil {
			continue
		}
		seen[r.svcName] = true
		r.versionID = known[r.svcName][r.version]
		var callback struct {
			JobID     string `json:"jobId"`
			ReleaseID string `json:"releaseId"`
		}
		// A malformed or ambiguous receipt cannot establish the target. Do not
		// fall back to a previous deployment or trust hosts supplied in a callback.
		if json.Unmarshal(raw, &callback) == nil && (callback.JobID == "" || callback.ReleaseID == "") {
			r.jobID, r.releaseID = callback.JobID, callback.ReleaseID
		}
		inferred = append(inferred, r)
	}
	if err := rows.Close(); err != nil {
		return BootstrapResult{}, err
	}
	if err := rows.Err(); err != nil {
		return BootstrapResult{}, err
	}

	// 2. Resolve the source within the authorized environment before opening
	// the control transaction. A release ID must belong to this exact service run.
	var out BootstrapResult
	for i := range inferred {
		r := &inferred[i]
		if r.releaseID != "" && r.versionID != "" {
			var runID string
			err := envDB.QueryRowContext(ctx, `SELECT e.id
 FROM delivery_engineering_items i JOIN delivery_engineering_runs e ON e.id=i.run_id
 WHERE e.project=$1 AND i.service=$2 AND i.receipt->>'releaseId'=$3
   AND e.stage='deploy' AND i.state='success'
 ORDER BY e.started DESC,e.id DESC LIMIT 1`, r.projectID, r.serviceID, r.releaseID).Scan(&runID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return BootstrapResult{}, err
			}
			if err == nil {
				r.releaseKey = "delivery:" + runID + ":" + r.serviceID
			}
			continue
		}
		if inferred[i].jobID == "" {
			continue
		}
		var rawHosts []byte
		err := envDB.QueryRowContext(ctx, `SELECT coalesce(payload->'targetHosts','[]'::jsonb) FROM deploy_stacks WHERE id=$1 LIMIT 1`, inferred[i].jobID).Scan(&rawHosts)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return BootstrapResult{}, err
		}
		var hs []string
		_ = json.Unmarshal(rawHosts, &hs)
		for _, h := range hs {
			if h = strings.TrimSpace(h); h != "" && !slices.Contains(inferred[i].hosts, h) {
				inferred[i].hosts = append(inferred[i].hosts, h)
			}
		}
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return BootstrapResult{}, err
	}
	defer tx.Rollback()
	for _, r := range inferred {
		if r.releaseKey != "" {
			hosts, err := installedReleaseHosts(ctx, tx, envID, r.versionID, r.svcName, r.app, r.releaseID, r.releaseKey)
			if err != nil {
				return BootstrapResult{}, err
			}
			r.jobID, r.hosts = r.releaseID, hosts
		}
		if len(r.hosts) == 0 {
			out.Skipped++
			continue
		}
		for _, host := range r.hosts {
			res, err := tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory(
 env_id, service_name, target_key, target_kind, product, version, version_id, template_ref, last_execution_id, source_status, updated_at
) VALUES($1,$2,$3,'host',$4,$5,$6,$7,$8,$9,now())
ON CONFLICT(env_id, service_name, target_key) DO NOTHING`,
				envID, r.svcName, host, product, r.version, r.versionID, r.tplRef, r.jobID, LedgerSourceInferred,
			)
			if err != nil {
				return BootstrapResult{}, err
			}
			if n, err := res.RowsAffected(); err != nil {
				return BootstrapResult{}, err
			} else if n > 0 {
				out.Inserted++
			}
		}
	}
	if err := recordSiteAudit(ctx, tx, envID, actorID, actorName, actorType, "site.inventory.bootstrap_inferred", envID, map[string]any{
		"product": product, "inserted": out.Inserted, "skipped": out.Skipped,
	}); err != nil {
		return BootstrapResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return BootstrapResult{}, err
	}
	return out, nil
}

// An older native release has no stack job. Use only a current installation
// with a matching environment, application, successful task and agent receipt.
// Lock the installation and node until the inferred rows are committed.
func installedReleaseHosts(ctx context.Context, tx *sql.Tx, envID, versionID, service, app, id, key string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT n.name
 FROM release_records r
 JOIN delivery_version_services v ON v.version_id=$2 AND v.service_name=$3 AND v.app=r.application
 JOIN release_tasks t ON t.release_id=r.id AND t.status='succeeded' AND NOT t.result_uncertain
 JOIN node_agents n ON n.id=t.node_id AND n.project_id=r.project_id AND n.environment=r.environment AND n.name=t.node_name
 JOIN release_installations a ON a.release_id=r.id AND a.task_id=t.id AND a.node_id=n.id
   AND a.application=r.application AND a.environment=r.environment AND a.queue_seq=t.queue_seq
 WHERE r.project_id=$1 AND r.application=$4 AND r.id=$5 AND r.idempotency_key=$6 AND r.status='succeeded'
   AND n.disabled_at IS NULL AND n.retired_at IS NULL AND n.name<>''
   AND EXISTS (SELECT 1 FROM release_receipts p WHERE p.task_id=t.id AND p.attempt=t.attempt)
 ORDER BY n.id FOR SHARE OF a,n`, envID, versionID, service, app, id, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []string
	for rows.Next() {
		var host string
		if err = rows.Scan(&host); err != nil {
			return nil, err
		}
		hosts = append(hosts, host)
	}
	return hosts, rows.Err()
}

var errInventoryChanged = errors.New("台账已由执行更新，请刷新后查看")

// ConfirmInferredEntry records the first confirmation of a historical
// inference. Repeating it must not replace the reviewer or downgrade a live
// entry that another execution has already verified.
func (s *Service) ConfirmInferredEntry(ctx context.Context, envID, serviceName, targetKey, actorID, actorName, actorType string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var source, product, versionID, executionID string
	if err := tx.QueryRowContext(ctx, `SELECT source_status,product,version_id,last_execution_id FROM delivery_live_inventory
 WHERE env_id=$1 AND service_name=$2 AND target_key=$3 FOR UPDATE`, envID, serviceName, targetKey).Scan(
		&source, &product, &versionID, &executionID); err != nil {
		return err
	}
	if source == LedgerSourceReconciled {
		return tx.Commit()
	}
	if source != LedgerSourceInferred {
		return errInventoryChanged
	}
	if err := requireSiteWrite(tx.ExecContext(ctx, `UPDATE delivery_live_inventory
 SET source_status=$4, confirmed_by=$5, confirmed_at=now(), updated_at=now()
 WHERE env_id=$1 AND service_name=$2 AND target_key=$3 AND source_status=$6`,
		envID, serviceName, targetKey, LedgerSourceReconciled, actorID, LedgerSourceInferred)); err != nil {
		return err
	}
	if err := recordSiteAudit(ctx, tx, envID, actorID, actorName, actorType, "site.inventory.confirm", serviceName+"@"+targetKey, map[string]any{
		"product": product, "versionId": versionID, "executionId": executionID,
	}); err != nil {
		return err
	}
	return tx.Commit()
}
