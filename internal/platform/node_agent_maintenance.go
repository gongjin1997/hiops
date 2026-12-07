package platform

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"liveops/internal/legacyagent"
	"liveops/internal/legacycmdb"
	"liveops/internal/nodeprovision"
)

const agentMaintenanceSchemaVersion = 90

const agentMaintenanceSchema = `
CREATE TABLE relay_legacy_agent_maintenance (
 job_id text PRIMARY KEY REFERENCES relay_node_agent_installs(id),
 project_id text NOT NULL REFERENCES projects(id),
 actor text NOT NULL REFERENCES users(id),
 app_id text NOT NULL, directory_id integer NOT NULL CHECK (directory_id>0),
 log_id integer NOT NULL CHECK (log_id>0),
 request_key text, requested_version text NOT NULL,
 directory_created timestamp, receipt_hash text, applied_version text,
 UNIQUE(project_id,app_id,log_id)
);
CREATE UNIQUE INDEX relay_legacy_agent_maintenance_request ON relay_legacy_agent_maintenance(project_id,actor,request_key)
 WHERE request_key IS NOT NULL;
CREATE INDEX relay_legacy_agent_maintenance_actor ON relay_legacy_agent_maintenance(actor);`

type agentMaintenance struct {
	id, app, actor, action, status, node, name, address, requestedVersion, version, digest, receipt string
	environment                                                                                     string
	directory, log                                                                                  int
	created                                                                                         sql.NullTime
}

const maintenanceColumns = `q.id,b.app_id,b.actor,q.action,q.status,q.node_id,q.node_name,q.node_address,
 b.requested_version,coalesce(q.version,''),coalesce(q.digest,''),coalesce(b.receipt_hash,''),b.directory_id,b.log_id,b.directory_created`
const maintenanceJoin = ` FROM relay_legacy_agent_maintenance b JOIN relay_node_agent_installs q ON q.id=b.job_id
 AND q.project_id=b.project_id AND q.actor=b.actor `

func scanAgentMaintenance(row *sql.Row) (agentMaintenance, error) {
	var b agentMaintenance
	err := row.Scan(&b.id, &b.app, &b.actor, &b.action, &b.status, &b.node, &b.name, &b.address, &b.requestedVersion, &b.version, &b.digest, &b.receipt, &b.directory, &b.log, &b.created)
	return b, err
}

func (b agentMaintenance) pending() bool { return b.status == "queued" || b.status == "leased" }

func (b agentMaintenance) result(project string) legacyagent.AgentMaintenanceResult {
	message := map[string]string{
		"queued": "维护任务已受理", "leased": "节点已领取维护任务", "succeeded": "节点维护已完成",
		"failed": "节点维护失败", "rolled_back": "新发行启动失败，已恢复上一发行",
		"expired": "维护任务在领取前失效", "unknown": "已派发的维护结果待核对",
	}[b.status]
	return legacyagent.AgentMaintenanceResult{ID: b.id, Status: b.status, Message: message, LogID: b.log,
		StatusURL: "/liveops/api/v1/environments/" + url.PathEscape(project) + "/nodes/" + url.PathEscape(b.node) + "/provision/" + url.PathEscape(b.id)}
}

func (s *Server) queueDirectoryAgentMaintenance(r *http.Request, action, version string, id int) (legacyagent.AgentMaintenanceResult, error) {
	var empty legacyagent.AgentMaintenanceResult
	project, app, actor := r.PathValue("project"), r.Header.Get("ops-appid"), r.Header.Get("userid")
	if project == "" || app == "" || id < 1 || id > 2147483647 || !nodeprovision.ValidAction(action) ||
		(action != "uninstall" && version != "" && !nodeprovision.ValidVersion(version)) {
		return empty, &releaseError{422, "节点目录、维护动作或版本无效"}
	}
	if action == "uninstall" {
		version = ""
	}
	key, err := releaseRequestKey(r)
	if err != nil {
		return empty, err
	}
	if key != "" {
		key = releaseHash([]byte(key))
	}
	ctx := r.Context()
	tx, err := s.agentControlDB().BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	if err = lockReleaseProject(ctx, tx, project); err != nil {
		return empty, err
	}
	if _, err = riskProjectSession(r, tx, actor, project, "admin"); err != nil {
		return empty, err
	}
	if key != "" {
		prior, err := scanAgentMaintenance(tx.QueryRowContext(ctx, "SELECT "+maintenanceColumns+maintenanceJoin+
			"WHERE b.project_id=$1 AND b.actor=$2 AND b.request_key=$3", project, actor, key))
		if err == nil {
			if prior.app != app || prior.directory != id || prior.action != action || prior.requestedVersion != version {
				return empty, releaseConflict("该幂等键已用于其他节点维护")
			}
			if prior.pending() {
				if err = s.reconcileLegacyAgentMaintenance(ctx, tx, project, prior.node); err != nil {
					return empty, err
				}
				if err = tx.QueryRowContext(ctx, "SELECT status FROM relay_node_agent_installs WHERE id=$1", prior.id).Scan(&prior.status); err != nil {
					return empty, err
				}
			}
			return prior.result(project), tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return empty, err
		}
	}

	expectedApp, err := s.agentMaintenanceApp(ctx, tx, project)
	if err != nil {
		return empty, err
	}
	if app != expectedApp {
		return empty, releaseConflict("Agent 目录不属于当前环境应用")
	}
	b := agentMaintenance{app: app, actor: actor, action: action, status: "queued", requestedVersion: version, directory: id}
	token, err := s.resolveDirectoryAgent(ctx, tx, project, &b)
	if errors.Is(err, errDirectoryAgentExternal) && r.Header.Get("X-LiveOps-Agent-Binding") == "" &&
		legacyagent.HasSiteAgentMaintenanceAction(s.platformServer().options.HeartbeatProviders[project], project, app, action, b.directory, b.name, b.address) {
		return legacyagent.AgentMaintenanceResult{LegacySite: true}, tx.Commit()
	}
	if err != nil {
		return empty, err
	}
	if fence := r.Header.Get("X-LiveOps-Agent-Binding"); fence != "" && fence != directoryAgentBinding(project, b, token) {
		return empty, releaseConflict("Agent 目录或当前节点凭据已变更，请重新打开维护窗口")
	}
	if err = s.expireNodeProvision(ctx, tx, project, b.node); err != nil {
		return empty, err
	}
	if action != "uninstall" {
		err = tx.QueryRowContext(ctx, `SELECT version,digest FROM relay_node_agent_candidates
 WHERE node_id=$1 AND project_id=$2 AND role='agent' AND token_hash=$3 AND ($4='' OR version=$4)
 ORDER BY received_at DESC,version DESC LIMIT 1`, b.node, project, token, version).Scan(&b.version, &b.digest)
	} else {
		var known bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_agent_candidates WHERE node_id=$1 AND project_id=$2
 AND role='agent' AND token_hash=$3) OR EXISTS(SELECT 1 FROM relay_node_agent_installs WHERE node_id=$1 AND project_id=$2
 AND role='agent' AND node_token_hash=$3 AND action IN ('install','upgrade') AND status IN ('succeeded','rolled_back'))`, b.node, project, token).Scan(&known)
		if err == nil && !known {
			err = sql.ErrNoRows
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return empty, &releaseError{422, "节点没有当前凭据下验证过的 Agent 发行"}
	}
	if err != nil {
		return empty, err
	}

	if expected := r.Header.Get("X-LiveOps-Agent-Candidate"); expected != "" && expected != b.digest {
		return empty, releaseConflict("候选版本摘要已变更，请重新核对")
	}

	prior, err := scanAgentMaintenance(tx.QueryRowContext(ctx, "SELECT "+maintenanceColumns+maintenanceJoin+`
 WHERE b.project_id=$1 AND q.node_id=$2 AND q.node_token_hash=$3 AND q.status IN ('queued','leased')`, project, b.node, token))
	if err == nil {
		if key != "" || prior.app != app || prior.directory != id || prior.actor != actor || prior.action != action ||
			prior.version != b.version || prior.digest != b.digest || prior.created != b.created {
			return empty, releaseConflict("节点已有待完成的安装维护")
		}
		return prior.result(project), tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return empty, err
	}

	// A second click after a successful run returns that same work. A
	// different intervening action or release needs its own work record.
	if key == "" {
		prior, err = scanAgentMaintenance(tx.QueryRowContext(ctx, "SELECT "+maintenanceColumns+maintenanceJoin+`
 WHERE b.project_id=$1 AND q.node_id=$2 AND q.node_token_hash=$3 AND q.id=(
 SELECT last.id FROM relay_node_agent_installs last WHERE last.node_id=$2 AND last.project_id=$1 AND last.role='agent'
 ORDER BY last.created_at DESC,last.id DESC LIMIT 1)`, project, b.node, token))
		if err == nil && prior.status == "succeeded" && prior.app == app && prior.directory == id && prior.actor == actor &&
			prior.action == action && prior.version == b.version && prior.digest == b.digest && prior.created == b.created {
			return prior.result(project), tx.Commit()
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return empty, err
		}
	}

	busy, err := nodeProvisionInFlight(ctx, tx, b.node)
	if err != nil {
		return empty, err
	}
	if busy {
		return empty, releaseConflict("节点的上一项维护仍在租约期内")
	}
	b.id, err = s.queueNodeProvisionTx(ctx, tx, project, actor, b.node, action, b.version, uid())
	if err != nil {
		return empty, err
	}
	if err = s.roleEnvironmentSQL(ctx, tx, project, func() error {
		return tx.QueryRowContext(ctx, `INSERT INTO ap_operate_log_t(app_id,target_type,target_id,host_name,host_ip,plugin_name,
 operate_type,operate_result,operate_log,created_by,created_date)
 VALUES($1,'agent',$2,$3,$4,'base_agent',$5,'queued',$6,$7,clock_timestamp()) RETURNING id`,
			app, id, b.name, b.address, action, legacyagent.AgentMaintenanceLogPrefix+b.id, actor).Scan(&b.log)
	}); err != nil {
		return empty, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO relay_legacy_agent_maintenance(job_id,project_id,actor,app_id,directory_id,log_id,request_key,requested_version,directory_created)
 VALUES($1,$2,$3,$4,$5,$6,nullif($7,''),$8,$9)`, b.id, project, actor, app, id, b.log, key, version, b.created)
	if err != nil {
		return empty, err
	}
	return b.result(project), tx.Commit()
}

func loadAgentMaintenance(ctx context.Context, tx *sql.Tx, project, node, id string) (agentMaintenance, error) {
	return scanAgentMaintenance(tx.QueryRowContext(ctx, "SELECT "+maintenanceColumns+maintenanceJoin+
		"WHERE q.project_id=$1 AND q.node_id=$2 AND q.id=$3 FOR UPDATE OF q,b", project, node, id))
}

func (s *Server) maintenanceDirectoryCurrent(ctx context.Context, tx *sql.Tx, project string, b agentMaintenance) (bool, error) {
	var authorized bool
	err := tx.QueryRowContext(ctx, `SELECT true FROM memberships m JOIN users u ON u.id=m.user_id
        WHERE m.project_id=$1 AND m.user_id=$2 AND m.role='admin' AND u.account_status='active'
        FOR SHARE OF m,u`, project, b.actor).Scan(&authorized)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var matched int
	err = s.roleEnvironmentSQL(ctx, tx, project, func() error {
		if _, err := tx.ExecContext(ctx, "LOCK TABLE ap_agent_t IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT d.id FROM ap_agent_t d WHERE d.app_id=$1 AND d.id=$2 AND d.host_name=$3 AND d.host_ip=$4
 AND d.created_date IS NOT DISTINCT FROM $5::timestamp AND NOT EXISTS(
 SELECT 1 FROM ap_agent_t other WHERE other.app_id=d.app_id AND other.id<>d.id
 AND (lower(other.host_name)=lower(d.host_name) OR other.host_ip=d.host_ip)) FOR NO KEY UPDATE OF d`,
			b.app, b.directory, b.name, b.address, b.created).Scan(&matched)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Server) recordAgentMaintenance(ctx context.Context, tx *sql.Tx, project string, b agentMaintenance, status, version string) error {
	result := status
	switch status {
	case "succeeded":
		result = "success"
	case "failed", "rolled_back":
		result = "fail"
	}
	return s.roleEnvironmentSQL(ctx, tx, project, func() error {
		if status == "succeeded" || status == "rolled_back" {
			var state int
			if b.action == "uninstall" {
				state = 1
			}
			written, err := tx.ExecContext(ctx, `UPDATE ap_agent_t SET state=$5,version=coalesce(nullif($6,''),version),
 last_updated_by=$7,last_updated_date=clock_timestamp() WHERE app_id=$1 AND id=$2 AND host_name=$3 AND host_ip=$4
 AND created_date IS NOT DISTINCT FROM $8::timestamp`,
				b.app, b.directory, b.name, b.address, state, version, b.actor, b.created)
			if err != nil {
				return err
			}
			if n, err := written.RowsAffected(); err != nil || n != 1 {
				return errors.New("Agent maintenance directory changed during result write")
			}
		}
		written, err := tx.ExecContext(ctx, `UPDATE ap_operate_log_t SET operate_result=$8,last_updated_by=$3,last_updated_date=clock_timestamp()
 WHERE app_id=$1 AND id=$2 AND created_by=$3 AND target_type='agent' AND target_id=$4 AND operate_type=$5
 AND host_name=$6 AND host_ip=$7 AND operate_log=$9`,
			b.app, b.log, b.actor, b.directory, b.action, b.name, b.address, result, legacyagent.AgentMaintenanceLogPrefix+b.id)
		if err != nil {
			return err
		}
		if n, err := written.RowsAffected(); err != nil || n != 1 {
			return errors.New("Agent maintenance log no longer matches its work")
		}
		return nil
	})
}

func (s *Server) reconcileLegacyAgentMaintenance(ctx context.Context, tx *sql.Tx, project, node string) error {
	b, err := scanAgentMaintenance(tx.QueryRowContext(ctx, "SELECT "+maintenanceColumns+maintenanceJoin+`
 WHERE q.project_id=$1 AND q.node_id=$2 AND q.status IN ('queued','leased')
 AND ((q.status='queued' AND q.created_at<clock_timestamp()-interval '15 minutes') OR
 (q.status='leased' AND coalesce(q.lease_until<clock_timestamp(),true)) OR NOT (`+validProvisionTarget+`)
 OR NOT EXISTS(SELECT 1 FROM users u WHERE u.id=q.actor AND u.account_status='active')) FOR UPDATE OF q,b`, project, node))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.invalidateLegacyAgentMaintenance(ctx, tx, project, b, b.status == "leased")
}

func (s *Server) invalidateLegacyAgentMaintenance(ctx context.Context, tx *sql.Tx, project string, b agentMaintenance, dispatched bool) error {
	status := "expired"
	if dispatched {
		status = "unknown"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE relay_node_agent_installs SET status=$2,finished_at=clock_timestamp()
 WHERE id=$1`, b.id, status); err != nil {
		return err
	}
	return s.recordAgentMaintenance(ctx, tx, project, b, status, "")
}

func (s *Server) guardAgentMaintenanceClaim(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, work *nodeprovision.Work, alreadyLeased bool) error {
	b, err := loadAgentMaintenance(ctx, tx, agent.Project, agent.ID, work.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	current, err := s.maintenanceDirectoryCurrent(ctx, tx, agent.Project, b)
	if err != nil {
		return err
	}
	if !current {
		work.ID = ""
		return s.invalidateLegacyAgentMaintenance(ctx, tx, agent.Project, b, alreadyLeased)
	}
	if alreadyLeased {
		return nil
	}
	return s.recordAgentMaintenance(ctx, tx, agent.Project, b, "leased", "")
}

func (s *Server) checkAgentMaintenanceReceipt(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, b agentMaintenance, in nodeprovision.Result, nonce string) (bool, error) {
	if !b.pending() {
		var matches bool
		err := tx.QueryRowContext(ctx, `SELECT coalesce(q.lease_hash=$2 AND n.token_hash=q.node_token_hash,false) FROM relay_node_agent_installs q
 JOIN nodes n ON n.id=q.node_id AND n.project_id=q.project_id WHERE q.id=$1`, b.id, releaseHash([]byte(in.Lease))).Scan(&matches)
		return err == nil && matches && b.receipt != "" && b.receipt == maintenanceReceiptHash(in, nonce), err
	}
	current, err := s.maintenanceDirectoryCurrent(ctx, tx, agent.Project, b)
	if err != nil {
		return false, err
	}
	if !current {
		if err = s.invalidateLegacyAgentMaintenance(ctx, tx, agent.Project, b, b.status == "leased"); err != nil {
			return false, err
		}
		return false, errMaintenanceTargetChanged
	}
	return false, nil
}

var errMaintenanceTargetChanged = errors.New("Agent 目录绑定已经变更")

func maintenanceReceiptHash(in nodeprovision.Result, nonce string) string {
	return releaseHash([]byte(strings.Join([]string{in.Status, in.Digest, nonce}, "\x00")))
}

func (s *Server) completeAgentMaintenance(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, b agentMaintenance, in nodeprovision.Result, nonce string) error {
	version := ""
	if in.Status == "succeeded" && b.action != "uninstall" {
		version = b.version
	}
	if in.Status == "rolled_back" {
		// Resolve the previous digest to the actual accepted release for this
		// credential. A verified preinstalled candidate can also own that boot.
		err := tx.QueryRowContext(ctx, `SELECT version FROM (
 SELECT q.version,0 AS priority,q.finished_at AS latest FROM relay_node_agent_installs q WHERE q.project_id=$1 AND q.node_id=$2
 AND q.role='agent' AND q.action IN ('install','upgrade') AND q.status='succeeded' AND q.digest=$3 AND q.observed_digest=$3
 AND q.node_token_hash=(SELECT node_token_hash FROM relay_node_agent_installs WHERE id=$4)
 UNION ALL SELECT c.version,1,c.received_at FROM relay_node_agent_candidates c WHERE c.project_id=$1 AND c.node_id=$2
 AND c.role='agent' AND c.digest=$3 AND c.token_hash=(SELECT node_token_hash FROM relay_node_agent_installs WHERE id=$4)
 ) history ORDER BY priority,latest DESC NULLS LAST,version DESC LIMIT 1`, agent.Project, agent.ID, in.Digest, b.id).Scan(&version)
		if errors.Is(err, sql.ErrNoRows) {
			return releaseConflict("回退发行缺少已确认版本")
		}
		if err != nil {
			return err
		}
	}
	if err := s.recordAgentMaintenance(ctx, tx, agent.Project, b, in.Status, version); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE relay_legacy_agent_maintenance SET receipt_hash=$2,applied_version=nullif($3,'') WHERE job_id=$1`,
		b.id, maintenanceReceiptHash(in, nonce), version); err != nil {
		return err
	}
	if b.action == "install" && in.Status == "succeeded" {
		if err := s.roleEnvironmentSQL(ctx, tx, agent.Project, func() error {
			accepted, err := legacycmdb.ReceiveAgentHostReport(ctx, tx, agent.Project, b.app, b.actor, b.name, b.address)
			if err != nil {
				return err
			}
			state := "rejected"
			if accepted {
				state = "accepted"
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO ap_operate_log_t(app_id,target_type,target_id,host_name,host_ip,plugin_name,
 operate_type,operate_result,operate_log,created_by,created_date)
 VALUES($1,'agent',$2,$3,$4,'base_agent','reportHost',$5,$6,$7,clock_timestamp())`,
				b.app, b.directory, b.name, b.address, state, legacyagent.AgentMaintenanceLogPrefix+b.id, b.actor)
			return err
		}); err != nil {
			return err
		}
	}
	return audit(ctx, tx, agent.Project, b.actor, fmt.Sprintf("node.agent.%s.%s", b.action, in.Status), b.id)
}
