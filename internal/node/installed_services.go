package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/openapi"
	"net/http"
	"time"

	"hiops/internal/agentproto"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/node/enroll"
	"hiops/internal/release"
	"hiops/internal/store"
)

const installedServicesSchema = `
ALTER TABLE relay_node_lifecycle
 DROP CONSTRAINT relay_node_lifecycle_action_check,
 ADD COLUMN installed_task_id text REFERENCES relay_release_tasks(id),
 ADD COLUMN installed_release_id text REFERENCES relay_releases(id),
 ADD COLUMN installed_artifact_sha256 text CHECK (installed_artifact_sha256 ~ '^[0-9a-f]{64}$'),
 ADD COLUMN installed_config_sha256 text CHECK (installed_config_sha256 ~ '^[0-9a-f]{64}$'),
 ADD COLUMN installed_package_format text CHECK (installed_package_format IN ('executable','elasticsearch-tar')),
 ADD COLUMN installed_authority text,
 ADD COLUMN request_key text,
 ADD COLUMN observed_health text CHECK (observed_health IN ('healthy','unhealthy','not-running','unknown')),
 ADD COLUMN result_reason text CHECK (result_reason IN ('installation-changed','policy-unavailable','service-unavailable','health-check-failed','action-unconfirmed')),
 ADD COLUMN receipt_hash text,
 ADD CONSTRAINT relay_node_lifecycle_work_kind CHECK (
   (installed_task_id IS NULL AND action IN ('start','stop','reload','status')
    AND num_nonnulls(installed_release_id,installed_artifact_sha256,installed_config_sha256,installed_package_format,installed_authority,
      request_key,observed_health,result_reason,receipt_hash)=0)
   OR
   (installed_task_id IS NOT NULL AND action IN ('start','stop','restart','status')
    AND num_nonnulls(installed_release_id,installed_artifact_sha256,installed_config_sha256,installed_package_format,installed_authority,request_key)=6)
 );
CREATE UNIQUE INDEX relay_installed_service_request ON relay_node_lifecycle(project_id,actor,request_key)
 WHERE installed_task_id IS NOT NULL;
CREATE INDEX relay_installed_service_history ON relay_node_lifecycle(project_id,node_id,application,created_at DESC,id DESC)
 WHERE installed_task_id IS NOT NULL;
`

// The local policy allows 30 seconds each for systemd and the health probe.
// Leave time for state reads, installation verification and the report.
const installedServiceLeaseSeconds = 120

type installedService struct {
	NodeID        string `json:"nodeId"`
	NodeName      string `json:"nodeName"`
	Application   string `json:"application"`
	Environment   string `json:"environment"`
	ReleaseID     string `json:"releaseId"`
	TaskID        string `json:"taskId"`
	PackageFormat string `json:"packageFormat"`
	Version       string `json:"version"`

	LastOperation *installedServiceOperation `json:"lastOperation,omitempty"`
}

type installedServiceOperation struct {
	ID          string     `json:"id"`
	NodeID      string     `json:"nodeId"`
	Application string     `json:"application"`
	ReleaseID   string     `json:"releaseId"`
	TaskID      string     `json:"taskId"`
	Action      string     `json:"action"`
	Status      string     `json:"status"`
	State       string     `json:"state"`
	Health      string     `json:"health"`
	Reason      string     `json:"reason"`
	CreatedAt   time.Time  `json:"createdAt"`
	FinishedAt  *time.Time `json:"finishedAt"`
}

// NodeInstalledServiceOperationRequest is the request payload for POST
// /environments/{project}/host-services/{node}/operations (P5-24 G01).
type NodeInstalledServiceOperationRequest struct {
	Application string `json:"application" label:"应用标识" desc:"已安装服务所属应用标识" required:"true" minLength:"1" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	ReleaseID   string `json:"releaseId" label:"发布编号" desc:"当前已确认安装的发布编号" required:"true" minLength:"1" maxLength:"128"`
	TaskID      string `json:"taskId" label:"节点任务编号" desc:"当前已确认安装的节点任务编号" required:"true" minLength:"1" maxLength:"128"`
	Action      string `json:"action" label:"服务动作" desc:"对已安装服务执行的控制动作" required:"true" enum:"start,stop,restart,status"`
}

type installedServiceInput = NodeInstalledServiceOperationRequest

func (s *Service) registerInstalledServices(mux *http.ServeMux) {
	s.registerEnvironmentAlias(mux, "GET", "/host-services", perm.PermNodeAgentRead, "查询环境已安装主机服务列表", nil, s.listInstalledServices)
	s.registerEnvironmentAlias(mux, "GET", "/host-services/{node}/operations", perm.PermNodeAgentRead, "查询节点已安装服务操作记录", nil, s.listInstalledServiceOperations)
	s.registerEnvironmentAlias(mux, "POST", "/host-services/{node}/operations", perm.PermNodeServiceControl, "提交已安装主机服务操作", NodeInstalledServiceOperationRequest{}, s.submitInstalledServiceOperation)
	s.handleAgentRoute(mux, "POST", agentproto.InstalledServicesClaimPath, s.claimInstalledServiceOperation)
}

// A release becomes a service target only after its successful node task
// became the current installation for the registered node's environment.
const installedServiceSources = `
 FROM node_agents n
 JOIN release_installations i ON i.node_id=n.id AND i.environment=n.environment
 JOIN release_records r ON r.id=i.release_id AND r.project_id=n.project_id AND r.environment=i.environment AND r.application=i.application
 JOIN release_tasks t ON t.id=i.task_id AND t.release_id=i.release_id AND t.node_id=n.id AND t.queue_seq=i.queue_seq
 WHERE n.disabled_at IS NULL AND n.token_hash<>''
   AND t.status='succeeded' AND NOT t.result_uncertain
   AND r.package_format IN ('executable','elasticsearch-tar')
`

// 节点没按时领取或回报的操作，不等后台整理，读的时候就按过期、待核对显示。
const serviceOperationFields = `id,node_id,application,installed_release_id,installed_task_id,action,
 CASE WHEN status='leased' AND lease_until<statement_timestamp() THEN 'unknown'
      WHEN status='queued' AND created_at<statement_timestamp()-interval '5 minutes' THEN 'expired'
      ELSE status END,coalesce(observed_state,''),
 CASE WHEN status='leased' AND lease_until<statement_timestamp() THEN 'unknown' ELSE coalesce(observed_health,'') END,
 CASE WHEN status='leased' AND lease_until<statement_timestamp() THEN 'action-unconfirmed' ELSE coalesce(result_reason,'') END,
 created_at,CASE WHEN status='leased' AND lease_until<statement_timestamp() THEN lease_until
     WHEN status='queued' AND created_at<statement_timestamp()-interval '5 minutes' THEN created_at+interval '5 minutes'
     ELSE finished_at END`

func (o *installedServiceOperation) fields() []any {
	return []any{&o.ID, &o.NodeID, &o.Application, &o.ReleaseID, &o.TaskID, &o.Action, &o.Status, &o.State, &o.Health, &o.Reason, &o.CreatedAt, &o.FinishedAt}
}

// 环境里每个服务的最近一次操作
func (s *Service) latestServiceOperations(ctx context.Context, project string) (map[string]*installedServiceOperation, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT ON (node_id,application) `+serviceOperationFields+`
 FROM node_service_operations WHERE project_id=$1 AND installed_task_id IS NOT NULL
 ORDER BY node_id,application,created_at DESC,id DESC`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	latest := map[string]*installedServiceOperation{}
	for rows.Next() {
		var item installedServiceOperation
		if err := rows.Scan(item.fields()...); err != nil {
			return nil, err
		}
		latest[item.NodeID+" "+item.Application] = &item
	}
	return latest, rows.Err()
}

func (s *Service) listInstalledServices(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	latest, err := s.latestServiceOperations(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT n.id,n.name,i.application,i.environment,i.release_id,i.task_id,r.package_format,r.artifact_version`+
		installedServiceSources+` AND n.project_id=$1 ORDER BY n.name,n.id,i.application`, r.PathValue("project"))
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer rows.Close()
	items := []installedService{}
	for rows.Next() {
		var item installedService
		if err := rows.Scan(&item.NodeID, &item.NodeName, &item.Application, &item.Environment, &item.ReleaseID, &item.TaskID, &item.PackageFormat, &item.Version); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		item.LastOperation = latest[item.NodeID+" "+item.Application]
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, release.CatalogItems[installedService]{Items: items})
}

func (s *Service) listInstalledServiceOperations(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	ctx := r.Context()
	project, node, app := r.PathValue("project"), r.PathValue("node"), r.URL.Query().Get("application")
	if !release.ValidReleaseText(node, 128) || !release.ApplicationSlug.MatchString(app) {
		httpx.Fail(w, http.StatusBadRequest, "请提供有效的登记节点和应用")
		return
	}
	var exists bool
	if err := s.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM node_agents WHERE project_id=$1 AND id=$2)", project, node).Scan(&exists); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if !exists {
		httpx.Fail(w, http.StatusNotFound, "当前环境没有此登记节点")
		return
	}
	rows, err := s.DB.QueryContext(ctx, `
 SELECT `+serviceOperationFields+`
 FROM node_service_operations
 WHERE project_id=$1 AND node_id=$2 AND application=$3 AND installed_task_id IS NOT NULL
 ORDER BY created_at DESC,id DESC`, project, node, app)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer rows.Close()
	items := []installedServiceOperation{}
	for rows.Next() {
		var item installedServiceOperation
		if err := rows.Scan(item.fields()...); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, release.CatalogItems[installedServiceOperation]{Items: items})
}

func (s *Service) submitInstalledServiceOperation(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Project(w, r, "operator")
	if !ok {
		return
	}
	project, node := r.PathValue("project"), r.PathValue("node")
	key, err := release.ReleaseRequestKey(r)
	if err != nil || key == "" {
		httpx.Fail(w, http.StatusBadRequest, "请提供有效的 Idempotency-Key")
		return
	}
	var input installedServiceInput
	if httpx.StrictJSON(http.MaxBytesReader(w, r.Body, 4<<10), &input) != nil || !release.ValidReleaseText(node, 128) ||
		!release.ApplicationSlug.MatchString(input.Application) || !release.ValidReleaseText(input.ReleaseID, 128) ||
		!release.ValidReleaseText(input.TaskID, 128) || !agentproto.ValidInstalledServiceAction(input.Action) {
		httpx.Fail(w, http.StatusBadRequest, "已安装软件的服务动作无效")
		return
	}
	id, err := s.queueInstalledServiceOperation(r, project, node, actor.ID, key, input)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusAccepted, map[string]string{"id": id})
}

// Bind admission to the local account and active environment level at submission.
// A later grant cannot revive work from a withdrawn or downgraded grant.
func readInstalledServiceAuthority(ctx context.Context, tx *sql.Tx, project, actor string) (string, error) {
	var version string
	err := tx.QueryRowContext(ctx, `SELECT CASE
 WHEN u.is_admin THEN 'platform:' || u.xmin::text
 ELSE m.project_id || ':' || m.level || ':' || m.xmin::text || ':' || u.xmin::text
 END
 FROM iam_users u
 LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id AND m.level IN ('manage','operate')
 WHERE u.id=$2 AND `+iam.ActiveLocalAccount+` AND (u.is_admin OR m.user_id IS NOT NULL)
 FOR SHARE OF u`, project, actor).Scan(&version)
	return version, err
}

func (s *Service) queueInstalledServiceOperation(r *http.Request, project, node, actor, key string, input installedServiceInput) (string, error) {
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, _, err := iam.LockLocalSession(r, tx, actor, false); err != nil {
		return "", err
	}
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return "", err
	}
	authority, err := readInstalledServiceAuthority(ctx, tx, project, actor)
	if err != nil {
		return "", err
	}
	var id, savedNode string
	var saved installedServiceInput
	err = tx.QueryRowContext(ctx, `SELECT id,node_id,application,installed_release_id,installed_task_id,action
 FROM node_service_operations WHERE project_id=$1 AND actor=$2 AND request_key=$3 AND installed_task_id IS NOT NULL`, project, actor, key).
		Scan(&id, &savedNode, &saved.Application, &saved.ReleaseID, &saved.TaskID, &saved.Action)
	if err == nil {
		if saved != input || savedNode != node {
			return "", httpx.ReleaseConflict("该幂等键已用于不同的主机服务动作")
		}
		return id, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}

	var environment, name, address, tokenHash string
	err = tx.QueryRowContext(ctx, `SELECT environment,name,coalesce(address,''),token_hash FROM node_agents
 WHERE project_id=$1 AND id=$2 AND disabled_at IS NULL AND token_hash<>'' FOR NO KEY UPDATE`, project, node).
		Scan(&environment, &name, &address, &tokenHash)
	if err != nil {
		return "", err
	}

	var format, artifact, config string
	err = tx.QueryRowContext(ctx, `SELECT r.package_format,r.artifact_sha256,r.config_sha256`+installedServiceSources+
		` AND n.project_id=$1 AND n.id=$2 AND i.application=$3 AND i.release_id=$4 AND i.task_id=$5`,
		project, node, input.Application, input.ReleaseID, input.TaskID).Scan(&format, &artifact, &config)
	if err != nil {
		return "", release.ReleaseConflictIfMissing(err, "当前已确认安装版本与请求不符，请刷新软件清单")
	}
	if err := expireNodeLifecycle(ctx, tx, node); err != nil {
		return "", err
	}
	var busy bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_service_operations WHERE node_id=$1 AND status IN ('queued','leased'))`, node).Scan(&busy)
	if err != nil {
		return "", err
	}
	if busy {
		return "", httpx.ReleaseConflict("节点已有待处理的服务动作")
	}
	id = store.UID()
	_, err = tx.ExecContext(ctx, `
 INSERT INTO node_service_operations
 (id,project_id,node_id,application,environment,target_name,target_address,target_token_hash,actor,action,status,
  installed_task_id,installed_release_id,installed_artifact_sha256,installed_config_sha256,installed_package_format,installed_authority,request_key)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'queued',$11,$12,$13,$14,$15,$16,$17)`, id, project, node, input.Application, environment, name, address, tokenHash, actor, input.Action,
		input.TaskID, input.ReleaseID, artifact, config, format, authority, key)
	if err != nil {
		return "", err
	}
	if err := auditpkg.Record(ctx, tx, project, actor, "host-service."+input.Action, id); err != nil {
		return "", err
	}
	return id, tx.Commit()
}

const currentInstalledServiceBinding = installedServiceSources + `
 AND n.id=d.node_id AND n.project_id=d.project_id AND n.name=d.target_name
 AND coalesce(n.address,'')=d.target_address AND n.environment=d.environment AND n.token_hash=d.target_token_hash
 AND i.application=d.application AND i.release_id=d.installed_release_id AND i.task_id=d.installed_task_id
 AND r.artifact_sha256=d.installed_artifact_sha256 AND r.config_sha256=d.installed_config_sha256 AND r.package_format=d.installed_package_format
`

func (s *Service) claimInstalledServiceOperation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, agent, err := s.Release.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	work, err := takeInstalledServiceOperation(ctx, tx, agent)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"work": work})
}

func takeInstalledServiceOperation(ctx context.Context, tx *sql.Tx, agent release.ReleaseAgentIdentity) (*agentproto.LifecycleWork, error) {
	if err := expireNodeLifecycle(ctx, tx, agent.ID); err != nil {
		return nil, err
	}
	var item agentproto.LifecycleWork
	var actor, authority string
	var current bool
	item.Installed = &agentproto.LifecycleInstallation{}
	err := tx.QueryRowContext(ctx, `SELECT d.id,d.action,d.application,d.environment,d.actor,d.installed_authority,
 d.installed_task_id,d.installed_release_id,d.installed_artifact_sha256,d.installed_config_sha256,d.installed_package_format,
 EXISTS(SELECT 1`+currentInstalledServiceBinding+`)
 FROM node_service_operations d
 WHERE d.node_id=$1 AND d.project_id=$2 AND d.status='queued' AND d.installed_task_id IS NOT NULL`, agent.ID, agent.Project).
		Scan(&item.ID, &item.Action, &item.Application, &item.Environment, &actor, &authority,
			&item.Installed.TaskID, &item.Installed.ReleaseID, &item.Installed.ArtifactSHA256, &item.Installed.ConfigSHA256,
			&item.Installed.PackageFormat, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !current {
		return nil, rejectQueuedInstalledService(ctx, tx, item.ID, agentproto.ReasonInstallationChanged)
	}
	version, err := readInstalledServiceAuthority(ctx, tx, agent.Project, actor)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if version != authority {
		return nil, rejectQueuedInstalledService(ctx, tx, item.ID, "")
	}

	if err := release.RecoverReleaseTasks(ctx, tx, agent.Project, agent.ID); err != nil {
		return nil, err
	}
	var installing bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM release_tasks
 WHERE node_id=$1 AND status IN ('queued','running') AND (status='running' OR result_uncertain))`, agent.ID).Scan(&installing)
	if err != nil || installing {
		return nil, err
	}
	updating, err := enroll.ProvisionInFlight(ctx, tx, agent.ID)
	if err != nil || updating {
		return nil, err
	}

	item.Lease, err = release.RandomReleaseLease()
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE node_service_operations
 SET status='leased',lease_hash=$2,lease_until=clock_timestamp()+($3*interval '1 second') WHERE id=$1`, item.ID, release.ReleaseHash([]byte(item.Lease)), installedServiceLeaseSeconds)
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func rejectQueuedInstalledService(ctx context.Context, tx *sql.Tx, id, reason string) error {
	_, err := tx.ExecContext(ctx, `UPDATE node_service_operations
 SET status='failed',observed_health='unknown',result_reason=nullif($2,''),finished_at=clock_timestamp() WHERE id=$1`, id, reason)
	return err
}

func finishInstalledService(ctx context.Context, tx *sql.Tx, id, action, status string, report agentproto.LifecycleResult) error {
	var project, actor, authority, previousReceipt string
	var current bool
	err := tx.QueryRowContext(ctx, `SELECT d.project_id,d.actor,d.installed_authority,coalesce(d.receipt_hash,''),
 EXISTS(SELECT 1`+currentInstalledServiceBinding+`) FROM node_service_operations d WHERE d.id=$1`, id).
		Scan(&project, &actor, &authority, &previousReceipt, &current)
	if err != nil {
		return err
	}
	if !current {
		return httpx.ReleaseConflict("当前已确认安装版本与服务动作不符")
	}
	version, err := readInstalledServiceAuthority(ctx, tx, project, actor)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if version != authority {
		return httpx.ReleaseConflict("发起人的当前环境权限已变更")
	}

	outcome, err := validateInstalledServiceResult(action, report)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(report)
	if err != nil {
		return err
	}
	hash := release.ReleaseHash(payload)
	if status != "leased" {
		if previousReceipt == hash {
			return nil
		}
		return httpx.ReleaseConflict("已安装软件的服务动作已结束")
	}
	result, err := tx.ExecContext(ctx, `UPDATE node_service_operations
 SET status=$2,observed_state=nullif($3,''),observed_health=$4,result_reason=nullif($5,''),
 receipt_hash=$6,finished_at=clock_timestamp() WHERE id=$1 AND lease_until>=clock_timestamp()`, id, outcome, report.State, report.Health, report.Reason, hash)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count != 1 {
		return httpx.ReleaseConflict("已安装软件的服务动作租约已过期")
	}
	return nil
}

func validateInstalledServiceResult(action string, report agentproto.LifecycleResult) (string, error) {
	invalid := &httpx.ReleaseError{Status: http.StatusBadRequest, Message: "已安装软件的服务回执状态无效"}
	if report.State != "" && !agentproto.ValidLifecycleState("status", report.State) {
		return "", invalid
	}
	switch report.Health {
	case agentproto.HealthHealthy, agentproto.HealthUnhealthy:
		if report.State != "active" {
			return "", invalid
		}
	case agentproto.HealthNotRunning:
		if report.State != "inactive" && report.State != "failed" {
			return "", invalid
		}
	case agentproto.HealthUnknown:
	default:
		return "", invalid
	}
	switch report.Reason {
	case "", agentproto.ReasonInstallationChanged, agentproto.ReasonPolicyUnavailable, agentproto.ReasonServiceUnavailable,
		agentproto.ReasonHealthCheckFailed, agentproto.ReasonActionUnconfirmed:
	default:
		return "", invalid
	}
	if (report.Health == agentproto.HealthUnhealthy) != (report.Reason == agentproto.ReasonHealthCheckFailed) ||
		report.Uncertain != (report.Reason == agentproto.ReasonActionUnconfirmed) ||
		report.Uncertain && report.Health != agentproto.HealthUnknown {
		return "", invalid
	}
	if report.Success {
		switch action {
		case "status":
			if report.State == "" || report.Reason != "" && report.Reason != agentproto.ReasonHealthCheckFailed {
				return "", invalid
			}
			switch report.State {
			case "active":
				if report.Health == agentproto.HealthUnknown {
					return "", invalid
				}
			case "inactive", "failed":
				if report.Health != agentproto.HealthNotRunning {
					return "", invalid
				}
			}
		case "start", "restart":
			if report.State != "active" || report.Health != agentproto.HealthHealthy || report.Reason != "" {
				return "", invalid
			}
		case "stop":
			if report.State != "inactive" || report.Health != agentproto.HealthNotRunning || report.Reason != "" {
				return "", invalid
			}
		}
		return "succeeded", nil
	}
	if report.Uncertain {
		return "unknown", nil
	}
	return "failed", nil
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "host_operations", Operations: map[string]openapi.OperationOverride{
		"GET /environments/{project}/host-services": {ResponseTypes: []any{struct {
			Items []installedService `json:"items"`
		}{}}},
		"GET /environments/{project}/host-services/{node}/operations": {ResponseTypes: []any{struct {
			Items []installedServiceOperation `json:"items"`
		}{}}},
		"POST /environments/{project}/host-services/{node}/operations": {SuccessStatus: "202", QueryParameters: []map[string]any{openapi.RequestKey(true)}, ResponseTypes: []any{struct {
			Id string `json:"id"`
		}{}}},
		"POST /environments/{project}/node-lifecycle": {SuccessStatus: "202", ResponseTypes: []any{struct {
			Id string `json:"id"`
		}{}}},
	}})
}
