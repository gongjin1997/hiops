package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"liveops/internal/legacyagent"
	"liveops/internal/nodeprovision"
)

const roleLifecyclePath = "/role-lifecycle/{id}"

var errUnmanagedLegacyRole = errors.New("角色目录没有本地受管绑定")

const validLifecycleTarget = validProvisionTarget + `
 AND EXISTS(SELECT 1 FROM users u WHERE u.id=q.actor AND ` + activeLocalAccount + `)`

const lifecyclePastDeadline = `((q.status='queued' AND q.created_at<clock_timestamp()-interval '15 minutes')
 OR (q.status='leased' AND coalesce(q.lease_until<clock_timestamp(),true)))`

const lifecycleJobColumns = `q.id,q.project_id,q.actor,q.node_id,q.node_name,q.node_address,q.node_environment,q.node_token_hash,
 q.role,q.action,q.status,q.version,q.digest,q.role_config,q.lifecycle_binding,q.lifecycle_log_id,
 coalesce(q.lease_hash,''),q.claimed_at,coalesce(q.lifecycle_stop_nonce,''),coalesce(q.lifecycle_receipt_hash,''),
 coalesce(q.lifecycle_message,''),` + lifecyclePastDeadline + `,` + validLifecycleTarget

type roleLifecycleJob struct {
	id, project, actor, address, action, status string
	node                                        nodeRoleProvisionIdentity
	spec                                        nodeprovision.Candidate
	config                                      []byte
	binding                                     roleLifecycleBinding
	logID                                       int
	leaseHash, stopNonce, receiptHash, message  string
	claimed                                     sql.NullTime
	pastDeadline, authorized                    bool
}

func scanLifecycleJob(row catalogScanner) (roleLifecycleJob, error) {
	var q roleLifecycleJob
	var binding []byte
	err := row.Scan(&q.id, &q.project, &q.actor, &q.node.id, &q.node.name, &q.address, &q.node.environment, &q.node.credential,
		&q.spec.Role, &q.action, &q.status, &q.spec.Version, &q.spec.Digest, &q.config, &binding, &q.logID,
		&q.leaseHash, &q.claimed, &q.stopNonce, &q.receiptHash, &q.message, &q.pastDeadline, &q.authorized)
	if err == nil {
		err = json.Unmarshal(binding, &q.binding)
	}
	return q, err
}

func (q roleLifecycleJob) pending() bool {
	return q.status == "queued" || q.status == "leased"
}

func (q roleLifecycleJob) result() legacyagent.RoleActionResult {
	message := q.message
	switch q.status {
	case "queued":
		message = "等待受管节点领取角色作业"
	case "leased":
		message = "受管节点已领取，等待角色运行回执"
	}
	return legacyagent.RoleActionResult{ID: q.id, Status: q.status, Message: message}
}

func (s *Server) handleLegacyRoleLifecycle(r *http.Request, role, action string, id int) (legacyagent.RoleActionResult, bool, error) {
	var out legacyagent.RoleActionResult
	project, app := r.PathValue("project"), r.Header.Get("ops-appid")
	if !nodeprovision.ValidRole(role) || !nodeprovision.IsRoleLifecycle(action) || id < 1 || id > 2147483647 ||
		project == "" || project != s.legacyProject() || app == "" || app != s.legacyAppID() {
		return out, true, policyError("当前应用的角色或启停动作无效")
	}
	job, err := s.queueLegacyRoleLifecycle(r, project, app, role, action, id)
	if errors.Is(err, errUnmanagedLegacyRole) {
		return out, false, nil
	}
	if err != nil {
		var denial *releaseError
		if !errors.As(err, &denial) {
			return out, true, policyError("角色作业暂不可受理")
		}
		return out, true, err
	}
	out = job.result()
	for _, value := range r.Header.Values("Prefer") {
		for _, preference := range strings.Split(value, ",") {
			token, _, _ := strings.Cut(preference, ";")
			if strings.EqualFold(strings.TrimSpace(token), "respond-async") {
				return out, true, nil
			}
		}
	}

	// Keep the browser's original synchronous result within a fixed wait.
	// The supervisor continues from its durable queue when the wait ends.
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for job.pending() {
		select {
		case <-ctx.Done():
			return out, true, nil
		case <-ticker.C:
			job, err = s.roleLifecycleResult(ctx, project, job.id)
			if err != nil {
				return out, true, nil
			}
			out = job.result()
		}
	}
	return out, true, nil
}

func (s *Server) queueLegacyRoleLifecycle(r *http.Request, project, app, role, action string, id int) (roleLifecycleJob, error) {
	var job roleLifecycleJob
	key, err := releaseRequestKey(r)
	if err != nil {
		return job, err
	}
	if key != "" {
		key = releaseHash([]byte(key))
	}
	ctx, actor := r.Context(), r.Header.Get("userid")
	tx, err := s.agentControlDB().BeginTx(ctx, nil)
	if err != nil {
		return job, err
	}
	defer tx.Rollback()
	if err = lockReleaseProject(ctx, tx, project); err != nil {
		return job, err
	}
	if _, err = riskProjectSession(r, tx, actor, project, "admin"); err != nil {
		return job, err
	}
	if key != "" {
		job, err = scanLifecycleJob(tx.QueryRowContext(ctx, `SELECT `+lifecycleJobColumns+` FROM relay_node_agent_installs q
 WHERE q.project_id=$1 AND q.actor=$2 AND q.lifecycle_request_key=$3`, project, actor, key))
		if err == nil {
			if job.spec.Role != role || job.action != action || job.binding.Application != app || job.binding.Directory != id {
				return job, releaseConflict("该幂等键已用于其他角色启停")
			}
			if err := s.reconcileLifecycleJob(ctx, tx, &job); err != nil {
				return job, err
			}
			return job, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return job, err
		}
	}
	managed, err := s.hasManagedRoleDirectory(ctx, tx, project, app, role, id)
	if err != nil {
		return job, err
	}
	if !managed {
		return job, errUnmanagedLegacyRole
	}
	target, err := s.readLifecycleTarget(ctx, tx, project, app, role, action, id, false)
	if err != nil {
		return job, err
	}
	if err = s.expireNodeProvision(ctx, tx, project, target.node.id); err != nil {
		return job, err
	}
	job, err = scanLifecycleJob(tx.QueryRowContext(ctx, `SELECT `+lifecycleJobColumns+` FROM relay_node_agent_installs q
 WHERE q.node_id=$1 AND q.project_id=$2 AND q.action IN ('start','stop') AND q.status IN ('queued','leased')`, target.node.id, project))
	if err == nil && key == "" && job.spec == target.spec && job.action == action && job.binding.Application == app && job.binding.Directory == id {
		if err := validateLifecycleSnapshot(job, target); err == nil {
			return job, tx.Commit()
		}
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return job, err
	}
	var occupied bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_agent_installs WHERE node_id=$1 AND status IN ('queued','leased'))`,
		target.node.id).Scan(&occupied)
	if err != nil {
		return job, err
	}
	if occupied {
		return job, releaseConflict("节点已有待完成的安装或角色维护")
	}
	binding, err := json.Marshal(target.binding)
	if err != nil {
		return job, err
	}
	var config any
	if target.row.config != nil {
		encoded, err := json.Marshal(target.row.config)
		if err != nil {
			return job, err
		}
		config = string(encoded)
	}
	job = roleLifecycleJob{id: uid(), project: project, actor: actor, action: action, status: "queued",
		address: target.row.address, node: target.node, spec: target.spec, binding: target.binding}
	if err = s.roleEnvironmentSQL(ctx, tx, project, func() error {
		return tx.QueryRowContext(ctx, `INSERT INTO ap_operate_log_t(app_id,target_type,target_id,host_name,host_ip,plugin_name,
 operate_type,operate_result,operate_log,created_by,created_date) VALUES($1,$2,$3,$4,$5,$6,$7,'queued',$8,$9,clock_timestamp()) RETURNING id`,
			app, role, id, job.node.name, job.address, "base_"+role, action, lifecycleLog(job.id, job.result().Message), actor).Scan(&job.logID)
	}); err != nil {
		return job, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO relay_node_agent_installs(id,node_id,project_id,actor,node_name,node_address,node_environment,
 node_token_hash,action,version,digest,status,role,role_config,lifecycle_binding,lifecycle_request_key,lifecycle_log_id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'queued',$12,$13,$14,nullif($15,''),$16)`,
		job.id, job.node.id, project, actor, job.node.name, job.address, job.node.environment, job.node.credential, action,
		job.spec.Version, job.spec.Digest, role, config, string(binding), key, job.logID); err != nil {
		return job, err
	}
	if err = audit(ctx, tx, project, actor, "node."+role+"."+action, job.id); err != nil {
		return job, err
	}
	return job, tx.Commit()
}

func (s *Server) readRoleLifecycle(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "admin"); !ok {
		return
	}
	job, err := s.roleLifecycleResult(r.Context(), r.PathValue("project"), r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		s.readSiteRoleLifecycle(w, r)
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	result := job.result()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, portalInput{"id": result.ID, "status": result.Status, "message": result.Message,
		"role": job.spec.Role, "action": job.action})
}

func (s *Server) roleLifecycleResult(ctx context.Context, project, id string) (roleLifecycleJob, error) {
	const read = `SELECT ` + lifecycleJobColumns + ` FROM relay_node_agent_installs q
 WHERE q.id=$1 AND q.project_id=$2 AND q.action IN ('start','stop')`
	db := s.agentControlDB()
	job, err := scanLifecycleJob(db.QueryRowContext(ctx, read, id, project))
	if err != nil || !job.pending() || (!job.pastDeadline && job.authorized) {
		return job, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return job, err
	}
	defer tx.Rollback()
	if err = lockReleaseProject(ctx, tx, project); err != nil {
		return job, err
	}
	job, err = scanLifecycleJob(tx.QueryRowContext(ctx, read, id, project))
	if err != nil {
		return job, err
	}
	if err = s.reconcileLifecycleJob(ctx, tx, &job); err != nil {
		return job, err
	}
	return job, tx.Commit()
}

func (s *Server) expireRoleLifecycle(ctx context.Context, tx *sql.Tx, project, node string) error {
	job, err := scanLifecycleJob(tx.QueryRowContext(ctx, `SELECT `+lifecycleJobColumns+` FROM relay_node_agent_installs q
 WHERE q.project_id=$1 AND q.node_id=$2 AND q.action IN ('start','stop') AND q.status IN ('queued','leased')
 AND (`+lifecyclePastDeadline+` OR NOT (`+validLifecycleTarget+`))`, project, node))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.reconcileLifecycleJob(ctx, tx, &job)
}

func (s *Server) reconcileLifecycleJob(ctx context.Context, tx *sql.Tx, job *roleLifecycleJob) error {
	if !job.pending() || !job.pastDeadline && job.authorized {
		return nil
	}
	if job.status == "leased" {
		return s.recordLifecycleResult(ctx, tx, job, "unknown", "领取许可变更或租约到期，执行结果未知", "", "")
	}
	if job.pastDeadline {
		return s.recordLifecycleResult(ctx, tx, job, "expired", "受管节点未在期限内领取", "", "")
	}
	return s.recordLifecycleResult(ctx, tx, job, "failed", "发起人权限或受管节点登记已变更", "", "")
}

func lifecycleLog(id, message string) string {
	return id + " " + message
}

func (s *Server) recordLifecycleResult(ctx context.Context, tx *sql.Tx, job *roleLifecycleJob, status, message, digest, receiptHash string) error {
	result := "fail"
	if status == "succeeded" {
		result = "success"
	}
	err := s.roleEnvironmentSQL(ctx, tx, job.project, func() error {
		if result == "success" {
			state := 0
			if job.action == "stop" {
				state = 1
			}
			res, err := tx.ExecContext(ctx, "UPDATE "+roleDirectoryTable(job.spec.Role)+
				" SET state=$3,last_updated_by=$4,last_updated_date=clock_timestamp() WHERE app_id=$1 AND id=$2"+
				" AND host_name=$5 AND host_ip=$6 AND coalesce(state::integer,$7)=$8",
				job.binding.Application, job.binding.Directory, state, job.actor, job.node.name, job.address, roleDirectoryNullState, job.binding.State)
			if err != nil {
				return err
			}
			count, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if count != 1 {
				return releaseConflict("角色目录已变更")
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE ap_operate_log_t SET operate_result=$2,operate_log=$3,
 last_updated_by=$7,last_updated_date=clock_timestamp()
 WHERE id=$1 AND app_id=$4 AND target_type=$5 AND target_id=$6 AND created_by=$7 AND operate_type=$8`,
			job.logID, result, lifecycleLog(job.id, message), job.binding.Application, job.spec.Role, job.binding.Directory, job.actor, job.action)
		if err != nil {
			return err
		}
		count, err := res.RowsAffected()
		if err != nil || count == 1 {
			return err
		}
		// The original log may have been archived before the pending job ended.
		return tx.QueryRowContext(ctx, `INSERT INTO ap_operate_log_t(app_id,target_type,target_id,host_name,host_ip,plugin_name,
 operate_type,operate_result,operate_log,created_by,created_date) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,clock_timestamp()) RETURNING id`,
			job.binding.Application, job.spec.Role, job.binding.Directory, job.node.name, job.address, "base_"+job.spec.Role,
			job.action, result, lifecycleLog(job.id, message), job.actor).Scan(&job.logID)
	})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE relay_node_agent_installs SET status=$2,finished_at=clock_timestamp(),
 observed_digest=nullif($3,''),lifecycle_receipt_hash=nullif($4,''),lifecycle_message=$5,lifecycle_log_id=$6 WHERE id=$1`,
		job.id, status, digest, receiptHash, message, job.logID)
	if err != nil {
		return err
	}
	if err = audit(ctx, tx, job.project, job.actor, "node."+job.spec.Role+"."+job.action+"."+status, job.id); err != nil {
		return err
	}
	job.status, job.message = status, message
	return nil
}
