package site

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/deploy/contract"
)

// ErrBootstrapNeedsProduct reports a bootstrap request without a product.
var ErrBootstrapNeedsProduct = errors.New("请先选择产品版本再推断存量")

// BootstrapResult counts what one inference pass wrote and left out.
type BootstrapResult struct {
	Inserted int `json:"inserted"`
	// Skipped counts services of this product without a usable version and host receipt.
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
	// Finish reading the environment before taking a control connection.
	// The two pools may share a single connection.
	sources, err := historicalInstalls(ctx, envDB, known)
	if err != nil {
		return BootstrapResult{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return BootstrapResult{}, err
	}
	defer tx.Rollback()
	if err := installedReleaseHosts(ctx, tx, envID, sources); err != nil {
		return BootstrapResult{}, err
	}
	out, err := insertInferences(ctx, tx, envID, product, sources)
	if err != nil {
		return BootstrapResult{}, err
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

type historicalInstall struct {
	service, version, versionID, template, jobID string
	logID, projectID, app, releaseID, releaseKey string
	hosts                                        []string
}

// Select the latest success per requested service before inspecting the
// receipt. A malformed latest receipt must not revive an older deployment.
// Unrelated products cannot evict the result through a global row limit.
func historicalInstalls(ctx context.Context, db *sql.DB, known map[string]map[string]string) ([]historicalInstall, error) {
	if len(known) == 0 {
		return nil, nil
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT ON (btrim(l.service_name)) l.id,l.project_id,l.app_id,
 btrim(l.service_name),coalesce(p.version,''),coalesce(l.template_name,''),coalesce(l.callback_parameter,'')
 FROM delivery_service_logs l LEFT JOIN delivery_projects p ON p.id=l.project_id
 WHERE lower(l.status) IN ('success','sucess') AND btrim(l.service_name)=ANY($1::text[])
 ORDER BY btrim(l.service_name), coalesce(l.end_time,l.last_updated_time,l.created_time) DESC NULLS LAST, l.id DESC`, pq.Array(slices.Sorted(maps.Keys(known))))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sources []historicalInstall
	for rows.Next() {
		var r historicalInstall
		var raw []byte
		if err := rows.Scan(&r.logID, &r.projectID, &r.app, &r.service, &r.version, &r.template, &raw); err != nil {
			return nil, err
		}
		r.version = strings.TrimSpace(r.version)
		r.versionID = known[r.service][r.version]
		var callback struct {
			JobID     string `json:"jobId"`
			ReleaseID string `json:"releaseId"`
		}
		if r.versionID != "" && json.Unmarshal(raw, &callback) == nil && (callback.JobID == "") != (callback.ReleaseID == "") {
			r.jobID, r.releaseID = callback.JobID, callback.ReleaseID
		}
		sources = append(sources, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := resolveStackHosts(ctx, tx, sources); err != nil {
		return nil, err
	}
	if err := resolveReleaseKeys(ctx, tx, sources); err != nil {
		return nil, err
	}
	return sources, tx.Commit()
}

// A stack is identified by (family, id). Other families can share the ID.
// Some historical stacks predate service and application labels.
func resolveStackHosts(ctx context.Context, tx *sql.Tx, sources []historicalInstall) error {
	byJob := make(map[string][]*historicalInstall)
	for i := range sources {
		if r := &sources[i]; r.jobID != "" {
			byJob[r.jobID] = append(byJob[r.jobID], r)
		}
	}
	if len(byJob) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,coalesce(payload->>'appId',''),coalesce(payload->>'serviceName',''),payload->'targetHosts'
 FROM deploy_stacks WHERE family=$1 AND id=ANY($2::text[])`, contract.ModelJobFamily, pq.Array(slices.Sorted(maps.Keys(byJob))))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, app, service string
		var raw []byte
		if err := rows.Scan(&id, &app, &service, &raw); err != nil {
			return err
		}
		var hosts []string
		if json.Unmarshal(raw, &hosts) != nil {
			continue
		}
		for _, r := range byJob[id] {
			if (app == "" || app == r.app) && (service == "" || service == r.service) {
				r.hosts = hosts
			}
		}
	}
	return rows.Err()
}

// Bind every release to its own successful service log and engineering run.
func resolveReleaseKeys(ctx context.Context, tx *sql.Tx, sources []historicalInstall) error {
	var logs, projects, ids pq.StringArray
	byLog := make(map[string]*historicalInstall)
	for i := range sources {
		r := &sources[i]
		if r.releaseID == "" {
			continue
		}
		byLog[r.logID] = r
		logs = append(logs, r.logID)
		projects = append(projects, r.projectID)
		ids = append(ids, r.releaseID)
	}
	if len(logs) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT ON (i.service) i.service,e.id
 FROM unnest($1::text[],$2::text[],$3::text[]) req(log_id,project_id,release_id)
 JOIN delivery_engineering_items i ON i.service=req.log_id AND i.receipt->>'releaseId'=req.release_id
 JOIN delivery_engineering_runs e ON e.id=i.run_id AND e.project=req.project_id
 WHERE e.stage='deploy' AND i.state='success'
 ORDER BY i.service,e.started DESC,e.id DESC`, logs, projects, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var logID, runID string
		if err := rows.Scan(&logID, &runID); err != nil {
			return err
		}
		byLog[logID].releaseKey = "delivery:" + runID + ":" + logID
	}
	return rows.Err()
}

// Keep the same locks as individual release checks, ordered across all
// services. Only current installations with matching task receipts qualify.
func installedReleaseHosts(ctx context.Context, tx *sql.Tx, envID string, sources []historicalInstall) error {
	var versions, services, apps, ids, keys pq.StringArray
	byService := make(map[string]*historicalInstall)
	for i := range sources {
		r := &sources[i]
		if r.releaseKey == "" {
			continue
		}
		byService[r.service] = r
		versions = append(versions, r.versionID)
		services = append(services, r.service)
		apps = append(apps, r.app)
		ids = append(ids, r.releaseID)
		keys = append(keys, r.releaseKey)
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT req.service,n.name
 FROM unnest($2::text[],$3::text[],$4::text[],$5::text[],$6::text[]) req(version_id,service,app,id,key)
 JOIN release_records r ON r.id=req.id AND r.application=req.app AND r.idempotency_key=req.key
 JOIN delivery_version_services v ON v.version_id=req.version_id AND v.service_name=req.service AND v.app=r.application
 JOIN release_tasks t ON t.release_id=r.id AND t.status='succeeded' AND NOT t.result_uncertain
 JOIN node_agents n ON n.id=t.node_id AND n.project_id=r.project_id AND n.environment=r.environment AND n.name=t.node_name
 JOIN release_installations a ON a.release_id=r.id AND a.task_id=t.id AND a.node_id=n.id
   AND a.application=r.application AND a.environment=r.environment AND a.queue_seq=t.queue_seq
 WHERE r.project_id=$1 AND r.status='succeeded'
   AND n.disabled_at IS NULL AND n.retired_at IS NULL AND n.name<>''
   AND EXISTS (SELECT 1 FROM release_receipts p WHERE p.task_id=t.id AND p.attempt=t.attempt)
 ORDER BY n.id,a.application,a.environment,req.service FOR SHARE OF a,n`, envID, versions, services, apps, ids, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var service, host string
		if err := rows.Scan(&service, &host); err != nil {
			return err
		}
		r := byService[service]
		r.jobID = r.releaseID
		r.hosts = append(r.hosts, host)
	}
	return rows.Err()
}

func insertInferences(ctx context.Context, tx *sql.Tx, envID, product string, sources []historicalInstall) (BootstrapResult, error) {
	var services, targets, versions, ids, templates, jobs pq.StringArray
	var out BootstrapResult
	for _, r := range sources {
		seen := make(map[string]bool, len(r.hosts))
		for _, host := range r.hosts {
			host = strings.TrimSpace(host)
			if host == "" || seen[host] {
				continue
			}
			seen[host] = true
			services = append(services, r.service)
			targets = append(targets, host)
			versions = append(versions, r.version)
			ids = append(ids, r.versionID)
			templates = append(templates, r.template)
			jobs = append(jobs, r.jobID)
		}
		if len(seen) == 0 {
			out.Skipped++
		}
	}
	if len(services) == 0 {
		return out, nil
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory(
 env_id,service_name,target_key,target_kind,product,version,version_id,template_ref,last_execution_id,source_status,updated_at
) SELECT $1,service,target,'host',$2,version,version_id,template,job,$9,now()
 FROM unnest($3::text[],$4::text[],$5::text[],$6::text[],$7::text[],$8::text[]) req(service,target,version,version_id,template,job)
 ORDER BY service,target
 ON CONFLICT(env_id,service_name,target_key) DO NOTHING`, envID, product, services, targets, versions, ids, templates, jobs, LedgerSourceInferred)
	if err != nil {
		return BootstrapResult{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return BootstrapResult{}, err
	}
	out.Inserted = int(n)
	// Existing rows win, even when a concurrent verified write got there
	// first. Check any apparent conflicts so a dropped write cannot pass.
	if out.Inserted != len(services) {
		var covered int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM unnest($2::text[],$3::text[]) req(service,target)
 JOIN delivery_live_inventory i ON i.env_id=$1 AND i.service_name=req.service AND i.target_key=req.target`, envID, services, targets).Scan(&covered); err != nil {
			return BootstrapResult{}, err
		}
		if covered != len(services) {
			return BootstrapResult{}, errors.New("未能完整写入推断台账")
		}
	}
	return out, nil
}
