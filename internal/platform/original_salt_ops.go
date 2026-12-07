package platform

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"liveops/internal/legacysystem"
)

var historicalSaltJIDPattern = regexp.MustCompile(`^[0-9]{20}$`)

func (a originalAgentAPI) canUseSaltOps(r *http.Request, scope saltScope) bool {
	if len(scope.External) == 0 {
		return false
	}
	tx, err := a.originalAgentTx(r)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	ok, err := a.server.authorizeIACRoute(r.Context(), tx, r.Header.Get("userid"), originalSaltAPI)
	return err == nil && ok
}

func (a originalAgentAPI) saltScriptAction(w http.ResponseWriter, r *http.Request, scope saltScope, in saltActionInput) {
	if len(in.TargetIPs) != 0 || (in.Client != "local" && in.Client != "local_async") || len(in.Args) < 1 || len(in.Args) > 2 {
		originalAgentResult(w, 422, nil, "cmd.script 需要 local 或 local_async 及已登记的 salt://script/ 路径")
		return
	}
	source := in.Args[0]
	if !legacysystem.ValidSaltScriptSource(source) {
		originalAgentResult(w, 422, nil, "仅允许执行 salt://script/ 下的已登记脚本")
		return
	}
	scriptArgs := ""
	if len(in.Args) == 2 {
		scriptArgs = in.Args[1]
		if len(scriptArgs) > 4096 || strings.ContainsRune(scriptArgs, 0) {
			originalAgentResult(w, 422, nil, "脚本参数无效")
			return
		}
	}
	names, err := originalSaltTargets(in.Targets)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	tx, err := a.saltFileTx(r)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()
	ctx, app, actor := r.Context(), a.server.legacyAppID(), r.Header.Get("userid")
	var targets []legacysystem.SaltTarget
	err = a.server.withSaltFileTables(ctx, tx, func(control string) error {
		seen := map[string]bool{}
		for _, name := range names {
			if !validSaltSelector(name) {
				return &releaseError{422, "Salt 目标主机无效"}
			}
			found, e := legacysystem.SaltTargets(ctx, tx, control, a.server.legacyProject(), app, name)
			if e != nil {
				return e
			}
			if len(found) != 1 {
				return &releaseError{403, "主机没有当前应用的有效 Salt 归属"}
			}
			t := found[0]
			if rev, ok := scope.External[t.Grant]; !ok || rev != t.Master.Revision {
				return &releaseError{403, "主机不属于当前票据范围"}
			}
			if seen[t.AssetID] {
				return &releaseError{422, "目标主机重复"}
			}
			seen[t.AssetID] = true
			targets = append(targets, t)
		}
		return nil
	})
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	// Verify script content digest on Salt fileserver matches a registered ops_script_t entry and passes risk rules!
	probeCtx, probeCancel := contextWithSaltDeadline(r)
	digest, err := a.salt.SourceScriptDigest(probeCtx, targets[0], source)
	probeCancel()
	if err != nil {
		originalAgentFailure(w, &releaseError{422, "无法核对 Salt 文件服务器上的脚本摘要"})
		return
	}
	err = a.server.roleEnvironmentSQL(ctx, tx, a.server.legacyProject(), func() error {
		var content string
		e := tx.QueryRowContext(ctx, `SELECT content FROM ops_script_t
 WHERE appid=$1 AND encode(sha256(convert_to(content,'UTF8')),'hex')=$2 LIMIT 1`, app, digest).Scan(&content)
		if errors.Is(e, sql.ErrNoRows) {
			return &releaseError{403, "Salt 文件服务器脚本内容未登记在当前应用脚本库"}
		}
		if e != nil {
			return e
		}
		return checkBasicScriptRules(ctx, tx, content)
	})
	if err != nil {
		originalAgentFailure(w, err)
		return
	}

	if in.Client == "local" {
		_ = tx.Rollback()
		results := portalInput{}
		callCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		for _, t := range targets {
			res, e := a.salt.RunRegisteredScriptSync(callCtx, t, legacysystem.SaltScriptRequest{
				Source: source, Digest: digest, Args: scriptArgs, Timeout: 30,
			})
			if e != nil {
				originalAgentFailure(w, &releaseError{502, "Salt 脚本同步执行未确认"})
				return
			}
			results[t.Name] = portalInput{"pid": res.PID, "retcode": res.RetCode, "stdout": res.Stdout, "stderr": res.Stderr}
		}
		a.server.recordLegacyAudit(r, "legacy.salt.cmd.script.sync", source)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, portalInput{"return": []portalInput{results}})
		return
	}

	key := r.Header.Get("Idempotency-Key")
	if key != "" && !validReleaseText(key, 256) {
		originalAgentResult(w, 422, nil, "幂等标识无效")
		return
	}
	var accepted saltFileAdmission
	err = a.server.roleEnvironmentSQL(ctx, tx, a.server.legacyProject(), func() error {
		var e error
		accepted, e = enqueueSaltOp(ctx, tx, app, actor, "cmd.script", source, digest, scriptArgs, key, targets)
		return e
	})
	if err == nil && accepted.created {
		err = audit(ctx, tx, a.server.legacyProject(), actor, "legacy.salt.cmd.script.submit", accepted.job)
	}
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		originalAgentFailure(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, portalInput{"return": []portalInput{{"jid": accepted.job, "minions": accepted.hosts}}})
}

func (a originalAgentAPI) saltPushAction(w http.ResponseWriter, r *http.Request, scope saltScope, in saltActionInput) {
	if len(in.TargetIPs) != 0 || in.Client != "local_async" || len(in.Args) != 1 {
		originalAgentResult(w, 422, nil, "cp.push 需要 local_async 和单一合法文件路径")
		return
	}
	pathname := in.Args[0]
	if !legacysystem.ValidSaltCollectPath(pathname) {
		originalAgentResult(w, 422, nil, "收集文件路径无效")
		return
	}
	names, err := originalSaltTargets(in.Targets)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key != "" && !validReleaseText(key, 256) {
		originalAgentResult(w, 422, nil, "幂等标识无效")
		return
	}
	tx, err := a.saltFileTx(r)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()
	ctx, app, actor := r.Context(), a.server.legacyAppID(), r.Header.Get("userid")
	var accepted saltFileAdmission
	err = a.server.withSaltFileTables(ctx, tx, func(control string) error {
		var targets []legacysystem.SaltTarget
		seen := map[string]bool{}
		for _, name := range names {
			if !validSaltSelector(name) {
				return &releaseError{422, "Salt 目标主机无效"}
			}
			found, e := legacysystem.SaltTargets(ctx, tx, control, a.server.legacyProject(), app, name)
			if e != nil {
				return e
			}
			if len(found) != 1 {
				return &releaseError{403, "主机没有当前应用的有效 Salt 归属"}
			}
			t := found[0]
			if rev, ok := scope.External[t.Grant]; !ok || rev != t.Master.Revision {
				return &releaseError{403, "主机不属于当前票据范围"}
			}
			if seen[t.AssetID] {
				return &releaseError{422, "目标主机重复"}
			}
			seen[t.AssetID] = true
			targets = append(targets, t)
		}
		var e error
		accepted, e = enqueueSaltOp(ctx, tx, app, actor, "cp.push", pathname, "", "", key, targets)
		return e
	})
	if err == nil && accepted.created {
		err = audit(ctx, tx, a.server.legacyProject(), actor, "legacy.salt.cp.push.submit", accepted.job)
	}
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		originalAgentFailure(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, portalInput{"return": []portalInput{{"jid": accepted.job, "minions": accepted.hosts}}})
}

func (a originalAgentAPI) saltAttrAction(w http.ResponseWriter, r *http.Request, scope saltScope, in saltActionInput) {
	if len(in.TargetIPs) != 0 || (in.Client != "" && in.Client != "local") {
		originalAgentResult(w, 422, nil, "文件属性操作仅支持同步 local 模式")
		return
	}
	var destination string
	var attrs legacysystem.SaltFileAttributes
	switch in.Function {
	case "file.chown":
		if len(in.Args) != 3 {
			originalAgentResult(w, 422, nil, "file.chown 需要目标路径、属主和属组")
			return
		}
		destination, attrs.Owner, attrs.Group = in.Args[0], in.Args[1], in.Args[2]
	case "file.set_mode":
		if len(in.Args) != 2 {
			originalAgentResult(w, 422, nil, "file.set_mode 需要目标路径和权限模式")
			return
		}
		destination, attrs.Mode = in.Args[0], in.Args[1]
	}
	if !legacysystem.ValidSaltFileAttributes(attrs) {
		originalAgentResult(w, 422, nil, "文件属主、属组或权限模式无效")
		return
	}
	names, err := originalSaltTargets(in.Targets)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	tx, err := a.saltFileTx(r)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()
	ctx, app := r.Context(), a.server.legacyAppID()
	type pinnedTarget struct {
		target legacysystem.SaltTarget
		digest string
	}
	var pinned []pinnedTarget
	err = a.server.withSaltFileTables(ctx, tx, func(control string) error {
		seen := map[string]bool{}
		for _, name := range names {
			if !validSaltSelector(name) {
				return &releaseError{422, "Salt 目标主机无效"}
			}
			found, e := legacysystem.SaltTargets(ctx, tx, control, a.server.legacyProject(), app, name)
			if e != nil {
				return e
			}
			if len(found) != 1 {
				return &releaseError{403, "主机没有当前应用的有效 Salt 归属"}
			}
			t := found[0]
			if rev, ok := scope.External[t.Grant]; !ok || rev != t.Master.Revision {
				return &releaseError{403, "主机不属于当前票据范围"}
			}
			var digest string
			e = tx.QueryRowContext(ctx, `SELECT sha256 FROM liveops_salt_file_rules
 WHERE app_id=$1 AND asset_id=$2 AND destination=$3 AND grant_id=$4 AND master_revision=$5 ORDER BY source LIMIT 1`,
				app, t.AssetID, destination, t.Grant, t.Master.Revision).Scan(&digest)
			if errors.Is(e, sql.ErrNoRows) {
				return &releaseError{403, "该目标文件路径未登记在当前主机的 Salt 文件规则中"}
			}
			if e != nil {
				return e
			}
			if seen[t.AssetID] {
				return &releaseError{422, "目标主机重复"}
			}
			seen[t.AssetID] = true
			pinned = append(pinned, pinnedTarget{t, digest})
		}
		return nil
	})
	_ = tx.Rollback()
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	callCtx, cancel := contextWithSaltDeadline(r)
	defer cancel()
	actor := r.Header.Get("userid")
	results := portalInput{}
	for _, p := range pinned {
		p := p
		before := func(c context.Context) error {
			checkTx, e := a.server.agentControlDB().BeginTx(c, nil)
			if e != nil {
				return e
			}
			defer checkTx.Rollback()
			ok, e := a.server.authorizeIACRoute(c, checkTx, actor, originalSaltAPI)
			if e != nil {
				return e
			}
			if !ok {
				return &releaseError{403, "当前账号已失去 Salt 路由权限"}
			}
			return a.server.withSaltFileTables(c, checkTx, func(control string) error {
				found, e := legacysystem.SaltTargets(c, checkTx, control, a.server.legacyProject(), app, p.target.Name)
				if e != nil {
					return e
				}
				if len(found) != 1 || found[0].AssetID != p.target.AssetID || found[0].Grant != p.target.Grant || found[0].Master.Revision != p.target.Master.Revision {
					return &releaseError{403, "主机 Salt 归属或主控版本已变更"}
				}
				var exists bool
				e = checkTx.QueryRowContext(c, `SELECT EXISTS(SELECT 1 FROM liveops_salt_file_rules
 WHERE app_id=$1 AND asset_id=$2 AND destination=$3 AND sha256=$4 AND grant_id=$5 AND master_revision=$6)`,
					app, p.target.AssetID, destination, p.digest, p.target.Grant, p.target.Master.Revision).Scan(&exists)
				if e != nil {
					return e
				}
				if !exists {
					return &releaseError{403, "目标文件规则已变更"}
				}
				return nil
			})
		}
		outcome, e := a.salt.ApplyRegisteredFileAttributes(callCtx, p.target, destination, p.digest, attrs, before)
		if e != nil && outcome == "" {
			originalAgentFailure(w, &releaseError{502, "Salt 文件属性设置未确认"})
			return
		}
		var denied *releaseError
		if errors.As(e, &denied) && denied.status == 403 {
			originalAgentFailure(w, denied)
			return
		}
		results[p.target.Name] = outcome == legacysystem.SaltFileSucceeded
	}
	a.server.recordLegacyAudit(r, "legacy.salt."+in.Function, destination)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, portalInput{"return": []portalInput{results}})
}

func enqueueSaltOp(ctx context.Context, tx *sql.Tx, app, actor, fn, source, digest, args, requestKey string, targets []legacysystem.SaltTarget) (saltFileAdmission, error) {
	out := saltFileAdmission{job: uid()}
	grants := make([]string, 0, len(targets))
	for _, t := range targets {
		grants = append(grants, t.Grant)
	}
	slices.Sort(grants)
	raw, err := json.Marshal([]any{fn, source, digest, args, grants})
	if err != nil {
		return out, err
	}
	fp := releaseHash(raw)
	res, err := tx.ExecContext(ctx, `INSERT INTO liveops_salt_op_jobs(id,app_id,actor,function,source,digest,args,request_key,fingerprint)
 VALUES($1,$2,$3,$4,$5,NULLIF($6,''),$7,NULLIF($8,''),$9) ON CONFLICT(app_id,actor,request_key) DO NOTHING`,
		out.job, app, actor, fn, source, digest, args, requestKey, fp)
	if err != nil {
		return out, err
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return out, err
	}
	if inserted == 0 {
		var saved string
		if err = tx.QueryRowContext(ctx, `SELECT id,fingerprint FROM liveops_salt_op_jobs WHERE app_id=$1 AND actor=$2 AND request_key=$3`,
			app, actor, requestKey).Scan(&out.job, &saved); err != nil {
			return out, err
		}
		if saved != fp {
			return out, &releaseError{409, "该幂等标识已用于另一项 Salt 作业"}
		}
		rows, err := tx.QueryContext(ctx, "SELECT host_name FROM liveops_salt_op_targets WHERE job=$1 ORDER BY ordinal", out.job)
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
	for i, t := range targets {
		if _, err = tx.ExecContext(ctx, `INSERT INTO liveops_salt_op_targets
 (job,ordinal,asset_id,host_name,host_ip,master_id,grant_id,master_revision,minion_id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			out.job, i, t.AssetID, t.Name, t.IP, t.Master.ID, t.Grant, t.Master.Revision, t.Minion); err != nil {
			return out, err
		}
		out.hosts = append(out.hosts, t.Name)
	}
	return out, nil
}

// lookupSaltOpOrHistory handles jobs.lookup_jid for liveops_salt_op_jobs
// (32-hex platform JID) and optional read-only historical disk JIDs (20-digit).
func (a originalAgentAPI) lookupSaltOpOrHistory(r *http.Request, scope saltScope, id string) (portalInput, bool, error) {
	if historicalSaltJIDPattern.MatchString(id) {
		return a.lookupHistoricalSaltJID(r, scope, id)
	}
	raw, decodeErr := hex.DecodeString(id)
	if decodeErr != nil || len(raw) != 16 || strings.ToLower(id) != id {
		return nil, false, nil
	}
	tx, err := a.saltFileTx(r)
	if err != nil {
		return nil, true, err
	}
	defer tx.Rollback()
	ctx, app, actor := r.Context(), a.server.legacyAppID(), r.Header.Get("userid")
	values, states := portalInput{}, portalInput{}
	found := false
	err = a.server.withSaltFileTables(ctx, tx, func(control string) error {
		var owner, fn string
		e := tx.QueryRowContext(ctx, "SELECT actor,function FROM liveops_salt_op_jobs WHERE id=$1 AND app_id=$2", id, app).Scan(&owner, &fn)
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		found = true
		if owner != actor && r.Header.Get("LiveOps-Role") != "admin" {
			return nil
		}
		rows, e := tx.QueryContext(ctx, `SELECT host_name,grant_id::text,master_revision,state,pid,retcode,stdout,stderr,reason
 FROM liveops_salt_op_targets WHERE job=$1 ORDER BY ordinal`, id)
		if e != nil {
			return e
		}
		defer rows.Close()
		type rowData struct {
			name, grant, state, stdout, stderr, reason string
			revision                                   int64
			pid                                        int
			retcode                                    sql.NullInt64
		}
		var list []rowData
		for rows.Next() {
			var d rowData
			if e = rows.Scan(&d.name, &d.grant, &d.revision, &d.state, &d.pid, &d.retcode, &d.stdout, &d.stderr, &d.reason); e != nil {
				return e
			}
			list = append(list, d)
		}
		if e = rows.Err(); e != nil {
			return e
		}
		for _, d := range list {
			if rev, ok := scope.External[d.grant]; !ok || rev != d.revision {
				return &releaseError{403, "当前票据未授权此作业的所有主机"}
			}
			active, e := legacysystem.SaltTargets(ctx, tx, control, a.server.legacyProject(), app, d.name)
			if e != nil {
				return e
			}
			if len(active) != 1 || active[0].Grant != d.grant || active[0].Master.Revision != d.revision {
				return &releaseError{403, "作业主机的 Salt 归属已变更"}
			}
			obs := portalInput{"state": "pending"}
			switch d.state {
			case "succeeded", "failed":
				obs["state"] = d.state
				if fn == "cmd.script" {
					rc := -1
					if d.retcode.Valid {
						rc = int(d.retcode.Int64)
					}
					values[d.name] = portalInput{"pid": d.pid, "retcode": rc, "stdout": d.stdout, "stderr": d.stderr}
				} else {
					values[d.name] = d.state == "succeeded"
				}
				if d.reason != "" {
					obs["reason"] = d.reason
				}
			case "unknown":
				obs["state"] = "unknown"
				obs["reason"] = d.reason
				if fn == "cmd.script" {
					values[d.name] = portalInput{"pid": d.pid, "retcode": -1, "stdout": d.stdout, "stderr": d.reason}
				} else {
					values[d.name] = false
				}
			}
			states[d.name] = obs
		}
		return nil
	})
	if err != nil {
		return nil, true, err
	}
	if !found {
		return nil, false, nil
	}
	if err = tx.Commit(); err != nil {
		return nil, true, err
	}
	return portalInput{"return": []portalInput{values}, "jobs": states}, true, nil
}

func (a originalAgentAPI) lookupHistoricalSaltJID(r *http.Request, scope saltScope, jid string) (portalInput, bool, error) {
	dir := strings.TrimSpace(os.Getenv("LIVEOPS_SALT_HISTORICAL_JID_DIR"))
	if dir == "" {
		return nil, false, nil
	}
	tx, err := a.saltFileTx(r)
	if err != nil {
		return nil, true, err
	}
	defer tx.Rollback()
	ctx, app := r.Context(), a.server.legacyAppID()
	allowedHosts := map[string]bool{}
	err = a.server.withSaltFileTables(ctx, tx, func(control string) error {
		all, e := legacysystem.SaltTargets(ctx, tx, control, a.server.legacyProject(), app, "")
		if e != nil {
			return e
		}
		for _, t := range all {
			if rev, ok := scope.External[t.Grant]; ok && rev == t.Master.Revision {
				allowedHosts[t.Name] = true
				allowedHosts[t.Minion] = true
			}
		}
		return nil
	})
	_ = tx.Rollback()
	if err != nil {
		return nil, true, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return portalInput{"return": []portalInput{{}}}, true, nil
	}
	defer root.Close()
	raw, err := root.ReadFile(jid + ".jid")
	if err != nil || len(raw) > 1<<20 {
		return portalInput{"return": []portalInput{{}}}, true, nil
	}
	var parsed map[string]any
	if json.Unmarshal(raw, &parsed) != nil {
		return portalInput{"return": []portalInput{{}}}, true, nil
	}
	filtered := portalInput{}
	for host, val := range parsed {
		if allowedHosts[host] {
			filtered[host] = val
		}
	}
	return portalInput{"return": []portalInput{filtered}}, true, nil
}

type saltOpWork struct {
	job, app, actor, fn, source, digest, args string
	ordinal                                   int
	asset, name, address, grant, minion       string
	master, revision                          int64
	previous, claim                           string
	upstream                                  legacysystem.SaltFileJob
	expired                                   bool
}

func (s *Server) claimOriginalSaltOp(ctx context.Context) (saltOpWork, error) {
	var w saltOpWork
	w.claim = uid()
	err := s.DB.QueryRowContext(ctx, `WITH due AS (
 SELECT t.job,t.ordinal,t.state FROM liveops_salt_op_targets t JOIN liveops_salt_op_jobs j ON j.id=t.job
 WHERE j.app_id=$1 AND t.state IN ('ready','submitting','accepted') AND t.next_attempt<=clock_timestamp()
 ORDER BY t.next_attempt,t.job,t.ordinal LIMIT 1 FOR UPDATE OF t SKIP LOCKED
) UPDATE liveops_salt_op_targets t SET state=CASE WHEN d.state IN ('ready','submitting') THEN 'submitting' ELSE 'accepted' END,
 claim_id=$2,next_attempt=clock_timestamp()+interval '45 seconds',updated_at=clock_timestamp()
 FROM due d,liveops_salt_op_jobs j WHERE (t.job,t.ordinal)=(d.job,d.ordinal) AND j.id=d.job
 RETURNING t.job,t.ordinal,j.app_id,j.actor,j.function,j.source,coalesce(j.digest,''),j.args,
 t.asset_id,t.host_name,t.host_ip,t.master_id,t.grant_id::text,t.master_revision,t.minion_id,d.state,
 coalesce(t.salt_jid,''),coalesce(t.salt_proof,''),j.deadline<=clock_timestamp()`, s.legacyAppID(), w.claim).Scan(
		&w.job, &w.ordinal, &w.app, &w.actor, &w.fn, &w.source, &w.digest, &w.args,
		&w.asset, &w.name, &w.address, &w.master, &w.grant, &w.revision, &w.minion, &w.previous,
		&w.upstream.JID, &w.upstream.Proof, &w.expired)
	return w, err
}

func (s *Server) processOriginalSaltOp(ctx context.Context) (bool, error) {
	w, err := s.claimOriginalSaltOp(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	settle := func(state, reason string, pid int, retcode *int, stdout, stderr string, upstream legacysystem.SaltFileJob) error {
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
		defer cancel()
		_, err := s.DB.ExecContext(save, `UPDATE liveops_salt_op_targets
 SET state=$4,reason=$5,pid=$6,retcode=$7,stdout=$8,stderr=$9,
 salt_jid=coalesce(nullif($10,''),salt_jid),salt_proof=coalesce(nullif($11,''),salt_proof),
 claim_id=NULL,next_attempt=clock_timestamp()+interval '1 second',updated_at=clock_timestamp()
 WHERE job=$1 AND ordinal=$2 AND claim_id=$3`,
			w.job, w.ordinal, w.claim, state, reason, pid, retcode, stdout, stderr, upstream.JID, upstream.Proof)
		return err
	}
	if w.previous == "submitting" {
		return true, settle("unknown", "提交中断，主控是否已受理未确认", 0, nil, "", "", legacysystem.SaltFileJob{})
	}
	if w.expired {
		if w.previous == "ready" {
			return true, settle("failed", "作业在提交前已超时", 0, nil, "", "", legacysystem.SaltFileJob{})
		}
		return true, settle("unknown", "已过回执时限，作业结果未确认", 0, nil, "", "", legacysystem.SaltFileJob{})
	}
	tx, err := s.agentControlDB().BeginTx(ctx, nil)
	if err != nil {
		return true, err
	}
	defer tx.Rollback()
	allowed, err := s.authorizeIACRoute(ctx, tx, w.actor, originalSaltAPI)
	if err != nil {
		return true, err
	}
	if !allowed {
		return true, settle("failed", "Salt 作业权限已失效", 0, nil, "", "", legacysystem.SaltFileJob{})
	}
	var target legacysystem.SaltTarget
	err = s.withSaltFileTables(ctx, tx, func(control string) error {
		found, e := legacysystem.SaltTargets(ctx, tx, control, s.legacyProject(), w.app, w.name)
		if e != nil {
			return e
		}
		if len(found) != 1 || found[0].AssetID != w.asset || found[0].Grant != w.grant ||
			found[0].Master.ID != w.master || found[0].Master.Revision != w.revision || found[0].Minion != w.minion {
			return &releaseError{403, "主机的 Salt 归属或主控配置已变更"}
		}
		target = found[0]
		return nil
	})
	_ = tx.Rollback()
	if err != nil {
		return true, settle("failed", err.Error(), 0, nil, "", "", legacysystem.SaltFileJob{})
	}

	callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	backend := s.registeredSalt()
	if w.previous == "ready" {
		var job legacysystem.SaltFileJob
		if w.fn == "cmd.script" {
			job, err = backend.SubmitRegisteredScript(callCtx, target, legacysystem.SaltScriptRequest{
				Source: w.source, Digest: w.digest, Args: w.args, Timeout: 300,
			})
		} else {
			job, err = backend.SubmitRegisteredPush(callCtx, target, w.source)
		}
		if err != nil {
			state, msg := "failed", "Salt 主控拒绝或无法提交作业"
			if errors.Is(err, legacysystem.ErrSaltFileUnconfirmed) {
				state, msg = "unknown", "作业可能已下发，受理未确认"
			}
			return true, settle(state, msg, 0, nil, "", "", legacysystem.SaltFileJob{})
		}
		return true, settle("accepted", "", 0, nil, "", "", job)
	}
	// previous == "accepted": poll runner jobs.lookup_jid
	if w.fn == "cmd.script" {
		res, err := backend.LookupRegisteredScript(callCtx, target, w.upstream, "source:"+w.source+":"+w.digest)
		if err != nil || res.State == legacysystem.SaltFilePending {
			return true, settle("accepted", "", 0, nil, "", "", w.upstream)
		}
		rc := res.RetCode
		state := "failed"
		if res.State == legacysystem.SaltFileSucceeded {
			state = "succeeded"
		}
		return true, settle(state, "", res.PID, &rc, res.Stdout, res.Stderr, w.upstream)
	}
	res, err := backend.LookupRegisteredPush(callCtx, target, w.upstream, w.source)
	if err != nil || res == legacysystem.SaltFilePending {
		return true, settle("accepted", "", 0, nil, "", "", w.upstream)
	}
	state := "failed"
	if res == legacysystem.SaltFileSucceeded {
		state = "succeeded"
	}
	return true, settle(state, "", 0, nil, "", "", w.upstream)
}
