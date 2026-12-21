package saltjob

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hiops/internal/node/salt"
	"net/http"
	"slices"
	"strings"

	"github.com/lib/pq"
	auditpkg "hiops/internal/audit"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/release"
	"hiops/internal/store"
)

func OriginalSaltType(kind string) bool {
	return kind == "" || strings.EqualFold(kind, "salt") || strings.EqualFold(kind, "saltstack")
}

func (s *Service) RegisteredSalt() *salt.SaltBackend {
	if s.SaltState == nil {
		return salt.NewSaltBackend(s.LegacyProject(), s.CredentialKey)
	}
	s.SaltState.Once.Do(func() {
		s.SaltState.Backend = salt.NewSaltBackend(s.LegacyProject(), s.CredentialKey)
	})
	return s.SaltState.Backend
}

// Get the control namespace before entering the environment's business schema.
// SaltTargets uses it to exclude hosts now owned by a native Agent.
func (s *Service) WithSaltFileTables(ctx context.Context, tx *sql.Tx, action func(string) error) error {
	var control string
	if err := tx.QueryRowContext(ctx, `SELECT n.nspname FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE c.oid='node_agents'::pg_catalog.regclass`).Scan(&control); err != nil {
		return err
	}
	return s.RoleEnvironmentSQL(ctx, tx, s.LegacyProject(), func() error { return action(control) })
}

type registeredSaltFile struct {
	salt.SaltTarget
	digest, rule string
}

func (s *Service) RegisteredSaltFile(ctx context.Context, tx *sql.Tx, control, selector, source, destination string) (registeredSaltFile, error) {
	var out registeredSaltFile
	items, err := salt.SaltTargets(ctx, tx, control, s.LegacyProject(), s.LegacyAppID(), selector)
	if err != nil {
		return out, err
	}
	if len(items) != 1 {
		return out, &httpx.ReleaseError{Status: 403, Message: "主机没有当前应用的有效 Salt 归属"}
	}
	out.SaltTarget = items[0]
	err = tx.QueryRowContext(ctx, `SELECT rule_version::text,sha256 FROM node_salt_file_rules
 WHERE app_id=$1 AND asset_id=$2 AND source=$3 AND destination=$4 AND grant_id=$5 AND master_revision=$6 FOR SHARE`, s.LegacyAppID(), out.AssetID, source, destination, out.Grant, out.Master.Revision).Scan(&out.rule, &out.digest)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !salt.ValidSaltFileRule(source, destination, out.digest) {
		return out, &httpx.ReleaseError{Status: 403, Message: "当前主机未批准这组 Salt 文件、目标和摘要"}
	}
	return out, err
}

func (a originalAgentAPI) CanUseSaltFileRules(r *http.Request, scope saltScope) bool {
	ctx := r.Context()
	tx, err := a.OriginalAgentTx(r)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	ok, err := a.server.AuthorizeIACRoute(ctx, tx, r.Header.Get("userid"), originalSaltAPI)
	if err != nil || !ok {
		return false
	}
	grants := make([]string, 0, len(scope.External))
	for grant := range scope.External {
		grants = append(grants, grant)
	}
	err = a.server.RoleEnvironmentSQL(ctx, tx, a.server.LegacyProject(), func() error {
		return tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_salt_file_rules r
 JOIN node_salt_minion_bindings b ON (r.app_id,r.asset_id,r.grant_id)=(b.app_id,b.asset_id,b.grant_id)
 JOIN node_salt_masters m ON (m.id,m.revision)=(b.master_id,r.master_revision)
 WHERE r.app_id=$1 AND r.grant_id=ANY($2::uuid[]))`, a.server.LegacyAppID(), pq.Array(grants)).Scan(&ok)
	})
	return err == nil && ok
}

func (a originalAgentAPI) SaltFileAction(w http.ResponseWriter, r *http.Request, scope saltScope, in saltActionInput) {
	if len(in.TargetIPs) != 0 {
		OriginalAgentResult(w, 422, nil, "文件作业只使用已登记主机")
		return
	}
	var out httpx.PortalInput
	var err error
	if in.Function == "jobs.lookup_jid" {
		out, err = a.LookupSaltFile(r, scope, in)
	} else {
		out, err = a.SubmitSaltFile(r, scope, in)
	}
	if err != nil {
		OriginalAgentFailure(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, 200, out)
}

func (a originalAgentAPI) saltFileTx(r *http.Request) (*sql.Tx, error) {
	tx, err := a.OriginalAgentTx(r)
	if err != nil {
		return nil, err
	}
	allowed, err := a.server.AuthorizeIACRoute(r.Context(), tx, r.Header.Get("userid"), originalSaltAPI)
	if err == nil && !allowed {
		err = &httpx.ReleaseError{Status: 403, Message: "当前账号没有此环境应用的文件分发权限"}
	}
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (a originalAgentAPI) SubmitSaltFile(r *http.Request, scope saltScope, in saltActionInput) (httpx.PortalInput, error) {
	names, err := OriginalSaltTargets(in.Targets)
	if err != nil {
		return nil, err
	}
	makeDirs := len(in.Args) == 3 && in.Args[2] == "makedirs=True"
	if in.Client != "local_async" || in.JID != "" || (len(in.Args) != 2 && !makeDirs) ||
		(len(names) != 1 && (in.ExpectedBinding != nil || in.ExpectedRule != nil)) {
		return nil, &httpx.ReleaseError{Status: 422, Message: "cp.get_file 需要 local_async、精确主机和已登记路径，第三项仅接受 makedirs=True"}
	}
	key := r.Header.Get("Idempotency-Key")
	if key != "" && !release.ValidReleaseText(key, 256) {
		return nil, &httpx.ReleaseError{Status: 422, Message: "幂等标识无效"}
	}
	source, destination := in.Args[0], in.Args[1]
	tx, err := a.saltFileTx(r)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	ctx, app, actor := r.Context(), a.server.LegacyAppID(), r.Header.Get("userid")
	var accepted saltFileAdmission
	err = a.server.WithSaltFileTables(ctx, tx, func(control string) error {
		var targets []registeredSaltFile
		seen := map[string]bool{}
		for _, name := range names {
			if !ValidSaltSelector(name) {
				return &httpx.ReleaseError{Status: 422, Message: "Salt 分发目标无效"}
			}
			t, err := a.server.RegisteredSaltFile(ctx, tx, control, name, source, destination)
			if err != nil {
				return err
			}
			if rev, ok := scope.External[t.Grant]; !ok || rev != t.Master.Revision {
				return &httpx.ReleaseError{Status: 403, Message: "主机不属于当前票据范围"}
			}
			if in.ExpectedBinding != nil && *in.ExpectedBinding != t.Grant || in.ExpectedRule != nil && *in.ExpectedRule != t.rule {
				return &httpx.ReleaseError{Status: 409, Message: "归属或文件登记已变更，请刷新后重试"}
			}
			if seen[t.AssetID] {
				return &httpx.ReleaseError{Status: 422, Message: "分发目标重复"}
			}
			seen[t.AssetID] = true
			targets = append(targets, t)
		}
		var err error
		accepted, err = dispatchSaltFiles(ctx, tx, a.server.LegacyProject(), app, actor, saltFileDispatch{source, destination, key, makeDirs}, targets, nil)
		return err
	})
	if err == nil && accepted.created {
		err = auditpkg.Record(ctx, tx, a.server.LegacyProject(), actor, "legacy.salt.file.submit", accepted.job)
	}
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return httpx.PortalInput{"return": []httpx.PortalInput{{"jid": accepted.job, "minions": accepted.hosts}}}, nil
}

// Keep both console and compatibility admissions on the same transactional
// execution router and durable Salt queue.
func dispatchSaltFiles(ctx context.Context, tx *sql.Tx, project, app, actor string, in saltFileDispatch, targets []registeredSaltFile, backup *bool) (saltFileAdmission, error) {
	var accepted saltFileAdmission
	execTargets := make([]exec.Target, len(targets))
	for i, t := range targets {
		execTargets[i] = exec.Target{
			HostID:        t.AssetID,
			HostName:      t.Name,
			Address:       t.IP,
			Environment:   project,
			Channel:       exec.ChannelSalt,
			SaltMasterID:  t.Master.ID,
			SaltMasterRev: t.Master.Revision,
			SaltGrant:     t.Grant,
			SaltAssetID:   t.AssetID,
			SaltMinion:    t.Minion,
		}
	}
	router := exec.TxRouter{
		Salt: func(ctx context.Context, tx *sql.Tx, tgts []exec.Target, w exec.Work) ([]exec.Receipt, error) {
			var enqueueErr error
			accepted, enqueueErr = enqueueSaltFile(ctx, tx, w.App, w.Actor, in, targets, backup)
			if enqueueErr != nil {
				return nil, enqueueErr
			}
			receipts := make([]exec.Receipt, len(tgts))
			for i, tgt := range tgts {
				receipts[i] = exec.Receipt{
					HostID:   tgt.HostID,
					HostName: tgt.HostName,
					Address:  tgt.Address,
					Channel:  exec.ChannelSalt,
					JobID:    accepted.job,
					Status:   "queued",
				}
			}
			return receipts, nil
		},
	}
	_, err := router.DispatchTx(ctx, tx, execTargets, exec.Work{
		Environment: project,
		App:         app,
		Actor:       actor,
		Kind:        exec.WorkFile,
		SourcePath:  in.source,
		DestPath:    in.destination,
		AllowSalt:   true,
	})
	return accepted, err
}

type saltFileDispatch struct {
	source, destination, requestKey string
	makeDirs                        bool
}

type saltFileAdmission struct {
	job     string
	hosts   []string
	created bool
}

// Enqueue a validated set of current rule snapshots in the caller's environment
// transaction. The ordinary Foundation task can link the returned JID in the
// same transaction and let the registered Salt worker perform the transfer.
func EnqueueSaltFile(ctx context.Context, tx *sql.Tx, app, actor string, in saltFileDispatch, targets []registeredSaltFile) (saltFileAdmission, error) {
	return enqueueSaltFile(ctx, tx, app, actor, in, targets, nil)
}

func enqueueSaltFile(ctx context.Context, tx *sql.Tx, app, actor string, in saltFileDispatch, targets []registeredSaltFile, backup *bool) (saltFileAdmission, error) {
	out := saltFileAdmission{job: store.UID()}
	versions := make([]string, 0, len(targets))
	for _, target := range targets {
		versions = append(versions, target.rule)
	}
	slices.Sort(versions)
	inputs := []any{in.source, in.destination, versions}
	// The v92 fingerprint has only three fields when directories are not created.
	if in.makeDirs {
		inputs = append(inputs, in.makeDirs)
	}
	if backup != nil {
		inputs = append(inputs, "console", *backup)
	}
	raw, err := json.Marshal(inputs)
	if err != nil {
		return out, err
	}
	fingerprint := release.ReleaseHash(raw)
	result, err := tx.ExecContext(ctx, `INSERT INTO node_salt_file_jobs(id,app_id,actor,source,destination,request_key,fingerprint,make_dirs)
 VALUES($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8) ON CONFLICT(app_id,actor,request_key) DO NOTHING`, out.job, app, actor, in.source, in.destination, in.requestKey, fingerprint, in.makeDirs)
	if err != nil {
		return out, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return out, err
	}
	if inserted == 0 {
		var saved string
		var savedMakeDirs bool
		err = tx.QueryRowContext(ctx, `SELECT id,fingerprint,make_dirs FROM node_salt_file_jobs
 WHERE app_id=$1 AND actor=$2 AND request_key=$3`, app, actor, in.requestKey).Scan(&out.job, &saved, &savedMakeDirs)
		if err != nil {
			return out, err
		}
		if saved != fingerprint || savedMakeDirs != in.makeDirs {
			return out, &httpx.ReleaseError{Status: 409, Message: "该幂等标识已用于另一次分发"}
		}
		rows, err := tx.QueryContext(ctx, "SELECT host_name FROM node_salt_file_targets WHERE job=$1 ORDER BY ordinal", out.job)
		if err != nil {
			return out, err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return out, err
			}
			out.hosts = append(out.hosts, name)
		}
		return out, rows.Err()
	}
	out.created = true
	if backup != nil {
		if _, err = tx.ExecContext(ctx, `UPDATE node_salt_file_jobs SET managed_backup=$2 WHERE id=$1`, out.job, *backup); err != nil {
			return out, err
		}
	}
	for i, target := range targets {
		_, err := tx.ExecContext(ctx, `INSERT INTO node_salt_file_targets
 (job,ordinal,asset_id,host_name,host_ip,master_id,grant_id,master_revision,minion_id,sha256,rule_version)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, out.job, i, target.AssetID, target.Name, target.IP, target.Master.ID, target.Grant, target.Master.Revision, target.Minion, target.digest, target.rule)
		if err != nil {
			return out, err
		}
		out.hosts = append(out.hosts, target.Name)
	}
	return out, nil
}

func (a originalAgentAPI) LookupSaltFile(r *http.Request, scope saltScope, in saltActionInput) (httpx.PortalInput, error) {
	if in.Client != "" && in.Client != "runner" || len(in.Targets) != 0 && string(in.Targets) != "null" || len(in.Args) > 1 {
		return nil, &httpx.ReleaseError{Status: 422, Message: "作业回查只接受本地作业编号"}
	}
	id := in.JID
	if id == "" && len(in.Args) == 1 {
		id = in.Args[0]
	}
	raw, decodeErr := hex.DecodeString(id)
	if decodeErr != nil || len(raw) != 16 || strings.ToLower(id) != id {
		return nil, &httpx.ReleaseError{Status: 422, Message: "作业编号须为平台签发的 32 位十六进制值"}
	}
	tx, err := a.saltFileTx(r)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	ctx, actor := r.Context(), r.Header.Get("userid")
	values, states := httpx.PortalInput{}, httpx.PortalInput{}
	foundFileJob := false
	err = a.server.WithSaltFileTables(ctx, tx, func(control string) error {
		var owner string
		err := tx.QueryRowContext(ctx, "SELECT actor FROM node_salt_file_jobs WHERE id=$1 AND app_id=$2", id, a.server.LegacyAppID()).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		foundFileJob = true
		if owner != actor && r.Header.Get("X-HiOPS-Role") != "admin" {
			return nil
		}
		targets, err := loadSaltFileResults(ctx, tx, id)
		if err != nil {
			return err
		}
		for _, t := range targets {
			if in.ExpectedBinding != nil && t.grant != *in.ExpectedBinding {
				continue
			}
			if rev, ok := scope.External[t.grant]; !ok || rev != t.revision {
				return &httpx.ReleaseError{Status: 403, Message: "当前票据未授权此作业的所有主机"}
			}
			active, err := salt.SaltTargets(ctx, tx, control, a.server.LegacyProject(), a.server.LegacyAppID(), t.name)
			if err != nil {
				return err
			}
			if len(active) != 1 || active[0].Grant != t.grant || active[0].Master.Revision != t.revision {
				return &httpx.ReleaseError{Status: 403, Message: "作业主机的 Salt 归属已变更"}
			}
			state := "pending"
			observation := httpx.PortalInput{}
			switch t.state {
			case "succeeded":
				state = t.state
				values[t.name] = t.destination
			case "failed", "unknown":
				state = t.state
				// The original file-job consumer classifies nonempty strings by
				// its configured error keywords. The shipped list includes "error:".
				values[t.name] = "salt请求失败：error: " + t.reason
				observation["reason"] = t.reason
			}
			observation["state"] = state
			states[t.name] = observation
		}
		if in.ExpectedBinding != nil && len(states) == 0 {
			return &httpx.ReleaseError{Status: 409, Message: "作业与当前页面的主机归属不一致"}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !foundFileJob && in.ExpectedBinding == nil {
		_ = tx.Rollback()
		if out, handled, opErr := a.lookupSaltOpOrHistory(r, scope, id); handled {
			return out, opErr
		}
		if out, handled, rcErr := a.lookupRemoteCopyJID(r, scope, id); handled {
			return out, rcErr
		}
		return httpx.PortalInput{"return": []httpx.PortalInput{values}, "jobs": states}, nil
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return httpx.PortalInput{"return": []httpx.PortalInput{values}, "jobs": states}, nil
}

type saltFileResultRow struct {
	name, grant, state, reason, destination string
	revision                                int64
}

func loadSaltFileResults(ctx context.Context, tx *sql.Tx, job string) ([]saltFileResultRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT t.host_name,t.grant_id::text,t.master_revision,t.state,t.reason,j.destination
 FROM node_salt_file_targets t JOIN node_salt_file_jobs j ON j.id=t.job WHERE t.job=$1 ORDER BY t.ordinal`, job)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []saltFileResultRow
	for rows.Next() {
		var row saltFileResultRow
		if err = rows.Scan(&row.name, &row.grant, &row.revision, &row.state, &row.reason, &row.destination); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
