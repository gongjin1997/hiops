package site

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/delivery/version"
	"hiops/internal/store"
)

// Only a recorded deployment can become the rollback target. Health results
// are written by verification, never by a deployment receipt.
const inventoryInsert = `INSERT INTO delivery_live_inventory(
 environment_id, service_name, target_key, target_kind, product, version, version_id,
 template_ref, template_version, artifact_digest, param_snapshot_digest,
 running_replicas, running_spec, last_execution_id, updated_at
) `

// A standalone manifest has no version. Keep the last known rollback pair
// within this product, even across repeated unversioned deployments.
const inventorySourceChanged = `(EXCLUDED.target_kind<>delivery_live_inventory.target_kind
 OR (EXCLUDED.product<>'' AND EXCLUDED.product<>delivery_live_inventory.product))`
const inventoryVersionChanged = `(delivery_live_inventory.version_id<>'' AND EXCLUDED.version_id<>delivery_live_inventory.version_id)`
const replaceInventoryCheck = `(` + inventorySourceChanged + `
 OR EXCLUDED.version_id<>delivery_live_inventory.version_id
 OR EXCLUDED.last_execution_id<>delivery_live_inventory.last_execution_id)`

const inventoryConflict = `
ON CONFLICT(environment_id, service_name, target_key) DO UPDATE SET
 target_kind=EXCLUDED.target_kind,
 product=CASE WHEN EXCLUDED.product<>'' THEN EXCLUDED.product ELSE delivery_live_inventory.product END,
 previous_version=CASE WHEN ` + inventorySourceChanged + ` THEN '' WHEN ` + inventoryVersionChanged + ` THEN delivery_live_inventory.version ELSE delivery_live_inventory.previous_version END,
 previous_version_id=CASE WHEN ` + inventorySourceChanged + ` THEN '' WHEN ` + inventoryVersionChanged + ` THEN delivery_live_inventory.version_id ELSE delivery_live_inventory.previous_version_id END,
 version=EXCLUDED.version,
 version_id=EXCLUDED.version_id,
 template_ref=EXCLUDED.template_ref,
 template_version=EXCLUDED.template_version,
 artifact_digest=EXCLUDED.artifact_digest,
 param_snapshot_digest=EXCLUDED.param_snapshot_digest,
 running_replicas=EXCLUDED.running_replicas,
 running_spec=EXCLUDED.running_spec,
 last_execution_id=EXCLUDED.last_execution_id,
 last_check_status=CASE WHEN ` + replaceInventoryCheck + ` THEN '' ELSE delivery_live_inventory.last_check_status END,
 last_check_at=CASE WHEN ` + replaceInventoryCheck + ` THEN NULL ELSE delivery_live_inventory.last_check_at END,
 updated_at=now()`

func prepareInventoryEntry(entry *LiveInventoryEntry) error {
	if strings.TrimSpace(entry.EnvID) == "" || strings.TrimSpace(entry.ServiceName) == "" || strings.TrimSpace(entry.TargetKey) == "" {
		return errors.New("现网台账记录缺少 envId / serviceName / targetKey")
	}
	if (entry.Version != "" || entry.VersionID != "") && (strings.TrimSpace(entry.Version) == "" || strings.TrimSpace(entry.VersionID) == "") {
		return errors.New("现网台账的版本与版本编号必须同时填写")
	}
	switch entry.TargetKind {
	case "":
		entry.TargetKind = "host"
	case "host", "container", "database":
	default:
		return errors.New("现网台账目标类型无效")
	}
	if entry.RunningReplicas <= 0 {
		entry.RunningReplicas = 1
	}
	return nil
}

// RecordExecutionSuccessTx records a successful execution or confirmed
// reconciliation, preserving the previous version and its ID for rollback.
func (s *Service) RecordExecutionSuccessTx(ctx context.Context, tx *sql.Tx, entry LiveInventoryEntry) error {
	if err := prepareInventoryEntry(&entry); err != nil {
		return err
	}
	// Avoid encoding one-element PostgreSQL arrays for a single receipt.
	result, err := tx.ExecContext(ctx, inventoryInsert+`VALUES (
 $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb,$14,now())`+inventoryConflict,
		entry.EnvID, entry.ServiceName, entry.TargetKey, entry.TargetKind, entry.Product, entry.Version, entry.VersionID,
		entry.TemplateRef, entry.TemplateVersion, entry.ArtifactDigest,
		entry.ParamSnapshotDigest, entry.RunningReplicas, inventoryMapJSON(entry.RunningSpec),
		entry.LastExecutionID)
	return store.RequireOne(result, err)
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
	templates, templateVersions := column(), column()
	artifacts, params, specs, runs := column(), column(), column(), column()
	replicas := make(pq.Int64Array, len(entries))
	for i, entry := range entries {
		if err := prepareInventoryEntry(&entry); err != nil {
			return err
		}
		envs[i], services[i], keys[i], kinds[i] = entry.EnvID, entry.ServiceName, entry.TargetKey, entry.TargetKind
		products[i], versions[i], versionIDs[i] = entry.Product, entry.Version, entry.VersionID
		templates[i], templateVersions[i] = entry.TemplateRef, entry.TemplateVersion
		artifacts[i], params[i] = entry.ArtifactDigest, entry.ParamSnapshotDigest
		replicas[i] = int64(entry.RunningReplicas)
		specs[i], runs[i] = inventoryMapJSON(entry.RunningSpec), entry.LastExecutionID
	}

	result, err := tx.ExecContext(ctx, inventoryInsert+`SELECT row_data.*, now() FROM unnest(
 $1::text[],$2::text[],$3::text[],$4::text[],$5::text[],$6::text[],$7::text[],
 $8::text[],$9::text[],$10::text[],$11::text[],$12::int[],$13::jsonb[],$14::text[]
) AS row_data ORDER BY 1,2,3`+inventoryConflict,
		envs, services, keys, kinds, products, versions, versionIDs,
		templates, templateVersions, artifacts, params, replicas, specs, runs)
	return store.RequireRows(result, err, len(entries))
}

func inventoryMapJSON(m map[string]string) string {
	if len(m) == 0 {
		return "{}"
	}
	data, _ := json.Marshal(m)
	return string(data)
}

// listInventoryInstances reads deployment state without fetching unrelated
// event history. Planning and running-spec summaries need only these rows.
func listInventoryInstances(ctx context.Context, q siteQueryer, envID, product, serviceName string) ([]LiveInventoryEntry, error) {
	return store.Rows(ctx, q, func(rows *sql.Rows, e *LiveInventoryEntry) error {
		var specRaw []byte
		if err := rows.Scan(
			&e.EnvID, &e.ServiceName, &e.TargetKey, &e.TargetKind, &e.Product, &e.Version, &e.VersionID,
			&e.PreviousVersion, &e.PreviousVersionID, &e.TemplateRef, &e.TemplateVersion, &e.ArtifactDigest,
			&e.ParamSnapshotDigest, &e.RunningReplicas, &specRaw,
			&e.LastExecutionID, &e.LastCheckStatus, &e.LastCheckAt, &e.UpdatedAt,
		); err != nil {
			return err
		}
		return json.Unmarshal(specRaw, &e.RunningSpec)
	}, `SELECT
 environment_id, service_name, target_key, target_kind, product, version, version_id,
 previous_version, previous_version_id, template_ref, template_version, artifact_digest,
 param_snapshot_digest, running_replicas, running_spec,
 last_execution_id, last_check_status, last_check_at, updated_at
FROM delivery_live_inventory
WHERE environment_id=$1 AND ($2='' OR product=$2) AND ($3='' OR service_name=$3)
ORDER BY service_name ASC, target_key ASC`, envID, strings.TrimSpace(product), strings.TrimSpace(serviceName))
}

// 以台账实际交付的版本解析应用。同一主机上有多个服务共用应用时，不指定归属。
const liveApplications = `
 SELECT i.target_key, v.app, min(i.service_name) AS service_name
 FROM delivery_live_inventory i
 JOIN delivery_product_versions p ON p.id=i.version_id AND p.product=i.product
 JOIN delivery_version_services v ON v.version_id=p.id AND v.service_name=i.service_name AND v.app<>''
 WHERE i.environment_id=$1 AND i.target_key=ANY($2::text[]) AND i.target_kind='host'
 GROUP BY i.target_key,v.app HAVING count(*)=1`

// 一次快照读取台账和独立证据。计划编制只取台账原值，外部操作不改变回滚基线。
func (s *Service) ListLiveInventory(ctx context.Context, envID, product, serviceName string) ([]LiveInventoryEntry, error) {
	var items []LiveInventoryEntry
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		items, err = listInventoryInstances(ctx, tx, envID, product, serviceName)
		if err != nil || len(items) == 0 {
			return err
		}
		keys, names := make([]string, len(items)), make([]string, len(items))
		for i := range items {
			keys[i], names[i] = items[i].TargetKey, items[i].ServiceName
		}
		return store.EachRow(ctx, tx, func(rows *sql.Rows) error {
			var pos, changes int
			var project InventoryProject
			var install InventoryInstallation
			var installedAt *time.Time
			if err := rows.Scan(&pos, &changes, &project.ID, &project.Name, &project.Status, &project.AcceptedAt, &project.SignedAt,
				&install.ReleaseID, &install.Application, &install.ArtifactName, &install.ArtifactVersion, &install.ArtifactSHA256, &install.ConfigVersionID, &install.ConfigSHA256, &installedAt); err != nil {
				return err
			}
			entry := &items[pos-1]
			entry.ExternalChanges = changes
			if project.ID != "" {
				entry.Project = &project
			}
			if installedAt != nil {
				install.InstalledAt = *installedAt
				entry.Installation = &install
			}
			return nil
		}, `WITH apps AS (`+liveApplications+`), pending AS (
 SELECT target_key,service_name,count(*) AS n FROM delivery_live_inventory_events
 WHERE environment_id=$1 AND target_key=ANY($2::text[]) AND acknowledged_at IS NULL
 GROUP BY target_key,service_name
)
SELECT s.ord,COALESCE(h.n,0)+COALESCE(e.n,0),
 COALESCE(p.id,''),COALESCE(p.name,''),COALESCE(p.status,''),a.accepted_at,a.signed_at,
 COALESCE(r.id,''),COALESCE(r.application,''),COALESCE(r.artifact_name,''),COALESCE(r.artifact_version,''),
 COALESCE(r.artifact_sha256,''),COALESCE(r.config_version_id,''),COALESCE(r.config_sha256,''),t.updated_at
FROM unnest($2::text[],$3::text[]) WITH ORDINALITY s(target_key,service_name,ord)
JOIN delivery_live_inventory i ON i.environment_id=$1 AND i.target_key=s.target_key AND i.service_name=s.service_name
LEFT JOIN pending h ON h.target_key=i.target_key AND h.service_name=''
LEFT JOIN pending e ON e.target_key=i.target_key AND e.service_name=i.service_name
LEFT JOIN exec_runs x ON x.id=i.last_execution_id AND x.environment_id=$1 AND x.kind='delivery_plan'
LEFT JOIN delivery_v2_projects p ON p.id=x.source_ref AND p.execution_run_id=x.id AND p.environment_id=$1 AND p.product=i.product
LEFT JOIN delivery_acceptance_reports a ON a.project_id=p.id AND a.environment_id=$1 AND a.product=p.product
LEFT JOIN apps ON apps.target_key=i.target_key AND apps.service_name=i.service_name
LEFT JOIN node_agents n ON n.environment_id=$1 AND n.name=i.target_key AND n.retired_at IS NULL AND i.target_kind='host'
LEFT JOIN release_installations j ON j.node_id=n.id AND j.application=apps.app
LEFT JOIN release_records r ON r.id=j.release_id AND r.environment_id=$1 AND r.application=j.application
LEFT JOIN release_tasks t ON t.id=j.task_id AND t.release_id=r.id AND t.node_id=n.id AND t.status='succeeded' AND t.queue_seq=j.queue_seq`,
			envID, pq.Array(keys), pq.Array(names))
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

// ExternalChange describes one host target reported by an external run.
type ExternalChange struct {
	TargetKey string
	Summary   string
}

// ExternalSource 是同次操作的来源。命令和模板知道服务名，独立安装按版本声明解析。
type ExternalSource struct {
	Kind, RunID, Actor                string
	ServiceName, StackID, Application string
}

// 一批执行结果在调用方事务内登记。每个被管理的目标只记一次，不能漏写。
func (s *Service) RecordExternalChangesIfTrackedTx(ctx context.Context, tx *sql.Tx, envID string, source ExternalSource, changes []ExternalChange) error {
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
	// 所属服务明确的堆栈不影响同机其他服务。无法唯一归属的安装与主机作业按整机登记。
	var complete bool
	err := tx.QueryRowContext(ctx, `WITH apps AS (`+liveApplications+`), resolved AS (
 SELECT c.*, CASE WHEN $5='release' THEN coalesce(a.service_name,'') ELSE $8 END AS service_name
 FROM unnest($3::text[], $2::text[], $4::text[]) WITH ORDINALITY AS c(id,target_key,summary,ord)
 LEFT JOIN apps a ON $5='release' AND a.target_key=c.target_key AND a.app=$10
), tracked AS (
 SELECT c.* FROM resolved c WHERE EXISTS(
 SELECT FROM delivery_live_inventory i WHERE i.environment_id=$1 AND i.target_key=c.target_key AND i.target_kind='host'
 AND (c.service_name='' OR c.service_name=i.service_name))
), recorded AS (
 INSERT INTO delivery_live_inventory_events(id,environment_id,target_key,service_name,source_kind,run_id,summary,actor,stack_id)
 SELECT id,$1,target_key,service_name,$5,$6,summary,$7,$9 FROM tracked ORDER BY ord RETURNING 1
)
SELECT (SELECT count(*) FROM tracked)=(SELECT count(*) FROM recorded)`,
		envID, pq.Array(keys), pq.Array(ids), pq.Array(summaries), source.Kind, source.RunID, source.Actor, source.ServiceName, source.StackID, source.Application).Scan(&complete)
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
FROM delivery_live_inventory WHERE environment_id=$1 AND service_name=$2 AND target_key=$3 FOR UPDATE`, envID, serviceName, targetKey).Scan(&prevVer, &prevKind)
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
	if err := store.RequireOne(tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory_events(
 id, environment_id, target_key, service_name, source_kind, run_id, summary, actor, at, acknowledged_by, acknowledged_at
) VALUES($1,$2,$3,$7,'delivery_remove',$4,$5,$6,now(),$6,now())`,
		store.UID(), envID, targetKey, strings.TrimSpace(runID), msg, who, serviceName)); err != nil {
		return err
	}
	return store.RequireOne(tx.ExecContext(ctx, `DELETE FROM delivery_live_inventory WHERE environment_id=$1 AND service_name=$2 AND target_key=$3`,
		envID, serviceName, targetKey))
}

type RunningSpecItem struct {
	ServiceName     string            `json:"serviceName" label:"服务名称"`
	RunningVersion  string            `json:"runningVersion,omitempty" label:"各实例使用相同版本时的版本号"`
	RunningReplicas int               `json:"runningReplicas" label:"现网实例数"`
	RunningSpec     map[string]string `json:"runningSpec,omitempty" label:"各实例一致的资源规格"`
	Mixed           bool              `json:"mixed" label:"不同实例使用了不同的资源规格"`
}

// GetRunningSpecs reads only service totals and distinct quantities. A rolling
// release may have several versions or resource configurations for one service.
func (s *Service) GetRunningSpecs(ctx context.Context, envID, product string) ([]RunningSpecItem, error) {
	return store.Rows(ctx, s.DB, func(rows *sql.Rows, item *RunningSpecItem) error {
		var raw []byte
		if err := rows.Scan(&item.ServiceName, &item.RunningVersion, &item.RunningReplicas, &raw); err != nil {
			return err
		}
		var specs []map[string]string
		if err := json.Unmarshal(raw, &specs); err != nil {
			return err
		}
		item.RunningSpec = specs[0]
		for _, spec := range specs[1:] {
			if len(spec) != len(item.RunningSpec) || !version.ResourceSpecMatches(item.RunningSpec, spec) {
				item.Mixed = true
				item.RunningSpec = nil
				break
			}
		}
		return nil
	}, `SELECT service_name,
 CASE WHEN min(version)=max(version) THEN min(version) ELSE '' END,
 sum(CASE WHEN target_kind='container' THEN running_replicas ELSE 1 END),
 jsonb_agg(DISTINCT (running_spec - 'image'))
 FROM delivery_live_inventory
 WHERE environment_id=$1 AND product=$2
 GROUP BY service_name ORDER BY service_name`, envID, strings.TrimSpace(product))
}
