package release

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/ops/collect"

	"hiops/internal/store"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/lib/pq"
)

type ReleaseAgentIdentity struct{ ID, Project string }

const releaseLeaseSeconds = 75

func (s *Service) ReleaseAgentTransaction(ctx context.Context, r *http.Request) (*sql.Tx, ReleaseAgentIdentity, error) {
	id, hash := httpx.AgentHeader(r)
	denied := &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "节点身份无效"}
	var a ReleaseAgentIdentity
	if id == "" {
		return nil, a, denied
	}
	a.ID = id
	var expected string
	err := s.DB.QueryRowContext(ctx, `SELECT environment_id,token_hash FROM node_agents WHERE id=$1 AND disabled_at IS NULL`, id).Scan(&a.Project, &expected)
	if errors.Is(err, sql.ErrNoRows) || err == nil && subtle.ConstantTimeCompare([]byte(expected), []byte(hash)) != 1 {
		return nil, a, denied
	}
	if err != nil {
		return nil, a, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, a, err
	}
	if err := store.LockReleaseProject(ctx, tx, a.Project); err != nil {
		tx.Rollback()
		return nil, a, err
	}
	err = tx.QueryRowContext(ctx, `SELECT token_hash FROM node_agents WHERE id=$1 AND environment_id=$2 AND disabled_at IS NULL FOR NO KEY UPDATE`, id, a.Project).Scan(&expected)
	if errors.Is(err, sql.ErrNoRows) || err == nil && subtle.ConstantTimeCompare([]byte(expected), []byte(hash)) != 1 {
		tx.Rollback()
		return nil, a, denied
	}
	if err != nil {
		tx.Rollback()
		return nil, a, err
	}
	return tx, a, nil
}

func TouchReleaseAgent(ctx context.Context, tx *sql.Tx, a ReleaseAgentIdentity) error {
	return store.RequireOne(tx.ExecContext(ctx, `UPDATE node_agents SET last_seen=clock_timestamp() WHERE id=$1 AND environment_id=$2`, a.ID, a.Project))
}

func RandomReleaseLease() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

// 没有排队或执行中的发布时跳过环境锁。其他情况由持锁的领取流程处理。
func (s *Service) idleReleasePoll(ctx context.Context, r *http.Request) (string, error) {
	id, hash := httpx.AgentHeader(r)
	if id == "" {
		return "", nil
	}
	var project, expected string
	var busy bool
	err := s.DB.QueryRowContext(ctx, `SELECT n.environment_id,n.token_hash, EXISTS(
  SELECT 1 FROM release_tasks t WHERE t.node_id=n.id AND t.status IN ('queued','running'))
FROM node_agents n WHERE n.id=$1 AND n.disabled_at IS NULL`, id).Scan(&project, &expected, &busy)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil || subtle.ConstantTimeCompare([]byte(expected), []byte(hash)) != 1 || busy {
		return "", err
	}
	// Recheck the same binding in the update in case it was rotated while idle.
	if ok, err := recordPoll(ctx, s.DB, r); err != nil || !ok {
		return "", err
	}
	return project, nil
}

func (s *Service) claimReleaseTask(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if project, err := s.idleReleasePoll(ctx, r); err != nil {
		httpx.AgentPollError(w, r, err)
		return
	} else if project != "" {
		s.writeClaim(w, r, project, nil)
		return
	}
	tx, agent, err := s.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.AgentPollError(w, r, err)
		return
	}
	defer tx.Rollback()
	if _, err := recordPoll(ctx, tx, r); err != nil {
		httpx.AgentPollError(w, r, err)
		return
	}
	work, err := s.TakeReleaseTask(ctx, tx, agent, r.Header.Get(httpx.CanonicalSoftwareInstallHeader) == "1")
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	s.writeClaim(w, r, agent.Project, work)
}

func (s *Service) writeClaim(w http.ResponseWriter, r *http.Request, project string, work *agentproto.ReleaseWork) {
	id, hash := httpx.AgentHeader(r)
	collect.Observe(project, id, hash, r)
	answer := agentproto.ClaimReply{Work: work}
	if work == nil {
		var err error
		answer.Pending, err = s.pendingAgentWork(r.Context(), project, id)
		if err != nil {
			httpx.AgentPollError(w, r, err)
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, answer)
}

// 列表只提示有待领工作。实际领取时会在事务里重新核对节点、登记和执行权限。
func (s *Service) pendingAgentWork(ctx context.Context, project, id string) ([]string, error) {
	if s.OpenEnvDB == nil {
		return nil, errors.New("节点作业环境未配置")
	}
	db, err := s.OpenEnvDB(ctx, project)
	if err != nil {
		return nil, err
	}
	var out pq.StringArray
	err = db.QueryRowContext(ctx, `SELECT array_remove(ARRAY[
 CASE WHEN EXISTS(SELECT 1 FROM node_service_operations WHERE node_id=$1 AND environment_id=$2 AND status='queued' AND installed_task_id IS NULL) THEN $3::text END,
 CASE WHEN EXISTS(SELECT 1 FROM node_service_operations WHERE node_id=$1 AND environment_id=$2 AND status='queued' AND installed_task_id IS NOT NULL) THEN $4::text END,
 CASE WHEN EXISTS(SELECT 1 FROM node_peer_probes WHERE source_node=$1 AND environment_id=$2 AND status='queued') THEN $5::text END,
 CASE WHEN EXISTS(SELECT 1 FROM ops_job_targets t JOIN ops_jobs j ON j.id=t.job
 WHERE t.node_id=$1 AND t.status='queued' AND j.deadline>statement_timestamp()) THEN $6::text END
 ],NULL)`, id, project, agentproto.PendingLifecycle, agentproto.PendingInstalledServices, agentproto.PendingPeerProbes, agentproto.PendingOperations).Scan(&out)
	return out, err
}

// heartbeatReleaseAgent marks the node online without claiming work (N-02). Like a poll, it
// keeps the node's queued releases waiting, because the node will take them once its current
// operation ends.
func (s *Service) heartbeatReleaseAgent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, agent, err := s.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.AgentPollError(w, r, err)
		return
	}
	defer tx.Rollback()
	if _, err := recordPoll(ctx, tx, r); err != nil {
		httpx.AgentPollError(w, r, err)
		return
	}
	softwareInstall := r.Header.Get(httpx.CanonicalSoftwareInstallHeader) == "1"
	if err := keepPollingNodeTasksQueued(ctx, tx, agent, softwareInstall); err != nil {
		httpx.AgentPollError(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.AgentPollError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// TakeReleaseTask leases eligible work inside the caller's transaction.
func (s *Service) TakeReleaseTask(ctx context.Context, tx *sql.Tx, agent ReleaseAgentIdentity, softwareInstall bool) (*agentproto.ReleaseWork, error) {
	if err := RecoverReleaseTasks(ctx, tx, agent.Project, agent.ID); err != nil {
		return nil, err
	}
	if err := keepPollingNodeTasksQueued(ctx, tx, agent, softwareInstall); err != nil {
		return nil, err
	}
	if s.NodeBusyCheck != nil {
		busy, err := s.NodeBusyCheck(ctx, tx, agent.ID)
		if err != nil || busy {
			return nil, err
		}
	}
	// R-12: the node takes the first task it can start now. A task waiting for
	// its retry time or for its release's install cap no longer holds back other
	// releases. Tasks of one application still go in queue order, and a node
	// still runs one release task at a time.
	var work agentproto.ReleaseWork
	var installedTask, expectedTask, previous, configVersion string
	var uncertain bool
	err := tx.QueryRowContext(ctx, `
SELECT r.id,t.id,t.attempt,r.application,r.artifact_id,r.artifact_filename,r.artifact_sha256,r.artifact_size,r.config_version_id,r.config_sha256,
r.cancel_requested,t.result_uncertain,
COALESCE(i.task_id,''),COALESCE(t.expected_task_id,''),COALESCE(i.release_id,''),
t.result_uncertain AND (r.cancel_requested OR t.expires_at<=clock_timestamp() OR t.attempt >= $3),r.package_format
FROM release_tasks t JOIN release_records r ON r.id=t.release_id
LEFT JOIN release_current_installations i ON i.node_id=t.node_id AND i.application=r.application AND i.environment_id=r.environment_id
WHERE t.node_id=$1 AND r.environment_id=$2 AND t.status='queued' AND t.available_at<=clock_timestamp()
AND ($4 OR r.package_format='')
AND (r.max_concurrent_installs<=0 OR r.cancel_requested OR
 (SELECT count(*) FROM release_tasks c WHERE c.release_id=r.id AND c.status='running') < r.max_concurrent_installs)
AND NOT EXISTS (SELECT 1 FROM release_tasks e JOIN release_records er ON er.id=e.release_id
 WHERE e.node_id=t.node_id AND er.environment_id=r.environment_id AND er.application=r.application
 AND e.status IN ('queued','running') AND e.queue_seq<t.queue_seq)
AND NOT EXISTS (SELECT 1 FROM release_tasks b JOIN release_records br ON br.id=b.release_id
 WHERE b.node_id=t.node_id AND br.environment_id=r.environment_id AND b.status='running')
ORDER BY t.queue_seq LIMIT 1`, agent.ID, agent.Project, maxReleaseAttempts, softwareInstall).
		Scan(&work.ReleaseID, &work.TaskID, &work.Attempt, &work.Application, &work.ArtifactID, &work.Filename, &work.SHA256, &work.Size,
			&configVersion, &work.ConfigSHA256, &work.Cancel, &uncertain, &installedTask, &expectedTask, &previous, &work.Reconcile, &work.PackageFormat)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	finish := func(status, message string) (*agentproto.ReleaseWork, error) {
		if err := store.RequireOne(tx.ExecContext(ctx, `UPDATE release_tasks SET status=$2,message=$3,updated_at=clock_timestamp() WHERE id=$1`, work.TaskID, status, message)); err != nil {
			return nil, err
		}
		if err := addReleaseEvent(ctx, tx, work.ReleaseID, work.TaskID, agent.ID, "task."+status, status, 0, message); err != nil {
			return nil, err
		}
		return nil, refreshRelease(ctx, tx, work.ReleaseID)
	}
	if work.Cancel || expectedTask != "" && expectedTask != installedTask {
		if !uncertain {
			if work.Cancel {
				return finish("cancelled", "尚未安装，已取消")
			}
			return finish("failed", "当前安装已改变，回滚已停止")
		}
		work.Reconcile = true
	}
	if !work.Reconcile {
		work.Config, _, err = readReleaseConfig(ctx, tx, agent.Project, work.Application, configVersion, work.ConfigSHA256, s.CredentialKey)
		if err != nil {
			if _, ok := httpx.AsFieldErrors(err); !ok {
				return nil, err
			}
			if !uncertain {
				return finish("failed", "配置修订不可用或摘要不一致，未执行安装")
			}
			// 可能已经切换成功。只核对节点上的结果，不能再次安装。
			work.Reconcile = true
		}
	}
	lease, err := RandomReleaseLease()
	if err != nil {
		return nil, err
	}
	work.LeaseToken, work.LeaseSeconds, work.InstallKey = lease, releaseLeaseSeconds, work.TaskID
	work.Attempt++
	err = store.RequireOne(tx.ExecContext(ctx, `
UPDATE release_tasks SET status='running',attempt=$2,progress=0,message='节点已领取',
lease_hash=$3,lease_until=clock_timestamp()+interval '75 seconds',attempt_deadline=clock_timestamp()+CASE WHEN $5 THEN interval '30 minutes' ELSE interval '8 minutes' END,
previous_release_id=CASE WHEN attempt=0 THEN NULLIF($4,'') ELSE previous_release_id END,updated_at=clock_timestamp()
WHERE id=$1`, work.TaskID, work.Attempt, store.TokenDigest(lease), previous, work.PackageFormat != ""))
	if err != nil {
		return nil, err
	}
	if err := addReleaseEvent(ctx, tx, work.ReleaseID, work.TaskID, agent.ID, "task.claimed", "running", 0, "节点已领取任务"); err != nil {
		return nil, err
	}
	if err := refreshRelease(ctx, tx, work.ReleaseID); err != nil {
		return nil, err
	}
	return &work, nil
}

// releaseQueueWait is how long a queued task may wait for a node that has stopped polling.
const releaseQueueWait = "45 minutes"

// releaseNodeGone is true for a task row whose node has not polled for releaseQueueWait. A queued
// task with an uncertain result waits for its node to report what it installed, and gives up only
// when that node has stopped coming (R-02).
const releaseNodeGone = "COALESCE(n.last_seen,'-infinity'::timestamptz)<=clock_timestamp()-interval '" + releaseQueueWait + "'"

// keepPollingNodeTasksQueued pushes back the expiry of the queued tasks of a node that is
// polling right now. Such a task is only waiting for its turn: behind an earlier task on the
// same node, behind the release's concurrent-install cap, or while the node is busy with other
// work. The expiry is meant for nodes that stop coming, so a large release with a small cap no
// longer fails its later nodes 45 minutes after it was created. Tasks the node cannot take at
// all (a software package for an agent without package support) keep their original expiry.
// The expiry is only moved once less than 30 minutes are left, so polls do not rewrite rows.
func keepPollingNodeTasksQueued(ctx context.Context, tx *sql.Tx, agent ReleaseAgentIdentity, softwareInstall bool) error {
	_, err := tx.ExecContext(ctx, `UPDATE release_tasks t SET expires_at=clock_timestamp()+interval '`+releaseQueueWait+`'
FROM release_records r
WHERE r.id=t.release_id AND t.node_id=$1 AND r.environment_id=$2 AND t.status='queued'
AND NOT r.cancel_requested AND (r.package_format='' OR $3)
AND t.expires_at<clock_timestamp()+interval '30 minutes'`, agent.ID, agent.Project, softwareInstall)
	return err
}

func releaseRequestID(w http.ResponseWriter, r *http.Request) string {
	src := w.Header()
	if src.Get(httpx.RequestIDHeader) == "" && r != nil {
		src = r.Header
	}
	return httpx.SetRequestID(w.Header(), src)
}

func (s *Service) downloadReleaseArtifact(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	task := r.PathValue("task")
	lease := r.Header.Get("X-Lease-Token")
	if len(lease) != 64 {
		httpx.RespondReleaseError(w, httpx.ReleaseConflict("租约无效"))
		return
	}
	tx, agent, err := s.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	var release, artifact, expected string
	var size int64
	var maxConcDownloads int
	err = tx.QueryRowContext(ctx, `
SELECT r.id,r.artifact_id,r.artifact_sha256,r.artifact_size,r.max_concurrent_downloads FROM release_tasks t JOIN release_records r ON r.id=t.release_id
WHERE t.id=$1 AND t.node_id=$2 AND r.environment_id=$3 AND t.status='running'
AND t.lease_hash=$4 AND t.lease_until>clock_timestamp() AND NOT r.cancel_requested`, task, agent.ID, agent.Project, store.TokenDigest(lease)).Scan(&release, &artifact, &expected, &size, &maxConcDownloads)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.RespondReleaseError(w, ReleaseConflictIfMissing(err, "任务不可领取或租约已失效"))
		return
	}
	// Enforce per-release concurrent download cap (问题 28b / P5-05).
	if !s.downloads.acquire(release, maxConcDownloads) {
		w.Header().Set("Retry-After", "1")
		httpx.Fail(w, http.StatusTooManyRequests, "当前发布并发下载节点数已达上限，请稍后重试")
		return
	}
	defer s.downloads.release(release, maxConcDownloads)
	var body []byte
	var storageKind, storageLocation string
	var storedSize int64
	var storedDigest string
	readTx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err == nil {
		defer readTx.Rollback()
		err = store.InEnvironment(ctx, readTx, agent.Project, func() error {
			return readTx.QueryRowContext(ctx, `SELECT storage_kind,storage_location,size_bytes,digest,body
 FROM software_artifacts WHERE id=$1 AND environment_id=$2`, artifact, agent.Project).
				Scan(&storageKind, &storageLocation, &storedSize, &storedDigest, &body)
		})
		if err == nil {
			err = readTx.Commit()
		}
	}
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			reqID := releaseRequestID(w, r)
			log.Printf("request failed id=%s: release artifact lookup (type=%T)", reqID, err)
		}
		httpx.Fail(w, http.StatusConflict, "制品内容与发布快照不一致")
		return
	}
	if storedSize != size || storedDigest == "" || storedDigest != strings.ToLower(expected) {
		httpx.Fail(w, http.StatusConflict, "制品内容与发布快照不一致")
		return
	}
	rc, err := openArtifact(storageKind, storageLocation, size, storedDigest, body)
	if err != nil {
		log.Printf("request failed id=%s: release artifact open (type=%T)", releaseRequestID(w, r), err)
		httpx.Fail(w, http.StatusConflict, "制品文件无法读取或内容与发布快照不一致")
		return
	}
	defer rc.Close()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/octet-stream")
	httpx.AllowLongTransfer(w)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "payload"}))
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	buf := make([]byte, 256<<10)
	_, _ = io.CopyBuffer(w, io.LimitReader(rc, size), buf)
}

func (s *Service) reportReleaseTask(w http.ResponseWriter, r *http.Request) {
	var report agentproto.ReleaseTaskReport
	if !httpx.Decode(w, r, &report) {
		return
	}
	report.Message = ConciseReleaseMessage(report.Message)
	report.Progress = min(max(report.Progress, 0), 100)
	if len(report.LeaseToken) != 64 ||
		(report.Status != "running" && report.Status != "succeeded" && report.Status != "failed" && report.Status != "cancelled") {
		httpx.Fail(w, http.StatusBadRequest, "回报格式无效")
		return
	}
	if _, err := hex.DecodeString(report.LeaseToken); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "租约格式无效")
		return
	}
	if report.Status == "succeeded" {
		report.Progress = 100
	}
	ctx := r.Context()
	tx, agent, err := s.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	answer, err := s.UpdateReleaseReport(ctx, tx, agent, r.PathValue("task"), report)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, answer)
}

// UpdateReleaseReport applies a node report and its inventory effects in one transaction.
func (s *Service) UpdateReleaseReport(ctx context.Context, tx *sql.Tx, agent ReleaseAgentIdentity, task string, report agentproto.ReleaseTaskReport) (agentproto.ReleaseReportReply, error) {
	var result agentproto.ReleaseReportReply
	var release, current, application, currentMessage, hostName, releaseActor string
	var attempt, progress int
	var queue int64
	var active, uncertain bool
	err := tx.QueryRowContext(ctx, `
SELECT r.id,r.application,t.status,t.attempt,t.progress,t.message,t.queue_seq,n.name,r.requested_by,
COALESCE(t.lease_until>clock_timestamp(),false),r.cancel_requested,t.result_uncertain
FROM release_tasks t JOIN release_records r ON r.id=t.release_id
JOIN node_agents n ON n.id=t.node_id AND n.environment_id=r.environment_id
WHERE t.id=$1 AND t.node_id=$2 AND r.environment_id=$3 AND t.lease_hash=$4`, task, agent.ID, agent.Project, store.TokenDigest(report.LeaseToken)).
		Scan(&release, &application, &current, &attempt, &progress, &currentMessage, &queue, &hostName, &releaseActor, &active, &result.CancelRequested, &uncertain)
	if err != nil {
		return result, ReleaseConflictIfMissing(err, "任务不可用或租约已失效")
	}
	// Progress never creates a receipt. Only a finished task can be a replay.
	var fingerprint string
	if report.Status != "running" {
		payload, err := json.Marshal(report)
		if err != nil {
			return result, err
		}
		fingerprint = store.SHA256Hex(payload)
	}
	if current != "running" {
		if fingerprint != "" {
			err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM release_receipts WHERE task_id=$1 AND attempt=$2 AND receipt_hash=$3)`, task, attempt, fingerprint).Scan(&result.Accepted)
			if err != nil || result.Accepted {
				return result, err
			}
		}
		return result, httpx.ReleaseConflict("任务已结束")
	}
	if !active {
		return result, httpx.ReleaseConflict("租约已过期")
	}
	if report.Progress < progress {
		report.Progress = progress
	}
	if err := TouchReleaseAgent(ctx, tx, agent); err != nil {
		return result, err
	}
	next := report.Status
	if next == "running" {
		if result.CancelRequested {
			report.Progress = progress
		}
		// An accepted activation check marks the outcome unknown until a terminal receipt.
		uncertain = uncertain || !result.CancelRequested && report.Progress >= 90
		err = tx.QueryRowContext(ctx, `UPDATE release_tasks SET progress=$2,message=$3,result_uncertain=$4,
lease_until=LEAST(attempt_deadline,clock_timestamp()+interval '75 seconds'),updated_at=clock_timestamp() WHERE id=$1
RETURNING GREATEST(0,FLOOR(EXTRACT(EPOCH FROM lease_until-clock_timestamp())))::integer`, task, report.Progress, report.Message, uncertain).Scan(&result.LeaseSeconds)
	} else {
		err = store.RequireOne(tx.ExecContext(ctx, `UPDATE release_tasks SET status=$2,progress=$3,message=$4,lease_until=NULL,
result_uncertain=false,updated_at=clock_timestamp() WHERE id=$1`, task, next, report.Progress, report.Message))
	}
	if err != nil {
		return result, err
	}
	if next == "succeeded" {
		// A later installation is authoritative. In every other case the
		// installation row must be present before accepting the report.
		var recorded bool
		err = tx.QueryRowContext(ctx, `WITH saved AS (
INSERT INTO release_installations(node_id,application,release_id,task_id,queue_seq) VALUES($1,$2,$3,$4,$5)
ON CONFLICT (node_id,application) DO UPDATE SET release_id=EXCLUDED.release_id,task_id=EXCLUDED.task_id,queue_seq=EXCLUDED.queue_seq
WHERE release_installations.queue_seq <= EXCLUDED.queue_seq RETURNING 1)
SELECT EXISTS(SELECT 1 FROM saved) OR EXISTS(SELECT 1 FROM release_installations WHERE node_id=$1 AND application=$2 AND queue_seq>$5)`, agent.ID, application, release, task, queue).Scan(&recorded)
		if err != nil {
			return result, err
		}
		if !recorded {
			return result, store.ErrWriteCount
		}
	}
	if next != "running" {
		if err := store.RequireOne(tx.ExecContext(ctx, `INSERT INTO release_receipts(task_id,attempt,receipt_hash) VALUES($1,$2,$3)`, task, attempt, fingerprint)); err != nil {
			return result, err
		}
		if next != "cancelled" && s.RecordInventoryChangeTx != nil {
			summary := "应用 " + application + " 安装未完成"
			if next == "succeeded" {
				summary = "应用 " + application + " 已安装"
			}
			if err := s.RecordInventoryChangeTx(ctx, tx, agent.Project, hostName, application, release, summary, releaseActor); err != nil {
				return result, err
			}
		}
	}
	if next != "running" || report.Progress > progress || report.Message != currentMessage && progress == 0 {
		if err := addReleaseEvent(ctx, tx, release, task, agent.ID, "task."+next, next, report.Progress, report.Message); err != nil {
			return result, err
		}
	}
	if err := refreshRelease(ctx, tx, release); err != nil {
		return result, err
	}
	result.Accepted = true
	return result, nil
}

func RecoverReleaseTasks(ctx context.Context, tx *sql.Tx, project, node string) error {
	rows, err := tx.QueryContext(ctx, `
SELECT t.id,t.release_id,t.node_id,t.status,t.attempt,t.progress,r.cancel_requested,t.result_uncertain,
	t.expires_at<=clock_timestamp()
FROM release_tasks t JOIN release_records r ON r.id=t.release_id JOIN node_agents n ON n.id=t.node_id
WHERE r.environment_id=$1 AND ($2='' OR t.node_id=$2) AND
	((t.status='running' AND t.lease_until<=clock_timestamp()) OR
	 (t.status='queued' AND t.expires_at<=clock_timestamp() AND (NOT t.result_uncertain OR `+releaseNodeGone+`)))
ORDER BY t.queue_seq LIMIT 200`, project, node)
	if err != nil {
		return err
	}
	defer rows.Close()
	type expiredTask struct {
		id, release, node, status  string
		attempt, progress          int
		cancel, uncertain, expired bool
	}
	var expired []expiredTask
	for rows.Next() {
		var t expiredTask
		if err := rows.Scan(&t.id, &t.release, &t.node, &t.status, &t.attempt, &t.progress, &t.cancel, &t.uncertain, &t.expired); err != nil {
			return err
		}
		expired = append(expired, t)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	affected := map[string]bool{}
	for _, t := range expired {
		state, message := "queued", "节点租约过期，等待重新领取"
		// A task whose result is uncertain goes back to the queue so that its node can report
		// what it actually installed. That wait is bounded: a queued uncertain task is only
		// selected here once its expiry passed and its node has not polled for releaseQueueWait
		// (releaseNodeGone), so it fails instead of keeping the release, its cancel, retry and
		// rollback blocked forever (R-02).
		reconcileWait := t.uncertain && !(t.status == "queued" && t.expired)
		switch {
		case reconcileWait:
			message = "待节点核对已安装版本"
		case t.cancel && !t.uncertain:
			state, message = "cancelled", "取消意图已生效"
		case t.expired || t.attempt >= maxReleaseAttempts:
			state, message = "failed", "节点等待或执行已超时"
			if t.uncertain {
				message = "节点回报超时，安装结果尚待核对"
			}
		}
		if err := store.RequireOne(tx.ExecContext(ctx, `UPDATE release_tasks SET status=$2,message=$3,lease_hash=NULL,lease_until=NULL,attempt_deadline=NULL,
available_at=clock_timestamp()+interval '3 seconds',updated_at=clock_timestamp() WHERE id=$1`, t.id, state, message)); err != nil {
			return err
		}
		if err := addReleaseEvent(ctx, tx, t.release, t.id, t.node, "task."+state, state, t.progress, message); err != nil {
			return err
		}
		affected[t.release] = true
	}
	for release := range affected {
		if err := refreshRelease(ctx, tx, release); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) SweepReleaseProject(ctx context.Context, project string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return err
	}
	if err := RecoverReleaseTasks(ctx, tx, project, ""); err != nil {
		return err
	}
	return tx.Commit()
}
