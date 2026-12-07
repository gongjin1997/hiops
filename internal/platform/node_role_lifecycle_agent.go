package platform

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"reflect"

	"liveops/internal/nodeprovision"
	"liveops/internal/noderoleevidence"
)

func validateLifecycleSnapshot(job roleLifecycleJob, target roleLifecycleTarget) error {
	if target.node != job.node || target.row.address != job.address || target.spec != job.spec ||
		!reflect.DeepEqual(target.binding, job.binding) {
		return releaseConflict("角色目录、受管绑定或父拓扑已变更")
	}
	if target.row.config == nil {
		if len(job.config) != 0 {
			return releaseConflict("节点角色配置与领取内容不符")
		}
	} else {
		before, err := decodeRoleBinding(job.config)
		if err != nil || !nodeprovision.SameRoleConfig(before, *target.row.config) {
			return releaseConflict("节点角色配置与领取内容不符")
		}
	}
	return nil
}

func (s *Server) validateLifecycleWork(ctx context.Context, tx *sql.Tx, q roleLifecycleJob, committing bool) (roleLifecycleTarget, error) {
	var target roleLifecycleTarget
	var actor string
	err := tx.QueryRowContext(ctx, `SELECT m.user_id FROM memberships m JOIN users u ON u.id=m.user_id
 WHERE m.project_id=$1 AND m.user_id=$2 AND m.role='admin' AND `+activeLocalAccount+` FOR SHARE OF m,u`,
		q.project, q.actor).Scan(&actor)
	if errors.Is(err, sql.ErrNoRows) {
		return target, releaseConflict("角色作业发起人的权限已变更")
	}
	if err != nil {
		return target, err
	}
	target, err = s.readLifecycleTarget(ctx, tx, q.project, q.binding.Application, q.spec.Role, q.action, q.binding.Directory, committing)
	if err == nil {
		err = validateLifecycleSnapshot(q, target)
	}
	return target, err
}

func (s *Server) claimRoleLifecycle(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, role, lease, leaseHash string, replayable bool) (*nodeprovision.Work, error) {
	job, err := scanLifecycleJob(tx.QueryRowContext(ctx, `SELECT `+lifecycleJobColumns+` FROM relay_node_agent_installs q
 WHERE q.node_id=$1 AND q.project_id=$2 AND q.role=$3 AND q.action IN ('start','stop')
 AND q.status IN ('queued','leased') FOR UPDATE OF q`, agent.ID, agent.Project, role))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if job.pastDeadline || !job.authorized {
		return nil, s.reconcileLifecycleJob(ctx, tx, &job)
	}
	if job.status == "leased" && (!replayable || job.leaseHash != leaseHash) {
		return nil, nil
	}
	if job.status == "queued" {
		if err := expireNodeLifecycle(ctx, tx, agent.ID); err != nil {
			return nil, err
		}
		if err := recoverReleaseTasks(ctx, tx, agent.Project, agent.ID); err != nil {
			return nil, err
		}
		var busy bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_release_tasks
 WHERE node_id=$1 AND status IN ('queued','running') AND (status='running' OR result_uncertain))
 OR EXISTS(SELECT 1 FROM relay_node_lifecycle WHERE node_id=$1 AND status IN ('queued','leased'))
 OR EXISTS(SELECT 1 FROM relay_node_agent_installs WHERE node_id=$1 AND action IN ('start','stop')
  AND status='unknown' AND lease_until>=clock_timestamp())`, agent.ID).Scan(&busy)
		if err != nil || busy {
			return nil, err
		}
	}

	target, err := s.validateLifecycleWork(ctx, tx, job, false)
	stopNonce := job.stopNonce
	if err == nil && job.action == "stop" {
		boot, bootErr := latestLifecycleBoot(ctx, tx, job.project, job.node, role)
		err = bootErr
		if errors.Is(err, sql.ErrNoRows) || err == nil && (boot.digest != job.spec.Digest || stopNonce != "" && stopNonce != boot.nonce) {
			err = releaseConflict("缺少该已安装角色的当前进程启动证明")
		}
		stopNonce = boot.nonce
	}
	if err != nil {
		var denial *releaseError
		if !errors.As(err, &denial) {
			return nil, err
		}
		status := "failed"
		if job.status == "leased" {
			status = "unknown"
		}
		return nil, s.recordLifecycleResult(ctx, tx, &job, status, denial.message, "", "")
	}
	if job.status == "queued" {
		_, err = tx.ExecContext(ctx, `UPDATE relay_node_agent_installs SET status='leased',lease_hash=$2,
 claimed_at=clock_timestamp(),lease_until=clock_timestamp()+interval '75 seconds',lifecycle_stop_nonce=nullif($3,'')
 WHERE id=$1`, job.id, leaseHash, stopNonce)
		if err != nil {
			return nil, err
		}
	}
	return &nodeprovision.Work{ID: job.id, Lease: lease, Action: job.action, Config: target.row.config, Candidate: job.spec}, nil
}

func (s *Server) finishRoleLifecycle(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, id, role string, in nodeprovision.Result) (bool, error) {
	job, err := scanLifecycleJob(tx.QueryRowContext(ctx, `SELECT `+lifecycleJobColumns+` FROM relay_node_agent_installs q
 WHERE q.id=$1 AND q.node_id=$2 AND q.project_id=$3 AND q.action IN ('start','stop') FOR UPDATE OF q`, id, agent.ID, agent.Project))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	rejected := releaseConflict("角色作业、租约或进程回执不匹配")
	if role != job.spec.Role || !nodeprovision.ValidDigest(in.Lease) || job.leaseHash != releaseHash([]byte(in.Lease)) ||
		in.Status == "rolled_back" || in.Status != "succeeded" && (in.Digest != "" || in.Nonce != "") {
		return true, rejected
	}
	nonce := bootObservationKey(in.Nonce)
	receipt := releaseHash([]byte(in.Status + "\x00" + in.Digest + "\x00" + nonce))
	if !job.pending() {
		if job.authorized && job.status == in.Status && job.receiptHash == receipt {
			return true, tx.Commit()
		}
		return true, rejected
	}
	if job.status != "leased" {
		return true, rejected
	}
	if job.pastDeadline || !job.authorized {
		if err := s.reconcileLifecycleJob(ctx, tx, &job); err != nil {
			return true, err
		}
		if err := tx.Commit(); err != nil {
			return true, err
		}
		return true, rejected
	}
	target, err := s.validateLifecycleWork(ctx, tx, job, in.Status == "succeeded")
	if err != nil {
		var denial *releaseError
		if !errors.As(err, &denial) {
			return true, err
		}
		if err := s.recordLifecycleResult(ctx, tx, &job, "unknown", "执行后无法确认角色目录或权限："+denial.message, "", ""); err != nil {
			return true, err
		}
		if err := tx.Commit(); err != nil {
			return true, err
		}
		return true, rejected
	}

	// Recheck the deadline after directory locks, including the legacy child
	// catalog locks needed to confirm a successful parent stop.
	err = tx.QueryRowContext(ctx, "SELECT lease_until<clock_timestamp() FROM relay_node_agent_installs WHERE id=$1", job.id).Scan(&job.pastDeadline)
	if err != nil {
		return true, err
	}
	if job.pastDeadline {
		if err := s.reconcileLifecycleJob(ctx, tx, &job); err != nil {
			return true, err
		}
		if err := tx.Commit(); err != nil {
			return true, err
		}
		return true, rejected
	}

	message := "受管节点报告角色操作失败"
	switch in.Status {
	case "unknown":
		message = "受管节点无法确认角色操作结果"
	case "succeeded":
		proven, err := proveLifecycleResult(ctx, tx, job, target, in.Digest, nonce)
		if err != nil {
			return true, err
		}
		if !proven {
			return true, rejected
		}
		if err := updateLifecycleRuntime(ctx, tx, job); err != nil {
			return true, err
		}
		message = "启动成功，主机" + job.node.name
		if job.action == "stop" {
			message = "停止成功，主机" + job.node.name
		}
	}
	if err := s.recordLifecycleResult(ctx, tx, &job, in.Status, message, in.Digest, receipt); err != nil {
		return true, err
	}
	return true, tx.Commit()
}

func proveLifecycleResult(ctx context.Context, tx *sql.Tx, q roleLifecycleJob, target roleLifecycleTarget, digest, nonce string) (bool, error) {
	if digest != q.spec.Digest || nonce == "" || !q.claimed.Valid {
		return false, nil
	}
	boot, err := latestLifecycleBoot(ctx, tx, q.project, q.node, q.spec.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || boot.nonce != nonce || boot.digest != digest {
		return false, err
	}
	if q.action == "stop" {
		return q.stopNonce == nonce && !boot.at.After(q.claimed.Time), nil
	}
	if boot.at.Before(q.claimed.Time) || q.spec.Role == "agent" {
		return !boot.at.Before(q.claimed.Time), nil
	}
	parent := target.binding.Parents[0]
	var received bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_role_events e
 JOIN (`+noderoleevidence.CurrentRouter+`) p ON p.project_id=e.project_id AND p.app_id=$2
 AND p.node_id=e.parent_node AND p.directory_id=e.parent_directory AND p.endpoint=$8
 WHERE e.project_id=$1 AND e.child_node=$3 AND e.child_role=$4 AND e.child_nonce=$5
 AND e.parent_directory=$6 AND e.parent_node=$7 AND e.received_at>=p.boot_at AND e.received_at>=$9)`,
		q.project, q.binding.Application, q.node.id, q.spec.Role, nonce, parent.Config.Directory,
		parent.Node, target.row.config.ParentAddress, boot.at).Scan(&received)
	return received, err
}

func updateLifecycleRuntime(ctx context.Context, tx *sql.Tx, q roleLifecycleJob) error {
	if q.spec.Role == "agent" {
		if q.action == "start" {
			return nil
		}
		_, err := tx.ExecContext(ctx, "UPDATE nodes SET last_seen=NULL WHERE id=$1 AND project_id=$2", q.node.id, q.project)
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE relay_node_role_active
 SET stopped_at=CASE WHEN $6='stop' THEN clock_timestamp() END,
 observed_at=CASE WHEN $6='stop' THEN least(observed_at,clock_timestamp()-interval '3 minutes') ELSE clock_timestamp() END
 WHERE project_id=$1 AND node_id=$2 AND role=$3 AND app_id=$4 AND directory_id=$5`,
		q.project, q.node.id, q.spec.Role, q.binding.Application, q.binding.Directory, q.action)
	return err
}

func respondLifecycleClaim(w http.ResponseWriter, tx *sql.Tx, work *nodeprovision.Work) {
	if err := tx.Commit(); err != nil {
		respondReleaseError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, portalInput{"work": work})
}
