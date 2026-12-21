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
	"hiops/internal/store"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
)

type ReleaseAgentIdentity struct{ ID, Project, Environment string }

type releaseWork struct {
	PackageFormat string `json:"packageFormat,omitempty"`
	ReleaseID     string `json:"releaseId"`
	TaskID        string `json:"taskId"`
	Attempt       int    `json:"attempt"`
	LeaseToken    string `json:"leaseToken"`
	LeaseSeconds  int    `json:"leaseSeconds"`
	Application   string `json:"application"`
	Environment   string `json:"environment"`
	ArtifactID    string `json:"artifactId"`
	Filename      string `json:"filename"`
	SHA256        string `json:"sha256"`
	Size          int64  `json:"size"`
	Config        string `json:"config"`
	ConfigSHA256  string `json:"configSha256"`
	InstallKey    string `json:"installKey"`
	Cancel        bool   `json:"cancelRequested"`
	Reconcile     bool   `json:"reconcileOnly"`
}

type releaseTaskReport struct {
	LeaseToken string `json:"leaseToken"`
	Status     string `json:"status"`
	Progress   int    `json:"progress"`
	Message    string `json:"message"`
}

type releaseAgentView struct {
	Accepted        bool `json:"accepted"`
	CancelRequested bool `json:"cancelRequested"`
	LeaseSeconds    int  `json:"leaseSeconds"`
}

const releaseLeaseSeconds = 75

func AgentHeader(r *http.Request) (string, string) {
	id := r.Header.Get("X-Node-ID")
	auth := strings.Fields(r.Header.Get("Authorization"))
	if !ValidReleaseText(id, 128) || len(auth) != 2 || !strings.EqualFold(auth[0], "Bearer") || len(auth[1]) > 1024 {
		return "", ""
	}
	return id, ReleaseHash([]byte(auth[1]))
}

func (s *Service) ReleaseAgentTransaction(ctx context.Context, r *http.Request) (*sql.Tx, ReleaseAgentIdentity, error) {
	id, hash := AgentHeader(r)
	denied := &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "节点身份无效"}
	var a ReleaseAgentIdentity
	if id == "" {
		return nil, a, denied
	}
	a.ID = id
	var expected string
	err := s.DB.QueryRowContext(ctx, `SELECT project_id,token_hash FROM node_agents WHERE id=$1 AND disabled_at IS NULL`, id).Scan(&a.Project, &expected)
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
	err = tx.QueryRowContext(ctx, `SELECT environment,token_hash FROM node_agents WHERE id=$1 AND project_id=$2 AND disabled_at IS NULL FOR NO KEY UPDATE`, id, a.Project).Scan(&a.Environment, &expected)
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
	_, err := tx.ExecContext(ctx, `UPDATE node_agents SET last_seen=clock_timestamp() WHERE id=$1 AND project_id=$2`, a.ID, a.Project)
	return err
}

func randomReleaseLease() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

// idleReleasePoll answers a poll from a node that has no queued or running release
// task without taking the environment lock (R-01): most polls find nothing, and with
// many nodes the lock made every poll wait for the others. It reports handled=false
// when the node has work, or when its identity is invalid, so the locked path decides.
func (s *Service) idleReleasePoll(ctx context.Context, r *http.Request) (bool, error) {
	id, hash := AgentHeader(r)
	if id == "" {
		return false, nil
	}
	var expected string
	var busy bool
	err := s.DB.QueryRowContext(ctx, `SELECT n.token_hash, EXISTS(
  SELECT 1 FROM release_tasks t WHERE t.node_id=n.id AND t.status IN ('queued','running'))
FROM node_agents n WHERE n.id=$1 AND n.disabled_at IS NULL`, id).Scan(&expected, &busy)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || subtle.ConstantTimeCompare([]byte(expected), []byte(hash)) != 1 || busy {
		return false, err
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE node_agents SET last_seen=clock_timestamp() WHERE id=$1 AND disabled_at IS NULL`, id); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) claimReleaseTask(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if idle, err := s.idleReleasePoll(ctx, r); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	} else if idle {
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, http.StatusOK, claimAnswer{Operations: true, Pending: s.pendingAgentWork(ctx, r)})
		return
	}
	tx, agent, err := s.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	if err := TouchReleaseAgent(ctx, tx, agent); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	work, err := s.takeReleaseTask(ctx, tx, agent, httpx.HeaderOrCompat(r.Header, httpx.CanonicalSoftwareInstallHeader, httpx.LegacySoftwareInstallHeader) == "1")
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	answer := claimAnswer{Work: work, Operations: work == nil}
	if work == nil {
		answer.Pending = s.pendingAgentWork(ctx, r)
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, answer)
}

type claimAnswer struct {
	Work       *releaseWork `json:"work"`
	Operations bool         `json:"operations,omitempty"`
	// Pending lists the other kinds of work queued for the node (N-03); nil
	// when it could not be read, so the agent polls every kind.
	Pending *[]string `json:"pending,omitempty"`
}

// pendingAgentWork reports which other claim paths have queued work for the
// polling node, in one statement instead of one request and transaction per
// path. Errors only mean the list is left out.
func (s *Service) pendingAgentWork(ctx context.Context, r *http.Request) *[]string {
	id, _ := AgentHeader(r)
	if id == "" {
		return nil
	}
	var lifecycle, installed, probes bool
	if err := s.DB.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM node_service_operations d WHERE d.node_id=$1 AND d.status='queued' AND d.installed_task_id IS NULL),
 EXISTS(SELECT 1 FROM node_service_operations d WHERE d.node_id=$1 AND d.status='queued' AND d.installed_task_id IS NOT NULL),
 EXISTS(SELECT 1 FROM node_peer_probes q WHERE q.source_node=$1 AND q.status='queued')`, id).Scan(&lifecycle, &installed, &probes); err != nil {
		return nil
	}
	out := []string{}
	if lifecycle {
		out = append(out, agentproto.PendingLifecycle)
	}
	if installed {
		out = append(out, agentproto.PendingInstalledServices)
	}
	if probes {
		out = append(out, agentproto.PendingPeerProbes)
	}
	return &out
}

// heartbeatReleaseAgent marks the node online without claiming work (N-02). Like a poll, it
// keeps the node's queued releases waiting, because the node will take them once its current
// operation ends.
func (s *Service) heartbeatReleaseAgent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, agent, err := s.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	if err := TouchReleaseAgent(ctx, tx, agent); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	softwareInstall := httpx.HeaderOrCompat(r.Header, httpx.CanonicalSoftwareInstallHeader, httpx.LegacySoftwareInstallHeader) == "1"
	if err := keepPollingNodeTasksQueued(ctx, tx, agent, softwareInstall); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) takeReleaseTask(ctx context.Context, tx *sql.Tx, agent ReleaseAgentIdentity, softwareInstall bool) (*releaseWork, error) {
	if err := recoverReleaseTasks(ctx, tx, agent.Project, agent.ID); err != nil {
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
	var work releaseWork
	var status, installedTask, expectedTask, previous string
	var available, uncertain bool
	var maxConcInstalls int
	var err error
	err = tx.QueryRowContext(ctx, `
SELECT r.id,t.id,t.attempt,r.application,r.environment,r.artifact_id,r.artifact_filename,r.artifact_sha256,r.artifact_size,r.config_content,r.config_sha256,
r.cancel_requested,t.status,t.available_at<=clock_timestamp(),t.result_uncertain,
COALESCE(i.task_id,''),COALESCE(t.expected_task_id,''),COALESCE(i.release_id,''),
t.result_uncertain AND (r.cancel_requested OR t.expires_at<=clock_timestamp() OR t.attempt >= $4),r.package_format,r.max_concurrent_installs
FROM release_tasks t JOIN release_records r ON r.id=t.release_id
LEFT JOIN release_installations i ON i.node_id=t.node_id AND i.application=r.application AND i.environment=r.environment
WHERE t.node_id=$1 AND r.project_id=$2 AND r.environment=$3 AND t.status IN ('queued','running')
ORDER BY t.queue_seq LIMIT 1`, agent.ID, agent.Project, agent.Environment, maxReleaseAttempts).
		Scan(&work.ReleaseID, &work.TaskID, &work.Attempt, &work.Application, &work.Environment, &work.ArtifactID, &work.Filename, &work.SHA256, &work.Size,
			&work.Config, &work.ConfigSHA256, &work.Cancel, &status, &available, &uncertain, &installedTask, &expectedTask, &previous, &work.Reconcile, &work.PackageFormat, &maxConcInstalls)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (status != "queued" || !available || work.PackageFormat != "" && !softwareInstall) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Enforce per-release concurrent install cap (问题 28b / P5-05).
	if maxConcInstalls > 0 && !work.Cancel {
		var runningNodes int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM release_tasks WHERE release_id=$1 AND status='running'`, work.ReleaseID).Scan(&runningNodes); err != nil {
			return nil, err
		}
		if runningNodes >= maxConcInstalls {
			return nil, nil
		}
	}
	if !uncertain && (work.Cancel || expectedTask != "" && expectedTask != installedTask) {
		status, message := "cancelled", "尚未安装，已取消"
		if !work.Cancel {
			status, message = "failed", "当前安装已改变，回滚已停止"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE release_tasks SET status=$2,message=$3,updated_at=clock_timestamp() WHERE id=$1`, work.TaskID, status, message); err != nil {
			return nil, err
		}
		if err := addReleaseEvent(ctx, tx, work.ReleaseID, work.TaskID, agent.ID, "task."+status, status, 0, message); err != nil {
			return nil, err
		}
		return nil, refreshRelease(ctx, tx, work.ReleaseID)
	}
	lease, err := randomReleaseLease()
	if err != nil {
		return nil, err
	}
	work.LeaseToken, work.LeaseSeconds, work.InstallKey = lease, releaseLeaseSeconds, work.TaskID
	work.Attempt++
	_, err = tx.ExecContext(ctx, `
UPDATE release_tasks SET status='running',attempt=$2,progress=0,message='节点已领取',
lease_hash=$3,lease_until=clock_timestamp()+interval '75 seconds',attempt_deadline=clock_timestamp()+CASE WHEN $5 THEN interval '30 minutes' ELSE interval '8 minutes' END,
previous_release_id=CASE WHEN attempt=0 THEN NULLIF($4,'') ELSE previous_release_id END,updated_at=clock_timestamp()
WHERE id=$1`, work.TaskID, work.Attempt, ReleaseHash([]byte(lease)), previous, work.PackageFormat != "")
	if err != nil {
		return nil, err
	}
	if err := addReleaseEvent(ctx, tx, work.ReleaseID, work.TaskID, agent.ID, "task.claimed", "running", 0, "节点已领取任务"); err != nil {
		return nil, err
	}
	return &work, refreshRelease(ctx, tx, work.ReleaseID)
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
WHERE r.id=t.release_id AND t.node_id=$1 AND r.project_id=$2 AND r.environment=$3 AND t.status='queued'
AND NOT r.cancel_requested AND (r.package_format='' OR $4)
AND t.expires_at<clock_timestamp()+interval '30 minutes'`, agent.ID, agent.Project, agent.Environment, softwareInstall)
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
WHERE t.id=$1 AND t.node_id=$2 AND r.project_id=$3 AND r.environment=$4 AND t.status='running'
AND t.lease_hash=$5 AND t.lease_until>clock_timestamp() AND NOT r.cancel_requested`, task, agent.ID, agent.Project, agent.Environment, ReleaseHash([]byte(lease))).Scan(&release, &artifact, &expected, &size, &maxConcDownloads)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.RespondReleaseError(w, releaseConflictIfMissing(err, "任务不可领取或租约已失效"))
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
		err = store.WithEnvironmentTablesIfScoped(ctx, readTx, agent.Project, func() error {
			return readTx.QueryRowContext(ctx, `SELECT coalesce(storage_kind,'inline'), coalesce(storage_location,''),
 CASE WHEN storage_kind='inline' AND body IS NOT NULL THEN octet_length(body) ELSE size_bytes END,
 lower(coalesce(digest,'')), CASE WHEN storage_kind='inline' THEN body ELSE NULL END
 FROM software_artifacts WHERE id=$1 AND project_id=$2 AND artifact_type IN ('release','kitting','repository','manual_upload')`, artifact, agent.Project).
				Scan(&storageKind, &storageLocation, &storedSize, &storedDigest, &body)
		})
		if err == nil {
			_ = readTx.Commit()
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
	if storedSize != size || (storedDigest != "" && storedDigest != strings.ToLower(expected)) {
		httpx.Fail(w, http.StatusConflict, "制品内容与发布快照不一致")
		return
	}
	if storageKind == "object_store" && storageLocation != "" {
		if s.OpenObjectStoreArtifact == nil {
			httpx.Fail(w, http.StatusConflict, "未配置对象存储流式下载通道")
			return
		}
		rc, oerr := s.OpenObjectStoreArtifact(ctx, agent.Project, storageLocation)
		if oerr != nil {
			reqID := releaseRequestID(w, r)
			log.Printf("request failed id=%s: release artifact object store stream (type=%T)", reqID, oerr)
			httpx.Fail(w, http.StatusConflict, "无法从对象存储读取制品流")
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
		return
	}
	if storageKind == "local" && storageLocation != "" {
		localPath := strings.TrimPrefix(storageLocation, "file://")
		f, oerr := os.Open(localPath)
		if oerr != nil {
			reqID := releaseRequestID(w, r)
			log.Printf("request failed id=%s: release artifact local file open (type=%T)", reqID, oerr)
			httpx.Fail(w, http.StatusConflict, "无法读取本地制品文件")
			return
		}
		defer f.Close()
		info, serr := f.Stat()
		if serr != nil || !info.Mode().IsRegular() || info.Size() != size {
			if serr != nil {
				reqID := releaseRequestID(w, r)
				log.Printf("request failed id=%s: release artifact local file stat (type=%T)", reqID, serr)
			}
			httpx.Fail(w, http.StatusConflict, "本地制品文件大小与发布快照不一致")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/octet-stream")
		httpx.AllowLongTransfer(w)
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "payload"}))
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.WriteHeader(http.StatusOK)
		buf := make([]byte, 256<<10)
		_, _ = io.CopyBuffer(w, io.LimitReader(f, size), buf)
		return
	}
	if int64(len(body)) != size || ReleaseHash(body) != expected {
		httpx.Fail(w, http.StatusConflict, "制品内容与发布快照不一致")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/octet-stream")
	httpx.AllowLongTransfer(w)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "payload"}))
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (s *Service) reportReleaseTask(w http.ResponseWriter, r *http.Request) {
	var report releaseTaskReport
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
	answer, err := updateReleaseReport(ctx, tx, agent, r.PathValue("task"), report)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, answer)
}

func updateReleaseReport(ctx context.Context, tx *sql.Tx, agent ReleaseAgentIdentity, task string, report releaseTaskReport) (releaseAgentView, error) {
	var result releaseAgentView
	var release, current, application, currentMessage string
	var attempt, progress int
	var queue int64
	var active, uncertain bool
	err := tx.QueryRowContext(ctx, `
SELECT r.id,r.application,t.status,t.attempt,t.progress,t.message,t.queue_seq,
COALESCE(t.lease_until>clock_timestamp(),false),r.cancel_requested,t.result_uncertain
FROM release_tasks t JOIN release_records r ON r.id=t.release_id
WHERE t.id=$1 AND t.node_id=$2 AND r.project_id=$3 AND r.environment=$4 AND t.lease_hash=$5`, task, agent.ID, agent.Project, agent.Environment, ReleaseHash([]byte(report.LeaseToken))).
		Scan(&release, &application, &current, &attempt, &progress, &currentMessage, &queue, &active, &result.CancelRequested, &uncertain)
	if err != nil {
		return result, releaseConflictIfMissing(err, "任务不可用或租约已失效")
	}
	payload, err := json.Marshal(report)
	if err != nil {
		return result, err
	}
	fingerprint := ReleaseHash(payload)
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM release_receipts WHERE task_id=$1 AND attempt=$2 AND receipt_hash=$3)`, task, attempt, fingerprint).Scan(&duplicate); err != nil {
		return result, err
	}
	if current != "running" {
		if duplicate && report.Status != "running" {
			result.Accepted = true
			return result, nil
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
		_, err = tx.ExecContext(ctx, `UPDATE release_tasks SET status=$2,progress=$3,message=$4,lease_until=NULL,
result_uncertain=false,updated_at=clock_timestamp() WHERE id=$1`, task, next, report.Progress, report.Message)
		if err == nil && next == "succeeded" {
			_, err = tx.ExecContext(ctx, `
INSERT INTO release_installations(node_id,application,environment,release_id,task_id,queue_seq) VALUES($1,$2,$3,$4,$5,$6)
ON CONFLICT (node_id,application,environment) DO UPDATE SET release_id=EXCLUDED.release_id,task_id=EXCLUDED.task_id,queue_seq=EXCLUDED.queue_seq
WHERE release_installations.queue_seq <= EXCLUDED.queue_seq`, agent.ID, application, agent.Environment, release, task, queue)
		}
	}
	if err != nil {
		return result, err
	}
	if next != "running" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO release_receipts(task_id,attempt,receipt_hash) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, task, attempt, fingerprint); err != nil {
			return result, err
		}
		// B09: Record external change event in the SAME transaction if this node is tracked in delivery_live_inventory.
		if next != "cancelled" {
			var hasInvTables bool
			if qerr := tx.QueryRowContext(ctx, `SELECT to_regclass('delivery_live_inventory') IS NOT NULL AND to_regclass('delivery_live_inventory_events') IS NOT NULL`).Scan(&hasInvTables); qerr != nil {
				return result, qerr
			}
			if hasInvTables {
				var hostName, releaseActor string
				if qerr := tx.QueryRowContext(ctx, `SELECT coalesce(name,'') FROM node_agents WHERE id=$1`, agent.ID).Scan(&hostName); qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
					return result, qerr
				}
				if qerr := tx.QueryRowContext(ctx, `SELECT coalesce(requested_by,'') FROM release_records WHERE id=$1`, release).Scan(&releaseActor); qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
					return result, qerr
				}
				if strings.TrimSpace(hostName) != "" {
					var tracked bool
					if qerr := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM delivery_live_inventory WHERE env_id=$1 AND target_key=$2)`, agent.Project, hostName).Scan(&tracked); qerr != nil {
						return result, qerr
					}
					if tracked {
						summary := "发布 " + application + " (" + next + ")"
						if _, ierr := tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory_events(id, env_id, target_key, source_kind, run_id, summary, actor, at)
VALUES($1,$2,$3,'release',$4,$5,$6,now())`, store.UID(), agent.Project, hostName, release, summary, releaseActor); ierr != nil {
							return result, ierr
						}
					}
				}
			}
		}
	}
	if next != "running" || report.Progress > progress || report.Message != currentMessage && progress == 0 {
		if err := addReleaseEvent(ctx, tx, release, task, agent.ID, "task."+next, next, report.Progress, report.Message); err != nil {
			return result, err
		}
	}
	result.Accepted = true
	return result, refreshRelease(ctx, tx, release)
}

func recoverReleaseTasks(ctx context.Context, tx *sql.Tx, project, node string) error {
	rows, err := tx.QueryContext(ctx, `
SELECT t.id,t.release_id,t.node_id,t.status,t.attempt,t.progress,r.cancel_requested,t.result_uncertain,
	t.expires_at<=clock_timestamp(),n.environment<>r.environment
FROM release_tasks t JOIN release_records r ON r.id=t.release_id JOIN node_agents n ON n.id=t.node_id
WHERE r.project_id=$1 AND ($2='' OR t.node_id=$2) AND
	((t.status='running' AND t.lease_until<=clock_timestamp()) OR
	 (t.status='queued' AND ((t.expires_at<=clock_timestamp() AND (NOT t.result_uncertain OR `+releaseNodeGone+`)) OR n.environment<>r.environment)))
ORDER BY t.queue_seq LIMIT 200`, project, node)
	if err != nil {
		return err
	}
	defer rows.Close()
	type expiredTask struct {
		id, release, node, status         string
		attempt, progress                 int
		cancel, uncertain, expired, moved bool
	}
	var expired []expiredTask
	for rows.Next() {
		var t expiredTask
		if err := rows.Scan(&t.id, &t.release, &t.node, &t.status, &t.attempt, &t.progress, &t.cancel, &t.uncertain, &t.expired, &t.moved); err != nil {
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
		reconcileWait := t.uncertain && !t.moved && !(t.status == "queued" && t.expired)
		switch {
		case reconcileWait:
			message = "待节点核对已安装版本"
		case t.cancel && !t.uncertain:
			state, message = "cancelled", "取消意图已生效"
		case t.expired || t.attempt >= maxReleaseAttempts || t.moved:
			state, message = "failed", "节点等待或执行已超时"
			if t.uncertain {
				message = "节点回报超时，安装结果尚待核对"
			} else if t.moved {
				message = "节点环境已变更"
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE release_tasks SET status=$2,message=$3,lease_hash=NULL,lease_until=NULL,attempt_deadline=NULL,
available_at=clock_timestamp()+interval '3 seconds',updated_at=clock_timestamp() WHERE id=$1`, t.id, state, message); err != nil {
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

func (s *Service) sweepReleases(ctx context.Context) error {
	rows, err := s.DB.QueryContext(ctx, `
SELECT DISTINCT r.project_id FROM release_tasks t JOIN release_records r ON r.id=t.release_id JOIN node_agents n ON n.id=t.node_id
WHERE (t.status='running' AND t.lease_until<=clock_timestamp()) OR
	(t.status='queued' AND ((t.expires_at<=clock_timestamp() AND (NOT t.result_uncertain OR `+releaseNodeGone+`)) OR n.environment<>r.environment))
ORDER BY r.project_id LIMIT 100`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var projects []string
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			return err
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var failures []error
	for _, project := range projects {
		if err := s.sweepReleaseProject(ctx, project); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (s *Service) sweepReleaseProject(ctx context.Context, project string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return err
	}
	if err := recoverReleaseTasks(ctx, tx, project, ""); err != nil {
		return err
	}
	return tx.Commit()
}
