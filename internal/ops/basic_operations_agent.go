package ops

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/deploy/stack"
	execpkg "hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/ops/collect"
	"hiops/internal/release"
	"hiops/internal/software"
	"hiops/internal/store"
)

func (s *Service) RegisterBasicAgent(m *http.ServeMux) {
	s.handleAgentRoute(m, "POST", agentproto.OperationPrefix+"claim", s.claimBasicOperation)
	s.handleAgentRoute(m, "GET", agentproto.OperationPrefix+"{target}/file", s.basicOperationFile)
	s.handleAgentRoute(m, "PUT", agentproto.OperationPrefix+"{target}/file", s.basicOperationFile)
	s.handleAgentRoute(m, "POST", agentproto.OperationPrefix+"{target}/heartbeat", s.heartbeatBasicOperation)
	s.handleAgentRoute(m, "POST", agentproto.OperationPrefix+"{target}/result", s.reportBasicOperation)
	s.handleAgentRoute(m, "GET", agentproto.ScriptRegistryPath, s.fetchSignedScriptRegistry)
	s.handleAgentRoute(m, "POST", agentproto.ScriptRegistryKeyPath, s.claimSignedScriptRegistryKey)
	s.handleAgentRoute(m, "POST", agentproto.ScriptRegistryAckPath, s.ackSignedScriptRegistry)
}

func (s *Service) claimSignedScriptRegistryKey(w http.ResponseWriter, r *http.Request) {
	tx, a, e := s.BasicAgentTx(r)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	tx.Rollback()
	provision, err := ClaimNodeScriptSigningKey(r.Context(), s.controlDB(), s.CredentialKey, a.project, a.id, a.hash)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, provision)
}

func (s *Service) fetchSignedScriptRegistry(w http.ResponseWriter, r *http.Request) {
	tx, a, e := s.BasicAgentTx(r)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	// Release FOR SHARE on nodes before EnsureNodeScriptSigningKey may acquire FOR UPDATE on nodes.
	tx.Rollback()
	keyState, err := EnsureNodeScriptSigningKey(r.Context(), s.controlDB(), s.CredentialKey, a.project, a.id)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	tx, a, e = s.BasicAgentTx(r)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	defer tx.Rollback()
	w.Header().Set(agentproto.ScriptKeyVersionHeader, strconv.Itoa(keyState.KeyVersion))
	if keyState.PendingDelivery {
		w.Header().Set(agentproto.ScriptKeyPendingHeader, "1")
	}
	if !scriptRegistryColumnsExist(r.Context(), tx) {
		bundle := agentproto.SignedScriptRegistry{
			Version:        agentproto.ScriptRegistryVersion,
			NodeID:         a.id,
			ProjectID:      a.project,
			KeyVersion:     keyState.KeyVersion,
			Revision:       1,
			IssuedAt:       time.Now().UTC(),
			LegacyImported: keyState.LegacyImported,
			Scripts:        []agentproto.SignedScriptEntry{},
		}
		if err := agentproto.SignScriptRegistry(&bundle, keyState.Key); err != nil {
			httpx.InternalError(w, err)
			return
		}
		writeScriptRegistry(w, r, &bundle, keyState.PendingDelivery)
		return
	}
	bundle, err := BuildSignedScriptRegistryTx(r.Context(), tx, a.project, a.app, a.id, a.env, keyState.Key, keyState.KeyVersion, keyState.LegacyImported)
	if err != nil {
		httpx.InternalError(w, err)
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
	tx, a, e := s.BasicAgentTx(r)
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
	if scriptRegistryColumnsExist(r.Context(), tx) {
		if err := RecordNodeScriptSyncTx(r.Context(), tx, a.project, a.id, a.name, ack); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type basicNodeIdentity struct{ id, project, app, env, name, address, hash string }

func (s *Service) BasicAgentTx(r *http.Request) (*sql.Tx, basicNodeIdentity, error) {
	id, hash := release.AgentHeader(r)
	a := basicNodeIdentity{id: id, hash: hash}
	denied := &httpx.ReleaseError{Status: 401, Message: "节点身份无效"}
	if id == "" {
		return nil, a, denied
	}
	ctx := r.Context()
	e := s.DB.QueryRowContext(ctx, "SELECT project_id FROM node_agents WHERE id=$1 AND token_hash=$2 AND disabled_at IS NULL", id, hash).Scan(&a.project)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, a, denied
	}
	if e != nil {
		return nil, a, e
	}
	db := s.DB
	a.app = s.LegacyAppID()
	if s.OpenScopedEnv != nil {
		scopedDB, scopedApp, e := s.OpenScopedEnv(ctx, a.project)
		if e != nil {
			return nil, a, e
		}
		db = scopedDB
		a.app = scopedApp
	}
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return nil, a, e
	}
	e = tx.QueryRowContext(ctx, `SELECT environment,name,coalesce(address,'') FROM node_agents WHERE id=$1 AND project_id=$2 AND token_hash=$3 AND disabled_at IS NULL FOR SHARE`, id, a.project, hash).Scan(&a.env, &a.name, &a.address)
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
	tx, a, e := s.BasicAgentTx(r)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	defer tx.Rollback()
	ctx := r.Context()
	collectUser := collect.Observe(a.project, a.app, a.id, a.hash, r)
	var id, kind, job, task, digest string
	var size int64
	var encoded []byte
	var fingerprint string
	var deadline time.Time
	e = tx.QueryRowContext(ctx, `SELECT t.id,j.kind,t.job,t.task,j.parameters,coalesce(j.digest,''),coalesce(j.size_bytes,0),j.fingerprint,j.deadline
 FROM ops_basic_targets t JOIN ops_basic_jobs j ON j.job=t.job
 WHERE t.transport='agent' AND t.node_id=$1 AND t.environment=$2 AND t.node_name=$3 AND t.address=$4 AND t.credential_hash=$5 AND t.status='queued' AND j.deadline>clock_timestamp()
 AND (coalesce(j.parameters->>'ownerPrimaryGroup','false')<>'true' OR $6)
 AND (NOT jsonb_exists(j.parameters,'iacScript') OR $7)
 AND (NOT starts_with(j.fingerprint,$8) OR $9)
 AND ((NOT starts_with(j.fingerprint,$10) AND NOT starts_with(j.job,$11) AND NOT starts_with(j.fingerprint,$13)) OR $12)
 AND (NOT starts_with(j.fingerprint,$14) OR $15)
 AND (NOT starts_with(j.fingerprint,$16) OR ($17::text<>'' AND j.parameters->>'user'=$17
 AND (NOT jsonb_exists(j.parameters,'collection') OR $18)
 AND EXISTS(SELECT 1 FROM exec_targets k WHERE k.id=t.id AND k.status='running' AND k.external_ref=j.fingerprint)))
 AND NOT EXISTS(SELECT 1 FROM ops_basic_targets prev WHERE prev.job=t.job AND prev.ordinal<t.ordinal AND prev.status<>'success')
 ORDER BY j.deadline,t.ordinal,t.id LIMIT 1 FOR UPDATE OF j SKIP LOCKED`, a.id, a.env, a.name, a.address, a.hash,
		r.Header.Get(agentproto.FileReceiptHeader) == agentproto.FileReceiptVersion,
		r.Header.Get(agentproto.ScriptReceiptHeader) == agentproto.ScriptReceiptVersion,
		stackStatusFingerprint, r.Header.Get(agentproto.StackStatusHeader) == agentproto.StackStatusVersion,
		modelFileFingerprintPrefix, contract.ModelFileTransportPrefix,
		r.Header.Get(agentproto.ModelFileHeader) == agentproto.ModelFileVersion,
		stackConfigFileFingerprintPrefix,
		serviceCheckFingerprintPrefix, r.Header.Get(agentproto.ServiceCheckHeader) == agentproto.ServiceCheckVersion, collect.Prefix, collectUser, collect.SupportsOptions(r)).
		Scan(&id, &kind, &job, &task, &encoded, &digest, &size, &fingerprint, &deadline)
	if errors.Is(e, sql.ErrNoRows) {
		httpx.WriteJSON(w, 200, map[string]any{"work": nil})
		return
	}
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	var work agentproto.OperationWork
	if e = json.Unmarshal(encoded, &work); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if strings.HasPrefix(fingerprint, hostaction.Prefix) {
		var allowed bool
		work, allowed = hostaction.Claim(ctx, tx, s.CredentialKey, a.project, a.app, a.id, a.name, id, job, fingerprint)
		if !allowed {
			out := hostaction.Project(agentproto.OperationResult{})
			if err := completeBasicTarget(ctx, tx, basicClaim{id: id, job: job, task: task, kind: kind}, a.name, out); err != nil || tx.Commit() != nil {
				httpx.Fail(w, 503, "主机操作待核对")
				return
			}
			httpx.WriteJSON(w, 200, map[string]any{"work": nil})
			return
		}
	}
	if strings.HasPrefix(fingerprint, collect.Prefix) {
		options, err := collect.ClaimOptions(r, tx, a.project, a.app, id)
		if err != nil {
			err = completeBasicTarget(ctx, tx, basicClaim{id: id, job: job, task: task, kind: kind}, a.name, agentproto.OperationResult{Message: "文件收集授权已失效"})
			if err == nil {
				err = tx.Commit()
			}
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			httpx.WriteJSON(w, 200, map[string]any{"work": nil})
			return
		}
		if collect.WantsStream(r) {
			if err := collect.EnableStream(ctx, tx, a.project, id, job); err != nil {
				httpx.InternalError(w, err)
				return
			}
		}
		work = agentproto.OperationWork{User: work.User, Path: work.Path, Timeout: 120, Collection: options}
	}
	stackStatus := strings.HasPrefix(fingerprint, stackStatusFingerprint)
	serviceCheck := strings.HasPrefix(fingerprint, serviceCheckFingerprintPrefix)
	modelFile := IsModelFileTransport(job, fingerprint)
	if serviceCheck {
		refused := ""
		if work.ServiceCheck == nil || !work.ServiceCheck.Valid() {
			refused = "服务检查作业参数无效"
		} else if work.ServiceCheck.CheckType == "file" && r.Header.Get(agentproto.FileCheckHeader) != agentproto.FileCheckVersion {
			refused = "节点程序版本过旧，升级后才能核对文件"
		}
		if refused != "" {
			if err := completeBasicTarget(ctx, tx, basicClaim{id: id, job: job, task: task, kind: kind}, a.name,
				agentproto.OperationResult{Message: refused}); err != nil {
				httpx.InternalError(w, err)
				return
			}
			if err := tx.Commit(); err != nil {
				httpx.InternalError(w, err)
				return
			}
			httpx.WriteJSON(w, 200, map[string]any{"work": nil})
			return
		}
		work.ServiceCheck.Deadline = deadline.UTC()
		work = agentproto.OperationWork{Timeout: work.Timeout, User: work.User, ServiceCheck: work.ServiceCheck}
	} else if modelFile {
		order, allowed, busy, err := s.AllowModelFileHandoff(ctx, tx, a, job, fingerprint, kind, id, false)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if busy {
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"work": nil})
			return
		}
		if order.StackConfig != nil && (digest != order.SHA256 || size != order.StackConfig.Size) {
			allowed = false
		}
		if !allowed {
			if err = completeBasicTarget(ctx, tx, basicClaim{id: id, job: job, task: task, kind: kind}, a.name,
				agentproto.OperationResult{Message: "模型文件分发授权或登记已变更"}); err != nil {
				httpx.InternalError(w, err)
				return
			}
			if err = tx.Commit(); err != nil {
				httpx.InternalError(w, err)
				return
			}
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"work": nil})
			return
		}
		work = iacFileWork(order.IACFileHandoff)
		work.ModelFile = &agentproto.ModelFileWork{Deadline: deadline.UTC()}
	} else if work.IACScript != nil && strings.HasPrefix(job, contract.ModelScriptTransportPrefix) {
		names, err := loadModelScriptOutputs(ctx, tx, job)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		work.IACScript.Outputs = names
		work.IACScript.Deadline = deadline.UTC()
		// IaC script claims carry their digest in ScriptDigest and explicitly forbid
		// file-transfer SHA256/Size wire fields on the agent side.
		digest, size = "", 0
	} else if stackStatus {
		// Node and transport rows are already locked. A membership change
		// can own this environment while waiting on a node row.
		var ready bool
		if e = tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))", "hiops:release:project:"+a.project).Scan(&ready); e != nil {
			httpx.InternalError(w, e)
			return
		}
		if !ready {
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"work": nil})
			return
		}

		var permitted bool
		var err error
		message := "当前环境的堆栈状态检查授权或登记已变更"
		var locked bool
		locked, err = tryStackStatusWriteLock(ctx, tx)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !locked {
			httpx.WriteJSON(w, 200, map[string]any{"work": nil})
			return
		}
		permitted, err = s.AllowStackStatus(ctx, tx, a, job, fingerprint, work.StackStatus)
		if work.StackStatus != nil {
			work.StackStatus.Deadline = deadline.UTC()
			work = agentproto.OperationWork{Timeout: work.Timeout, StackStatus: work.StackStatus}
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !permitted {
			out := agentproto.OperationResult{Message: message}
			if stackStatus {
				if err = stack.PublishStackStatus(ctx, tx, a.app, job, agentproto.StackUnknown, false, false); err != nil {
					httpx.InternalError(w, err)
					return
				}
			}
			if err = completeBasicTarget(ctx, tx, basicClaim{id: id, job: job, task: task, kind: kind}, a.name, out); err != nil {
				httpx.InternalError(w, err)
				return
			}
			if err = tx.Commit(); err != nil {
				httpx.InternalError(w, err)
				return
			}
			httpx.WriteJSON(w, 200, map[string]any{"work": nil})
			return
		}
	}
	work.ID, work.Kind, work.Application, work.Environment, work.SHA256, work.Size = id, kind, a.app, a.env, digest, size
	if strings.HasPrefix(fingerprint, collect.Prefix) {
		work.Kind = agentproto.CollectionKind
		if work.Collection != nil {
			work.Kind = agentproto.ScopedCollectionKind
		}
	} else if stackStatus {
		work.Kind = "stackStatus"
	} else if serviceCheck {
		work.Kind = "check"
	}
	work.Lease, e = release.RandomReleaseLease()
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	res, e := tx.ExecContext(ctx, "UPDATE ops_basic_targets SET status='running',lease_hash=$2 WHERE id=$1 AND status='queued' AND transport='agent'", id, store.TokenDigest(work.Lease))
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
	if _, e = tx.ExecContext(ctx, "UPDATE ops_tasks SET status='running' WHERE id=$1", task); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"work": work})
}

type basicClaim struct {
	id, job, task, kind, status, digest, owner, pathname string
	size                                                 int64
	receipt                                              []byte
	parameters                                           json.RawMessage
	requiresOwner                                        bool
	fileUser, fileMode                                   string
	nativeScript                                         bool
	scriptDigest                                         string
	fingerprint                                          string
	deadline                                             time.Time
}

func LoadBasicClaim(r *http.Request, tx *sql.Tx, a basicNodeIdentity) (basicClaim, error) {
	c := basicClaim{id: r.PathValue("target")}
	lease := r.Header.Get("X-Lease-Token")
	if len(lease) != 64 {
		return c, &httpx.ReleaseError{Status: 403, Message: "作业领取凭据无效"}
	}
	var hash string
	var timely bool
	e := tx.QueryRowContext(r.Context(), `SELECT t.job,t.task,j.kind,t.status,coalesce(t.lease_hash,''),j.deadline>clock_timestamp(),coalesce(j.digest,''),coalesce(j.size_bytes,0),j.requester,coalesce(j.parameters->>'path',''),t.receipt,coalesce(j.parameters,'{}'::jsonb),coalesce(j.parameters->>'ownerPrimaryGroup','false')='true',coalesce(j.parameters->>'user',''),coalesce(j.parameters->>'mode','0'),jsonb_exists(j.parameters,'iacScript'),coalesce(j.parameters->>'scriptDigest',''),j.fingerprint,j.deadline
 FROM ops_basic_targets t JOIN ops_basic_jobs j ON j.job=t.job
 WHERE t.transport='agent' AND t.id=$1 AND t.node_id=$2 AND t.environment=$3 AND t.node_name=$4 AND t.address=$5 AND t.credential_hash=$6 FOR UPDATE OF j`, c.id, a.id, a.env, a.name, a.address, a.hash).Scan(&c.job, &c.task, &c.kind, &c.status, &hash, &timely, &c.digest, &c.size, &c.owner, &c.pathname, &c.receipt, &c.parameters, &c.requiresOwner, &c.fileUser, &c.fileMode, &c.nativeScript, &c.scriptDigest, &c.fingerprint, &c.deadline)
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
	tx, a, e := s.BasicAgentTx(r)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	defer tx.Rollback()
	c, e := LoadBasicClaim(r, tx, a)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	ctx := r.Context()
	if r.Method == "GET" {
		if c.kind != "sendfile" || c.status != "running" {
			httpx.Fail(w, 409, "此作业没有可领取的文件")
			return
		}
		if IsModelFileTransport(c.job, c.fingerprint) {
			s.SendModelFile(w, r, tx, a, c)
			return
		}
		if s.SendStageArtifact != nil && s.SendStageArtifact(w, r, tx, a, c) {
			return
		}
		if c.requiresOwner {
			httpx.Fail(w, 403, "文件分发授权或登记已变更")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(c.size, 10))
		w.Header().Set("Cache-Control", "no-store")
		for offset := int64(0); offset < c.size; offset += 1 << 20 {
			var chunk []byte
			if e = tx.QueryRowContext(ctx, "SELECT substring(payload FROM $2::integer FOR 1048576) FROM ops_basic_jobs WHERE job=$1", c.job, offset+1).Scan(&chunk); e != nil {
				return
			}
			if _, e = w.Write(chunk); e != nil {
				return
			}
		}
		return
	}
	if c.kind != "pushfile" {
		httpx.Fail(w, 409, "当前作业不接收文件")
		return
	}
	digest := r.Header.Get("X-Content-SHA256")
	if !basicDigest.MatchString(digest) {
		httpx.Fail(w, 400, "需要完整的文件摘要")
		return
	}
	if c.status != "running" {
		if strings.HasPrefix(c.fingerprint, collect.Prefix) && !collect.AllowReplay(r, tx, s.CredentialKey, a.project, a.app, c.id, digest) {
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
	if strings.HasPrefix(c.fingerprint, collect.Prefix) {
		if len(r.Header.Values(agentproto.CollectionStreamHeader)) > 0 {
			s.receiveStream(w, r, tx, a, c, digest)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, agentproto.CollectionMaxBytes)
		var out agentproto.OperationResult
		err := collect.Receive(r, tx, s.CredentialKey, a.project, a.app, c.id, digest, func(result agentproto.OperationResult) error {
			out = result
			return completeBasicTarget(ctx, tx, c, a.name, result)
		})
		if err != nil {
			httpx.Fail(w, 422, "授权已失效或文件未通过核验")
			return
		}
		if err = tx.Commit(); err != nil {
			httpx.InternalError(w, err)
			return
		}
		httpx.WriteJSON(w, 200, out)
		return
	}
	location := path.Join("/opt/hiops/files/jobs", c.job, c.id, path.Base(c.pathname))
	r.Body = http.MaxBytesReader(w, r.Body, (1<<30)-1)
	if e = software.SaveStream(ctx, tx, a.app, c.owner, location, r.Body, r.ContentLength); e != nil {
		httpx.Fail(w, 422, "文件接收不完整")
		return
	}
	var actual string
	e = tx.QueryRowContext(ctx, "SELECT encode(sha256,'hex') FROM software_transfer_files WHERE appid=$1 AND pathname=$2", a.app, location).Scan(&actual)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if actual != digest {
		httpx.Fail(w, 422, "文件摘要不符")
		return
	}
	out := agentproto.OperationResult{Success: true, Message: location, SHA256: digest}
	if e = completeBasicTarget(ctx, tx, c, a.name, out); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

// heartbeatBasicOperation handles periodic 5s Agent heartbeats during long-running
// operation execution, returning {"status":"canceled"} as soon as cancel_requested_at
// is set or the target was canceled (B20).
func (s *Service) heartbeatBasicOperation(w http.ResponseWriter, r *http.Request) {
	tx, a, e := s.BasicAgentTx(r)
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
	var status, hash string
	var cancelReq sql.NullTime
	e = tx.QueryRowContext(r.Context(), `SELECT t.status, coalesce(t.lease_hash,''), t.cancel_requested_at
 FROM ops_basic_targets t
 WHERE t.transport='agent' AND t.id=$1 AND t.node_id=$2 AND t.environment=$3 AND t.node_name=$4 AND t.address=$5 AND t.credential_hash=$6`,
		targetID, a.id, a.env, a.name, a.address, a.hash).Scan(&status, &hash, &cancelReq)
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
		binding, stream, err := collect.VerifyRead(r, tx, a.project, a.app, a.env, targetID)
		if err != nil || effStatus != "running" {
			httpx.Fail(w, http.StatusForbidden, "文件收集授权或节点绑定已失效")
			return
		}
		if stream {
			w.Header().Set(agentproto.CollectionStreamHeader, agentproto.CollectionStreamVersion)
		}
		reply.CollectionBinding = binding
	}
	httpx.WriteJSON(w, http.StatusOK, reply)
}

func (s *Service) reportBasicOperation(w http.ResponseWriter, r *http.Request) {
	tx, a, e := s.BasicAgentTx(r)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	defer tx.Rollback()
	c, e := LoadBasicClaim(r, tx, a)
	if e != nil {
		httpx.RespondReleaseError(w, e)
		return
	}
	var out agentproto.OperationResult
	var statusMeta agentproto.StackStatusWork
	statusWork, e := readStackStatusWork(r.Context(), tx, c.job, &statusMeta)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if statusWork {
		if !readStackStatusReceipt(w, r, &out) {
			return
		}
	} else if IsModelFileTransport(c.job, c.fingerprint) {
		if !readModelFileReceipt(w, r, &out) {
			return
		}
	} else if c.nativeScript {
		if !execpkg.ReadIACScriptReceipt(w, r, &out) {
			return
		}
	} else if !httpx.Decode(w, r, &out) {
		return
	}
	if len(out.Message) > 8192 || strings.ContainsRune(out.Message, '\x00') {
		httpx.Fail(w, 422, "回执内容无效")
		return
	}
	if statusWork {
		if !out.StackStatus.ValidFor(&statusMeta, out.Success) || out.Message != "" || out.IACScript != nil || out.ExitCode != nil ||
			out.SHA256 != "" || out.FileMode != "" || out.FileUser != "" || out.OwnerPrimaryGroup {
			httpx.Fail(w, 422, "回执与本次堆栈检查不符")
			return
		}
		if c.status == "running" {
			ready, err := tryStackStatusWriteLock(r.Context(), tx)
			if err != nil || !ready {
				httpx.Fail(w, 503, "堆栈状态检查待核对")
				return
			}
			e = tx.QueryRowContext(r.Context(), "SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))", "hiops:release:project:"+a.project).Scan(&ready)
			if e != nil || !ready {
				httpx.Fail(w, 503, "堆栈状态检查待核对")
				return
			}
			var fp string
			e = tx.QueryRowContext(r.Context(), "SELECT fingerprint FROM ops_basic_jobs WHERE job=$1", c.job).Scan(&fp)
			if e != nil {
				httpx.InternalError(w, e)
				return
			}
			permitted, err := s.AllowStackStatus(r.Context(), tx, a, c.job, fp, &statusMeta)
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			var expired bool
			if err := tx.QueryRowContext(r.Context(), "SELECT deadline<=clock_timestamp() FROM ops_basic_jobs WHERE job=$1", c.job).Scan(&expired); err != nil {
				httpx.InternalError(w, err)
				return
			}
			if !permitted || expired {
				out.Success, out.StackStatus.State = false, agentproto.StackUnknown
			}
			if err := stack.PublishStackStatus(r.Context(), tx, a.app, c.job, out.StackStatus.State, expired, permitted); err != nil {
				httpx.InternalError(w, err)
				return
			}
		}
	} else if out.StackStatus != nil {
		httpx.Fail(w, 422, "本作业不接收堆栈状态检查回执")
		return
	}
	serviceCheck := strings.HasPrefix(c.fingerprint, serviceCheckFingerprintPrefix)
	if serviceCheck {
		checkMeta, err := readServiceCheckWork(r.Context(), tx, c.job)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !out.ServiceCheck.ValidFor(&checkMeta, out.Success) || out.StackStatus != nil || out.IACScript != nil || out.ExitCode != nil ||
			out.SHA256 != "" || out.FileMode != "" || out.FileUser != "" || out.OwnerPrimaryGroup {
			httpx.Fail(w, 422, "回执与本次服务检查不符")
			return
		}
	} else if out.ServiceCheck != nil {
		httpx.Fail(w, 422, "本作业不接收服务检查回执")
		return
	}
	if strings.HasPrefix(c.fingerprint, hostaction.Prefix) {
		if out.Success && out.Canceled {
			httpx.Fail(w, 422, "主机操作状态冲突")
			return
		}
		// First response and replays must have the same projection as storage.
		out = hostaction.Project(out)
	}
	if c.status != "running" {
		var prior agentproto.OperationResult
		if json.Unmarshal(c.receipt, &prior) != nil || !prior.Equal(publicStackConfigResult(c.fingerprint, out)) {
			httpx.Fail(w, 409, "节点已提交其他回执")
			return
		}
		httpx.WriteJSON(w, 200, out)
		return
	}
	var completedFile contract.ModelFileOrder
	if IsModelFileTransport(c.job, c.fingerprint) {
		order, allowed, busy, err := s.AllowModelFileHandoff(r.Context(), tx, a, c.job, c.fingerprint, c.kind, c.id, true)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if busy {
			httpx.Fail(w, http.StatusServiceUnavailable, "模型文件回执暂缓")
			return
		}
		if !allowed || !time.Now().Before(c.deadline) || order.StackConfig != nil && !modelFileClaimMatches(c, order) {
			httpx.Fail(w, http.StatusForbidden, "模型文件回执权限、归属或有效期已变更")
			return
		}
		if out.Success && (!modelFileDownloadStarted(c.receipt) ||
			contract.MatchIACFileReceipt(out, order.Target, order.User, order.SHA256, fmt.Sprintf("%04o", order.Mode)) == nil) {
			httpx.Fail(w, http.StatusUnprocessableEntity, "模型文件回执未确认登记内容或合法下载")
			return
		}
		completedFile = order
	}
	if c.nativeScript {
		names, err := loadModelScriptOutputs(r.Context(), tx, c.job)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				httpx.Fail(w, 409, "节点脚本任务与环境不符")
			} else {
				httpx.InternalError(w, err)
			}
			return
		}
		if !out.IACScript.ValidFor(c.scriptDigest, c.fileUser, names, out.Success) || out.ExitCode != nil || out.SHA256 != "" || out.FileMode != "" || out.FileUser != "" || out.OwnerPrimaryGroup {
			httpx.Fail(w, 422, "脚本回执与该节点的摘要、账号、输出或退出状态不符")
			return
		}
	} else if out.IACScript != nil {
		httpx.Fail(w, 422, "本作业不接收 IaC 脚本回执")
		return
	}
	if out.ExitCode != nil {
		code := *out.ExitCode
		if c.kind != "runscript" || out.Canceled || code < 0 || code > 255 || (out.Success && code != 0) || (!out.Success && code == 0) {
			httpx.Fail(w, 422, "脚本退出码与执行状态不符")
			return
		}
	}
	if out.Success && (c.kind == "pushfile" || c.kind == "sendfile" && (out.SHA256 == "" || out.SHA256 != c.digest)) {
		httpx.Fail(w, 422, "缺少已核验的文件回执")
		return
	}
	if c.requiresOwner && out.Success {
		mode, err := strconv.ParseUint(c.fileMode, 10, 32)
		if err != nil || out.Message != c.pathname || !out.OwnerPrimaryGroup || out.FileUser != c.fileUser || out.FileMode != fmt.Sprintf("%04o", mode) {
			httpx.Fail(w, 422, "文件落地的路径、属主或权限回执不符")
			return
		}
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
	published := publicStackConfigResult(c.fingerprint, out)
	if e = completeBasicTarget(r.Context(), tx, c, a.name, published); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if completedFile.StackConfig != nil {
		key := s.ModelFileCredentialKey(a.project)
		if e := stack.PublishStackConfigReceipt(r.Context(), tx, completedFile, a.name, c.id, published, key); e != nil {
			httpx.InternalError(w, e)
			return
		}
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func completeBasicTarget(ctx context.Context, tx *sql.Tx, c basicClaim, host string, out agentproto.OperationResult) error {
	return completeBasicTargetFrom(ctx, tx, c, host, out, "Go Agent")
}

func completeBasicTargetFrom(ctx context.Context, tx *sql.Tx, c basicClaim, host string, out agentproto.OperationResult, source string) error {
	state := "fail"
	if out.Success {
		state = "success"
	} else if out.Canceled {
		state = "canceled"
	}
	raw, e := json.Marshal(out)
	if e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "UPDATE ops_basic_targets SET status=$2,receipt=$3,finished_at=clock_timestamp() WHERE id=$1", c.id, state, string(raw)); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO ops_task_logs(task_oid,source,type,status,server_name,executed_result,created_date)
 VALUES($1,CASE WHEN $2='pushfile' AND $3='success' THEN $5::jsonb->>'message' ELSE $6::text END,$2,$3,$4,
 jsonb_build_array($5::jsonb||jsonb_build_object('time',to_char(clock_timestamp(),'YYYY-MM-DD HH24:MI:SS'),'logtype',$3::text))::text,clock_timestamp())`, c.task, c.kind, state, host, string(raw), source); e != nil {
		return e
	}
	if !out.Success {
		if _, e = tx.ExecContext(ctx, `UPDATE ops_basic_targets SET status='canceled' WHERE job=$1 AND status='queued' AND ordinal>(SELECT ordinal FROM ops_basic_targets WHERE id=$2)`, c.job, c.id); e != nil {
			return e
		}
	}
	return RefreshBasicJob(ctx, tx, c.job)
}

func RefreshBasicJob(ctx context.Context, tx *sql.Tx, job string) error {
	// A failed predecessor or an expired whole job can finish Salt targets
	// before their own worker is scheduled. Fence stale claims in that same transaction.
	_, e := tx.ExecContext(ctx, `UPDATE node_basic_salt_targets p SET phase='finished',claim_id=NULL,claim_until=NULL
 FROM ops_basic_targets t WHERE t.job=$1 AND t.id=p.target AND t.status IN ('success','fail','canceled') AND p.phase<>'finished'`, job)
	if e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, `UPDATE node_basic_salt_ops p SET phase='finished',claim_id=NULL,claim_until=NULL
 FROM ops_basic_targets t WHERE t.job=$1 AND t.id=p.target AND t.status IN ('success','fail','canceled') AND p.phase<>'finished'`, job)
	if e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, `UPDATE ops_tasks o SET status=g.status FROM
 (SELECT task,CASE WHEN bool_or(status='running') THEN 'running' WHEN bool_or(status='queued') THEN 'new' WHEN bool_and(status='success') THEN 'success' ELSE 'fail' END status
 FROM ops_basic_targets WHERE job=$1 GROUP BY task) g WHERE g.task=o.id`, job)
	if e != nil {
		return e
	}
	var status string
	e = tx.QueryRowContext(ctx, `SELECT CASE WHEN bool_or(status IN ('running','queued')) THEN 'running' WHEN bool_and(status='success') THEN 'success' ELSE 'fail' END FROM ops_basic_targets WHERE job=$1`, job).Scan(&status)
	if e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "UPDATE ops_jobs SET status=$2,last_updated_date=clock_timestamp() WHERE job_oid=$1", job, status); e != nil {
		return e
	}
	if status != "running" {
		if _, e = tx.ExecContext(ctx, "UPDATE ops_tasks SET status=$2 WHERE job_oid=$1 AND task_type='end'", job, status); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `UPDATE ops_job_logs SET running_log=(running_log::jsonb||jsonb_build_array(jsonb_build_object('taskType','end','time',to_char(clock_timestamp(),'YYYY-MM-DD HH24:MI:SS'),'message',$2::text)))::text WHERE job_oid=$1`, job, status); e != nil {
			return e
		}
		_, e = tx.ExecContext(ctx, "UPDATE ops_basic_jobs SET payload=NULL WHERE job=$1", job)
	}
	return e
}

func (s *Service) ExpireBasicJob(ctx context.Context) (bool, error) {
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	var job, fingerprint, app string
	e = tx.QueryRowContext(ctx, `SELECT j.job,j.fingerprint,o.appid FROM ops_basic_jobs j JOIN ops_jobs o ON o.job_oid=j.job
 WHERE j.deadline<=clock_timestamp() AND EXISTS
 (SELECT 1 FROM ops_basic_targets t WHERE t.job=j.job AND t.status IN ('queued','running')) ORDER BY j.deadline LIMIT 1 FOR UPDATE OF j SKIP LOCKED`).Scan(&job, &fingerprint, &app)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	if strings.HasPrefix(fingerprint, stackStatusFingerprint) {
		ok, err := tryStackStatusWriteLock(ctx, tx)
		if err != nil || !ok {
			return false, err
		}
		if err := stack.PublishStackStatus(ctx, tx, app, job, agentproto.StackUnknown, true, false); err != nil {
			return false, err
		}
	}
	_, e = tx.ExecContext(ctx, `WITH expired AS (UPDATE ops_basic_targets SET status='fail',finished_at=clock_timestamp(),receipt='{"success":false,"message":"作业超时，节点结果未确认"}' WHERE job=$1 AND status IN ('queued','running') RETURNING task,node_name,receipt)
 INSERT INTO ops_task_logs(task_oid,type,source,status,server_name,executed_result,created_date) SELECT task,'timeout','Go','fail',node_name,jsonb_build_array(receipt||jsonb_build_object('logtype','fail','time',to_char(clock_timestamp(),'YYYY-MM-DD HH24:MI:SS')))::text,clock_timestamp() FROM expired`, job)
	if e != nil {
		return false, e
	}
	if e = RefreshBasicJob(ctx, tx, job); e != nil {
		return false, e
	}
	return true, tx.Commit()
}

// receiveStream releases the claim transaction before reading the body.
// The frozen locator remains durable even if the final receipt rolls back.
func (s *Service) receiveStream(w http.ResponseWriter, r *http.Request, tx *sql.Tx, a basicNodeIdentity, c basicClaim, digest string) {
	transfer, err := collect.PrepareStream(r, tx, s.CredentialKey, a.project, a.app, c.id, digest)
	if err != nil {
		httpx.Fail(w, 422, "收集流未协商或文件大小不受支持")
		return
	}
	if err = tx.Rollback(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, agentproto.CollectionStreamMaxBytes)
	if err = transfer.Send(r.Context(), r.Body); err != nil {
		if errors.Is(err, collect.ErrStreamStore) {
			httpx.Fail(w, 503, "文件暂未存入，请重试")
			return
		}
		httpx.Fail(w, 422, "文件流未通过核验")
		return
	}
	finish, node, err := s.BasicAgentTx(r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer finish.Rollback()
	latest, err := LoadBasicClaim(r, finish, node)
	if err != nil || node != a || latest.id != c.id || latest.job != c.job || latest.status != "running" || latest.fingerprint != c.fingerprint {
		httpx.Fail(w, 409, "收集任务或租约已变化")
		return
	}
	var out agentproto.OperationResult
	err = transfer.Finalize(r, finish, func(result agentproto.OperationResult) error {
		out = result
		return completeBasicTarget(r.Context(), finish, latest, node.name, result)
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
