package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"liveops/internal/legacyappmodel"
	"liveops/internal/nodeoperation"
)

const (
	iacBuiltinFingerprint = "iac-builtin-v1/"
	iacBuiltinTimeout     = 100
)

func isIACBuiltinFingerprint(fingerprint string) bool {
	return strings.HasPrefix(fingerprint, iacBuiltinFingerprint)
}

func (s *Server) observeIACBuiltin(r *http.Request, hosts []string, check string) (map[string]string, error) {
	env, app, actor := r.PathValue("project"), r.Header.Get("appid"), r.Header.Get("userid")
	if env != s.legacyProject() || app != s.legacyAppID() || actor == "" || !legacyappmodel.ValidIACBuiltin(check) {
		return nil, legacyappmodel.IACScriptRejection("节点检查申请范围或固定检查无效")
	}
	ctx, cancel := context.WithTimeout(r.Context(), iacBuiltinTimeout*time.Second)
	defer cancel()
	job, err := s.queueIACBuiltin(r.WithContext(ctx), env, app, actor, hosts, check)
	if err != nil {
		return nil, err
	}
	return s.awaitIACBuiltin(ctx, job, env, app, actor, hosts)
}

func (s *Server) queueIACBuiltin(r *http.Request, env, app, actor string, hosts []string, check string) (string, error) {
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	allowed, err := s.authorizeIACRoute(ctx, tx, actor, legacyappmodel.IACExecScriptPath)
	if err != nil || !allowed {
		if err == nil {
			err = legacyappmodel.IACScriptRejection("当前环境的原申请人没有节点检查部署权限")
		}
		return "", err
	}
	key := r.Header.Get("Idempotency-Key")
	if len(key) > 256 || strings.ContainsRune(key, 0) {
		return "", legacyappmodel.IACScriptRejection("节点检查幂等标识无效")
	}
	ordered := slices.Clone(hosts)
	slices.Sort(ordered)
	request := tokenDigest(strings.Join(append([]string{env, app, actor, check}, ordered...), "\x00"))
	prefix := iacBuiltinFingerprint + request + "/"
	if key != "" {
		key = tokenDigest(strings.Join([]string{iacBuiltinFingerprint, env, app, actor, key}, "\x00"))
		var prior, fingerprint string
		err := tx.QueryRowContext(ctx, `SELECT j.job,j.fingerprint FROM liveops_basic_jobs j JOIN ops_job_t o ON o.job_oid=j.job
 WHERE j.requester=$1 AND j.request_key=$2 AND j.kind='runscript' AND o.appid=$3`, actor, key, app).Scan(&prior, &fingerprint)
		if err == nil {
			if !strings.HasPrefix(fingerprint, prefix) {
				return "", legacyappmodel.IACScriptRejection("相同幂等标识对应不同节点检查")
			}
			return prior, tx.Commit()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	policy, err := nativeScriptPolicy(r, tx, env, &check)
	if err == nil {
		err = checkOperationRisk(r, tx, actor, env, riskRunScript, app)
	}
	if err != nil {
		var refused *releaseError
		if errors.As(err, &refused) {
			return "", legacyappmodel.IACScriptRejection(refused.message)
		}
		return "", err
	}
	nodes, err := readRegisteredIACNodes(ctx, tx, env, app, actor, hosts, true)
	if err != nil {
		return "", err
	}
	if len(nodes) != len(hosts) {
		return "", legacyappmodel.IACScriptRejection("部分目标未登记、未接通或不可用")
	}
	plan := legacyappmodel.IACAgentBatch{ID: uid(), Environment: env, App: app, Actor: actor, Hosts: hosts, Nodes: nodes, Timeout: iacBuiltinTimeout}
	work := nodeoperation.Work{Check: check, Timeout: iacBuiltinTimeout}
	if _, err = queueIACBasicJob(ctx, tx, plan, work, "runscript", "IaC 节点检查", "固定只读节点检查已登记", prefix+policy); err != nil {
		return "", err
	}
	if key != "" {
		if _, err := tx.ExecContext(ctx, "UPDATE liveops_basic_jobs SET request_key=$2 WHERE job=$1", plan.ID, key); err != nil {
			return "", err
		}
	}
	return plan.ID, tx.Commit()
}

func (s *Server) allowIACBuiltinClaim(r *http.Request, tx *sql.Tx, a basicNodeIdentity, job, fingerprint, kind string, work nodeoperation.Work) (bool, error) {
	if kind != "runscript" || !legacyappmodel.ValidIACBuiltin(work.Check) || work.Timeout != iacBuiltinTimeout ||
		work.User != "" || work.Group != "" || work.Path != "" || work.ScriptDigest != "" || work.ScriptType != "" ||
		work.OwnerPrimaryGroup || work.IACScript != nil || work.Parameters != nil {
		return false, nil
	}
	ctx := r.Context()
	var owner string
	var heartbeat bool
	err := tx.QueryRowContext(ctx, `SELECT j.requester,coalesce(n.last_seen>=clock_timestamp()-interval '2 minutes',false)
 FROM liveops_basic_jobs j JOIN ops_job_t o ON o.job_oid=j.job AND o.appid=$2
 JOIN nodes n ON n.id=$3 AND n.project_id=$4 AND n.disabled_at IS NULL
 WHERE j.job=$1 AND j.fingerprint=$5`, job, a.app, a.id, a.project, fingerprint).Scan(&owner, &heartbeat)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !heartbeat {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	scope := s
	if a.project != s.legacyProject() {
		scope = &Server{DB: s.DB, options: s.environmentOptions(a.project), legacyRoot: s.platformServer()}
	}
	allowed, err := scope.authorizeIACRoute(ctx, tx, owner, legacyappmodel.IACExecScriptPath)
	if err != nil || !allowed {
		return false, err
	}
	current, err := nativeScriptPolicy(r, tx, a.project, nil)
	if err != nil {
		var refused *releaseError
		if errors.As(err, &refused) {
			return false, nil
		}
		return false, err
	}
	_, recorded, found := strings.Cut(strings.TrimPrefix(fingerprint, iacBuiltinFingerprint), "/")
	return found && current == recorded, nil
}

func (s *Server) awaitIACBuiltin(ctx context.Context, job, env, app, actor string, hosts []string) (map[string]string, error) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		actual, err := s.readIACBuiltinResults(ctx, job, env, app, actor, hosts)
		if ctx.Err() != nil {
			return nil, legacyappmodel.IACScriptRejection("节点检查中断或未在时限内收到完整回执")
		}
		if err != nil || actual != nil {
			return actual, err
		}
		select {
		case <-ctx.Done():
			return nil, legacyappmodel.IACScriptRejection("节点检查中断或未在时限内收到完整回执")
		case <-ticker.C:
		}
	}
}

func (s *Server) readIACBuiltinResults(ctx context.Context, job, env, app, actor string, hosts []string) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT t.node_name,t.status,t.receipt,t.finished_at<=j.deadline,j.deadline<=clock_timestamp()
 FROM liveops_basic_targets t JOIN liveops_basic_jobs j ON j.job=t.job AND j.requester=$2 AND j.kind='runscript'
 JOIN ops_job_t o ON o.job_oid=j.job AND o.appid=$3
 JOIN nodes n ON n.id=t.node_id AND n.project_id=$4
 WHERE t.job=$1 AND starts_with(j.fingerprint,$5)`, job, actor, app, env, iacBuiltinFingerprint)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	actual := make(map[string]string, len(hosts))
	pending := false
	count := 0
	for rows.Next() {
		var host, state string
		var raw []byte
		var expired bool
		var timely sql.NullBool
		if err := rows.Scan(&host, &state, &raw, &timely, &expired); err != nil {
			return nil, err
		}
		count++
		if !slices.Contains(hosts, host) {
			return nil, legacyappmodel.IACScriptRejection("节点检查回执主机不符")
		}
		if (state == "queued" || state == "running") && !expired {
			pending = true
			continue
		}
		var out nodeoperation.Result
		if state != "success" || !timely.Valid || !timely.Bool || json.Unmarshal(raw, &out) != nil || !out.Success || strings.TrimSpace(out.Message) == "" ||
			out.SHA256 != "" || out.FileMode != "" || out.FileUser != "" || out.OwnerPrimaryGroup || out.IACScript != nil {
			return nil, legacyappmodel.IACScriptRejection("节点检查未收到目标主机有效回执")
		}
		actual[host] = out.Message
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if count != len(hosts) {
		return nil, legacyappmodel.IACScriptRejection("节点检查作业或主机与原申请不符")
	}
	if pending {
		return nil, nil
	}
	// Authorization may change during the synchronous wait. This check
	// is local and holds no transaction open while waiting for the hosts.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	allowed, err := s.authorizeIACRoute(ctx, tx, actor, legacyappmodel.IACExecScriptPath)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, legacyappmodel.IACScriptRejection("读取检查结果时环境授权已变更")
	}
	return actual, tx.Commit()
}
