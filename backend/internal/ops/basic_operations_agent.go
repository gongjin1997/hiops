package ops

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/artifact"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/deploy/release"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/ops/collect"
	"hiops/internal/ops/scriptread"
	"hiops/internal/store"
)

func (s *Service) RegisterBasicAgent(m *http.ServeMux) {
	httpx.HandleAgentRoute(m, "POST", agentproto.OperationPrefix+"claim", s.claimBasicOperation)
	httpx.HandleAgentRoute(m, "GET", agentproto.OperationPrefix+"{target}/file", s.basicOperationFile)
	httpx.HandleAgentRoute(m, "PUT", agentproto.OperationPrefix+"{target}/file", s.basicOperationFile)
	httpx.HandleAgentRoute(m, "POST", agentproto.OperationPrefix+"{target}/heartbeat", s.heartbeatBasicOperation)
	httpx.HandleAgentRoute(m, "POST", agentproto.OperationPrefix+"{target}/result", s.reportBasicOperation)
	httpx.HandleAgentRoute(m, "GET", agentproto.ScriptRegistryPath, s.fetchSignedScriptRegistry)
	httpx.HandleAgentRoute(m, "GET", agentproto.ScriptRegistryFilePrefix+"{digest}", s.scriptRegistryFile)
	httpx.HandleAgentRoute(m, "POST", agentproto.ScriptRegistryKeyPath, s.claimSignedScriptRegistryKey)
	httpx.HandleAgentRoute(m, "POST", agentproto.ScriptRegistryAckPath, s.ackSignedScriptRegistry)
}

func (s *Service) claimSignedScriptRegistryKey(w http.ResponseWriter, r *http.Request) {
	tx, a, e := s.basicAgentTx(r)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	tx.Rollback()
	provision, err := ClaimNodeScriptSigningKey(r.Context(), s.DB, s.CredentialKey, a.project, a.id, a.hash)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, provision)
}

func (s *Service) fetchSignedScriptRegistry(w http.ResponseWriter, r *http.Request) {
	tx, a, e := s.basicAgentTx(r)
	if e != nil {
		httpx.AgentPollError(w, r, e)
		return
	}
	// Release FOR SHARE on nodes before EnsureNodeScriptSigningKey may acquire FOR UPDATE on nodes.
	tx.Rollback()
	keyState, err := EnsureNodeScriptSigningKey(r.Context(), s.DB, s.CredentialKey, a.project, a.id)
	if err != nil {
		httpx.AgentPollError(w, r, err)
		return
	}
	tx, a, e = s.basicAgentTx(r)
	if e != nil {
		httpx.AgentPollError(w, r, e)
		return
	}
	defer tx.Rollback()
	w.Header().Set(agentproto.ScriptKeyVersionHeader, strconv.Itoa(keyState.KeyVersion))
	if keyState.PendingDelivery {
		w.Header().Set(agentproto.ScriptKeyPendingHeader, "1")
	}
	bundle, err := BuildSignedScriptRegistryTx(r.Context(), tx, a.project, a.id, keyState.Key, keyState.KeyVersion)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	writeScriptRegistry(w, r, &bundle, keyState.PendingDelivery)
}

// writeScriptRegistry answers 304 when the node already holds this exact
// registry (N-04), so an unchanged registry is not re-sent, re-verified and
// rewritten every sync. A pending key delivery always gets the full bundle.
func writeScriptRegistry(w http.ResponseWriter, r *http.Request, bundle *agentproto.SignedScriptRegistry, keyPending bool) {
	tag := agentproto.ScriptRegistryETag(bundle)
	if tag != "" {
		w.Header().Set("ETag", tag)
		if !keyPending && r.Header.Get("If-None-Match") == tag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	httpx.WriteJSON(w, http.StatusOK, bundle)
}

func (s *Service) ackSignedScriptRegistry(w http.ResponseWriter, r *http.Request) {
	tx, a, e := s.basicAgentTx(r)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	defer tx.Rollback()
	var ack agentproto.ScriptRegistryAck
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&ack); err != nil {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "脚本同步回执格式无效"})
		return
	}
	if err := RecordNodeScriptSyncTx(r.Context(), tx, a.project, a.id, a.name, ack); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type basicNodeIdentity struct{ id, project, name, address, hash string }

func (s *Service) basicAgentTx(r *http.Request) (*sql.Tx, basicNodeIdentity, error) {
	id, hash := httpx.AgentHeader(r)
	a := basicNodeIdentity{id: id, hash: hash}
	denied := &httpx.ReleaseError{Status: 401, Message: "节点身份无效"}
	if id == "" {
		return nil, a, denied
	}
	ctx := r.Context()
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return nil, a, e
	}
	e = tx.QueryRowContext(ctx, `SELECT environment_id,name,coalesce(address,'') FROM node_agents WHERE id=$1 AND token_hash=$2 AND disabled_at IS NULL FOR SHARE`, id, hash).Scan(&a.project, &a.name, &a.address)
	if e != nil {
		tx.Rollback()
		if errors.Is(e, sql.ErrNoRows) {
			e = denied
		}
		return nil, a, e
	}
	return tx, a, nil
}

func (s *Service) claimBasicOperation(w http.ResponseWriter, r *http.Request) {
	tx, a, e := s.basicAgentTx(r)
	if e != nil {
		httpx.AgentPollError(w, r, e)
		return
	}
	defer tx.Rollback()
	ctx := r.Context()
	collectUser := collect.Observe(a.project, a.id, a.hash, r)
	var id, kind, job, digest string
	var size int64
	var encoded []byte
	var fingerprint string
	var deadline time.Time
	e = tx.QueryRowContext(ctx, `SELECT t.id,j.kind,t.job,j.parameters,coalesce(j.digest,''),coalesce(j.size_bytes,0),j.fingerprint,j.deadline
 FROM ops_job_targets t JOIN ops_jobs j ON j.environment_id=t.environment_id AND j.id=t.job
 WHERE t.environment_id=$1 AND t.node_id=$2 AND t.node_name=$3 AND t.address=$4 AND t.credential_hash=$5 AND t.status='queued' AND j.deadline>clock_timestamp()
 AND (NOT starts_with(j.fingerprint,$6) OR ($7::text<>'' AND j.parameters->>'user'=$7
 AND EXISTS(SELECT 1 FROM exec_targets k WHERE k.id=t.id AND k.status='running' AND k.external_ref=j.fingerprint)))
 ORDER BY j.deadline,t.id LIMIT 1 FOR UPDATE OF j SKIP LOCKED`, a.project, a.id, a.name, a.address, a.hash,
		collect.Prefix, collectUser).
		Scan(&id, &kind, &job, &encoded, &digest, &size, &fingerprint, &deadline)
	if errors.Is(e, sql.ErrNoRows) {
		httpx.WriteJSON(w, 200, map[string]any{"work": nil})
		return
	}
	if e != nil {
		httpx.AgentPollError(w, r, e)
		return
	}
	var work agentproto.OperationWork
	if e = json.Unmarshal(encoded, &work); e != nil {
		httpx.InternalError(w, e)
		return
	}
	finish := func(out agentproto.OperationResult) {
		err := completeBasicTarget(ctx, tx, basicClaim{env: a.project, id: id, job: job, kind: kind}, out)
		if err == nil {
			err = tx.Commit()
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		httpx.WriteJSON(w, 200, map[string]any{"work": nil})
	}
	var binding *agentproto.ScriptBinding
	user := work.User
	switch {
	case kind == agentproto.CheckKind:
		if work.ServiceCheck == nil || !work.ServiceCheck.Valid() {
			finish(agentproto.OperationResult{Message: "服务检查作业参数无效"})
			return
		}
		if work.ServiceCheck.CheckType == "script" {
			binding, user = &work.ServiceCheck.ScriptBinding, work.ServiceCheck.ScriptUser
		}
		work.ServiceCheck.Deadline = deadline.UTC()
		work = agentproto.OperationWork{Timeout: work.Timeout, User: work.User, ServiceCheck: work.ServiceCheck}
	case strings.HasPrefix(fingerprint, hostaction.Prefix):
		var allowed bool
		work, allowed = hostaction.Claim(ctx, tx, s.CredentialKey, a.project, a.id, a.name, id, job, fingerprint)
		if !allowed {
			finish(hostaction.Project(agentproto.OperationResult{}))
			return
		}
	case strings.HasPrefix(fingerprint, collect.Prefix):
		options, err := collect.ClaimOptions(r, tx, a.project, id)
		if err != nil {
			finish(agentproto.OperationResult{Message: "文件收集授权已失效"})
			return
		}
		work = agentproto.OperationWork{User: work.User, Path: work.Path, Timeout: 120, Collection: options}
		kind = agentproto.CollectionKind
	case kind == "runscript":
		binding = &work.ScriptBinding
	}
	// 主机内置动作在 Claim 中单独核对。普通命令与检查在排队期间可能被修改或撤销。
	if binding != nil {
		row, err := scriptread.ByID(ctx, tx, a.project, binding.ScriptID)
		if _, invalid := errors.AsType[httpx.Rejection](err); err != nil && !invalid && !errors.Is(err, sql.ErrNoRows) {
			httpx.AgentPollError(w, r, err)
			return
		}
		if err != nil || *binding != row.ScriptBinding || row.User != "" && user != row.User {
			finish(agentproto.OperationResult{Message: "排队期间脚本登记已变化，请核对后重新执行"})
			return
		}
	}
	work.ID, work.Kind, work.Environment, work.SHA256, work.Size = id, kind, a.project, digest, size
	work.Lease, e = release.RandomReleaseLease()
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	res, e := tx.ExecContext(ctx, "UPDATE ops_job_targets SET status='running',lease_hash=$3 WHERE environment_id=$1 AND id=$2 AND status='queued'", a.project, id, store.TokenDigest(work.Lease))
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	n, e := res.RowsAffected()
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if n == 0 {
		httpx.WriteJSON(w, 200, map[string]any{"work": nil})
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"work": work})
}

type basicClaim struct {
	fileID, fileScope                  string
	canceled                           bool
	env, id, job, kind, status, digest string
	size                               int64
	receipt                            []byte
	parameters                         json.RawMessage
	fingerprint                        string
}

func loadBasicClaim(r *http.Request, tx *sql.Tx, a basicNodeIdentity) (basicClaim, error) {
	c := basicClaim{env: a.project, id: r.PathValue("target")}
	lease := r.Header.Get("X-Lease-Token")
	if len(lease) != 64 {
		return c, &httpx.ReleaseError{Status: 403, Message: "作业领取凭据无效"}
	}
	var hash string
	var timely bool
	e := tx.QueryRowContext(r.Context(), `SELECT t.job,j.kind,t.status,coalesce(t.lease_hash,''),j.deadline>clock_timestamp(),coalesce(j.digest,''),coalesce(j.size_bytes,0),t.receipt,j.parameters,j.fingerprint,t.cancel_requested_at IS NOT NULL, coalesce(j.file_id,''),coalesce(j.file_scope,'')
 FROM ops_job_targets t JOIN ops_jobs j ON j.environment_id=t.environment_id AND j.id=t.job
 WHERE t.environment_id=$1 AND t.id=$2 AND t.node_id=$3 AND t.node_name=$4 AND t.address=$5 AND t.credential_hash=$6 FOR UPDATE OF j`, a.project, c.id, a.id, a.name, a.address, a.hash).Scan(&c.job, &c.kind, &c.status, &hash, &timely, &c.digest, &c.size, &c.receipt, &c.parameters, &c.fingerprint, &c.canceled, &c.fileID, &c.fileScope)
	if errors.Is(e, sql.ErrNoRows) {
		return c, &httpx.ReleaseError{Status: 404, Message: "该节点没有此作业"}
	}
	if e != nil {
		return c, e
	}
	if subtle.ConstantTimeCompare([]byte(hash), []byte(store.TokenDigest(lease))) != 1 {
		return c, &httpx.ReleaseError{Status: 403, Message: "作业领取凭据无效"}
	}
	if c.status != "success" && c.status != "fail" && c.status != "canceled" && (c.status != "running" || !timely) {
		return c, httpx.ReleaseConflict("本次执行已经超时或取消")
	}
	return c, nil
}

func (s *Service) basicOperationFile(w http.ResponseWriter, r *http.Request) {
	tx, a, e := s.basicAgentTx(r)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	defer tx.Rollback()
	c, e := loadBasicClaim(r, tx, a)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	if r.Method == "GET" {
		s.downloadJobFile(w, r, tx, c)
		return
	}
	if !strings.HasPrefix(c.fingerprint, collect.Prefix) {
		httpx.Fail(w, 409, "当前作业不接收文件")
		return
	}
	digest := r.Header.Get("X-Content-SHA256")
	if !basicDigest.MatchString(digest) {
		httpx.Fail(w, 400, "需要完整的文件摘要")
		return
	}
	if c.status != "running" {
		w = httpx.TransferResponse(w)
		replay, err := collect.PrepareReplay(r, tx, s.CredentialKey, a.project, c.id, digest)
		if err != nil || tx.Rollback() != nil || !replay.VerifyReplay(r.Context(), s.DB) {
			httpx.Fail(w, 409, "文件收集回执不可用")
			return
		}
		var prior agentproto.OperationResult
		if c.status == "success" && json.Unmarshal(c.receipt, &prior) == nil && prior.SHA256 == digest {
			httpx.WriteJSON(w, 200, prior)
			return
		}
		httpx.Fail(w, 409, "节点已提交其他回执")
		return
	}
	s.receiveStream(w, r, tx, a, c, digest)
}

// 下发与作业领取共用短事务。慢速下载期间节点可继续心跳，其他作业也能取得连接。
func (s *Service) downloadJobFile(w http.ResponseWriter, r *http.Request, tx *sql.Tx, c basicClaim) {
	ctx := r.Context()
	var work agentproto.OperationWork
	if c.kind != "sendfile" || c.status != "running" || c.canceled || json.Unmarshal(c.parameters, &work) != nil {
		httpx.Fail(w, 409, "此作业没有可领取的文件")
		return
	}
	if ref := work.StageArtifact; ref != nil {
		var matches bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM delivery_version_artifacts WHERE version_id=$1 AND artifact_id=$2 AND file_id=$3)`,
			ref.VersionID, ref.ArtifactID, c.fileID).Scan(&matches); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !matches || c.fileScope != "" || c.fileID == "" {
			httpx.Fail(w, 409, "制品与作业快照不一致")
			return
		}
	} else if c.fileID == "" || c.fileScope != c.env {
		httpx.Fail(w, 409, "作业缺少当前环境的分发文件")
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	file, err := artifact.Open(ctx, s.DB, s.CredentialKey, c.fileScope, c.fileID)
	if err != nil {
		artifact.RespondError(w, err)
		return
	}
	if file.Size != c.size || file.SHA256 != c.digest {
		httpx.Fail(w, 409, "制品与作业快照不一致")
		return
	}
	// Recheck cancellation between blocks, never holding the job lock or
	// a pooled connection while the node is reading a slow response.
	file.BeforeBlock = func(ctx context.Context) error {
		var id string
		return s.DB.QueryRowContext(ctx, `SELECT j.id FROM ops_jobs j JOIN ops_job_targets t ON t.environment_id=j.environment_id AND t.job=j.id
 WHERE j.environment_id=$1 AND j.id=$2 AND t.id=$3 AND j.status='running' AND t.status='running'
 AND j.file_id=$4 AND j.digest=$5 AND j.fingerprint=$6 AND t.cancel_requested_at IS NULL AND j.deadline>clock_timestamp()`,
			c.env, c.job, c.id, c.fileID, c.digest, c.fingerprint).Scan(&id)
	}
	file.Serve(w, r, "")
}

// heartbeatBasicOperation handles periodic 5s Agent heartbeats during long-running
// operation execution, returning {"status":"canceled"} as soon as cancel_requested_at
// is set or the target was canceled (B20).
func (s *Service) heartbeatBasicOperation(w http.ResponseWriter, r *http.Request) {
	tx, a, e := s.basicAgentTx(r)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	defer tx.Rollback()
	targetID := r.PathValue("target")
	lease := r.Header.Get("X-Lease-Token")
	if len(lease) != 64 {
		httpx.Fail(w, 403, "作业领取凭据无效")
		return
	}
	var status, hash, job string
	var streaming bool
	var cancelReq sql.NullTime
	e = tx.QueryRowContext(r.Context(), `SELECT t.status, coalesce(t.lease_hash,''), t.cancel_requested_at,t.job,
 j.kind='sendfile' AND coalesce(j.parameters->>'timeout','')='0'
 FROM ops_job_targets t JOIN ops_jobs j ON j.environment_id=t.environment_id AND j.id=t.job
 WHERE t.environment_id=$1 AND t.id=$2 AND t.node_id=$3 AND t.node_name=$4 AND t.address=$5 AND t.credential_hash=$6`, a.project,
		targetID, a.id, a.name, a.address, a.hash).Scan(&status, &hash, &cancelReq, &job, &streaming)
	if errors.Is(e, sql.ErrNoRows) {
		httpx.Fail(w, 404, "该节点没有此作业")
		return
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if subtle.ConstantTimeCompare([]byte(hash), []byte(store.TokenDigest(lease))) != 1 {
		httpx.Fail(w, 403, "作业领取凭据无效")
		return
	}
	effStatus := status
	if status == "running" && cancelReq.Valid {
		effStatus = "canceled"
	}
	reply := agentproto.OperationHeartbeatResponse{Status: effStatus}
	if r.Header.Get(agentproto.CollectionHeader) != "" {
		binding, err := collect.VerifyRead(r, tx, a.project, targetID)
		if err != nil || effStatus != "running" {
			httpx.Fail(w, http.StatusForbidden, "文件收集授权或节点绑定已失效")
			return
		}
		w.Header().Set(agentproto.CollectionHeader, agentproto.CollectionVersion)
		reply.CollectionBinding = binding
	} else if streaming && effStatus == "running" {
		// Only a still-valid, claimed transfer may extend its own lease.
		// Explicit timeouts, cancelled jobs and expired claims never renew.
		var id string
		e = tx.QueryRowContext(r.Context(), `UPDATE ops_jobs j SET deadline=clock_timestamp()+make_interval(secs=>$5)
 WHERE j.environment_id=$1 AND j.id=$2 AND j.status='running' AND j.deadline>clock_timestamp()
 AND EXISTS(SELECT 1 FROM ops_job_targets t WHERE t.environment_id=j.environment_id AND t.job=j.id
 AND t.id=$3 AND t.lease_hash=$4 AND t.status='running' AND t.cancel_requested_at IS NULL) RETURNING j.id`, a.project, job, targetID, hash, agentproto.TransferLeaseSeconds).Scan(&id)
		if errors.Is(e, sql.ErrNoRows) {
			httpx.Fail(w, 409, "传输已中止或租约已失效")
			return
		}
		if e != nil {
			httpx.InternalError(w, e)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, reply)
}

func (s *Service) reportBasicOperation(w http.ResponseWriter, r *http.Request) {
	tx, a, e := s.basicAgentTx(r)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	defer tx.Rollback()
	c, e := loadBasicClaim(r, tx, a)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	var report agentproto.OperationReport
	if !httpx.Decode(w, r, &report) {
		return
	}
	out, valid := report.Result(c.kind == "runscript")
	if !valid || len(out.Message) > 8192 || strings.ContainsRune(out.Message, '\x00') {
		httpx.Fail(w, 422, "回执内容无效")
		return
	}
	if c.kind == agentproto.CheckKind {
		var work agentproto.OperationWork
		if err := json.Unmarshal(c.parameters, &work); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !out.ServiceCheck.ValidFor(work.ServiceCheck, out.Success) || out.SHA256 != "" || out.FileUser != "" {
			httpx.Fail(w, 422, "回执与本次服务检查不符")
			return
		}
	} else if out.ServiceCheck != nil {
		httpx.Fail(w, 422, "本作业不接收服务检查回执")
		return
	}
	if strings.HasPrefix(c.fingerprint, hostaction.Prefix) {
		// First response and replays must have the same projection as storage.
		out = hostaction.Project(out)
	}
	if c.status != "running" {
		var prior agentproto.OperationResult
		if json.Unmarshal(c.receipt, &prior) != nil || !prior.Equal(PublicStackConfigResult(c.fingerprint, out)) {
			httpx.Fail(w, 409, "节点已提交其他回执")
			return
		}
		httpx.WriteJSON(w, 200, out)
		return
	}
	if out.Success && (c.kind == "pushfile" || c.kind == "sendfile" && (out.SHA256 == "" || out.SHA256 != c.digest)) {
		httpx.Fail(w, 422, "缺少已核验的文件回执")
		return
	}
	if strings.HasPrefix(c.fingerprint, collect.Prefix) {
		// Keep the node's own reason, such as a missing file or no read access
		// for its account; those texts name no local path. Replace anything else.
		message := "受管节点未返回已核验的文件"
		if agentproto.PublicCollectionFailure(out.Message) {
			message = out.Message
		}
		out = agentproto.OperationResult{Canceled: out.Canceled, Message: message}
	}
	published := PublicStackConfigResult(c.fingerprint, out)
	if e = completeBasicTarget(r.Context(), tx, c, published); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func completeBasicTarget(ctx context.Context, tx *sql.Tx, c basicClaim, out agentproto.OperationResult) error {
	raw, e := json.Marshal(out)
	if e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "UPDATE ops_job_targets SET status=$3,receipt=$4,finished_at=clock_timestamp() WHERE environment_id=$1 AND id=$2", c.env, c.id, out.Status(), string(raw)); e != nil {
		return e
	}
	return finishBasicJob(ctx, tx, c.env, c.job)
}

// The caller holds the job row lock. While any node is still working the job
// is already running. Only the last completion finishes the job.
func finishBasicJob(ctx context.Context, tx *sql.Tx, env, job string) error {
	_, err := tx.ExecContext(ctx, `WITH updated AS (
 UPDATE ops_jobs SET status=CASE WHEN (
   SELECT bool_and(status='success') FROM ops_job_targets WHERE environment_id=$1 AND job=$2
 ) THEN 'success' ELSE 'fail' END,finished_at=clock_timestamp()
 WHERE environment_id=$1 AND id=$2 AND status='running' AND NOT EXISTS (
   SELECT 1 FROM ops_job_targets WHERE environment_id=$1 AND job=$2 AND status IN ('queued','running')
 ) RETURNING id,status
)
UPDATE ops_job_logs l SET running_log=(l.running_log::jsonb||jsonb_build_array(jsonb_build_object(
 'taskType','end','time',to_char(clock_timestamp(),'YYYY-MM-DD HH24:MI:SS'),'message',u.status)))::text
FROM updated u WHERE l.environment_id=$1 AND l.job=u.id`, env, job)
	return err
}

func ExpireBasicJob(ctx context.Context, db *sql.DB, env string) (bool, error) {
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	var job string
	e = tx.QueryRowContext(ctx, `SELECT id FROM ops_jobs
 WHERE environment_id=$1 AND status='running' AND deadline<=statement_timestamp()
 ORDER BY deadline,id LIMIT 1 FOR UPDATE SKIP LOCKED`, env).Scan(&job)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	_, e = tx.ExecContext(ctx, `UPDATE ops_job_targets SET status='fail',finished_at=clock_timestamp(),
 receipt=jsonb_build_object('success',false,'message',CASE WHEN status='queued' AND lease_hash IS NULL
  THEN '等待领取超时，节点尚未执行。请检查节点是否在线或有任务正在运行'
  ELSE '执行超时，节点结果未确认。请先核对现场状态再决定是否重试' END)
 WHERE environment_id=$1 AND job=$2 AND status IN ('queued','running')`, env, job)
	if e != nil {
		return false, e
	}
	if e = finishBasicJob(ctx, tx, env, job); e != nil {
		return false, e
	}
	return true, tx.Commit()
}

// receiveStream releases the claim transaction before reading the body.
// The frozen locator remains durable even if the final receipt rolls back.
func (s *Service) receiveStream(w http.ResponseWriter, r *http.Request, tx *sql.Tx, a basicNodeIdentity, c basicClaim, digest string) {
	transfer, err := collect.PrepareStream(r, tx, s.CredentialKey, a.project, c.id, digest)
	if err != nil {
		httpx.Fail(w, 422, "收集授权或文件长度无效")
		return
	}
	if err = tx.Rollback(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.StreamBody(w, r)
	if err = transfer.Send(r.Context(), s.DB, r.Body); err != nil {
		if errors.Is(err, objectstore.ErrCapacity) {
			artifact.RespondError(w, err)
			return
		}
		if errors.Is(err, collect.ErrStreamStore) {
			httpx.Fail(w, 503, "文件暂未存入，请重试")
			return
		}
		httpx.Fail(w, 422, "文件流未通过核验")
		return
	}
	finish, node, err := s.basicAgentTx(r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer finish.Rollback()
	latest, err := loadBasicClaim(r, finish, node)
	if err != nil || node != a || latest.id != c.id || latest.job != c.job || latest.status != "running" || latest.fingerprint != c.fingerprint {
		httpx.Fail(w, 409, "收集任务或租约已变化")
		return
	}
	var out agentproto.OperationResult
	err = transfer.Finalize(r, finish, func(result agentproto.OperationResult) error {
		out = result
		return completeBasicTarget(r.Context(), finish, latest, result)
	})
	if errors.Is(err, collect.ErrDenied) {
		httpx.Fail(w, 409, "收集任务已取消或授权已失效")
		return
	}
	if err == nil {
		err = finish.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}
