package ops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/deploy"
	"hiops/internal/httpx"
	"hiops/internal/node/salt"
	"hiops/internal/software"
	"hiops/internal/store"
)

const (
	foundationSaltOpsSchemaVersion = 96
	foundationRunScriptRoute       = httpx.LegacyPrefix + "/foundation/api/basicom/runscript/start"
	foundationPushFileRoute        = httpx.LegacyPrefix + "/foundation/api/basicom/pushfile/start"
)

const foundationSaltOpsSchema = `CREATE TABLE ` + store.LegacyTablePrefix + `basic_salt_ops (
 target text PRIMARY KEY REFERENCES ` + store.LegacyTablePrefix + `basic_targets(id) ON DELETE CASCADE,
 app_id text NOT NULL,
 kind text NOT NULL CHECK (kind IN ('runscript','pushfile')),
 asset_id text NOT NULL,
 grant_id uuid NOT NULL,
 master_id bigint NOT NULL,
 master_revision bigint NOT NULL,
 minion_id text NOT NULL,
 script_digest text,
 source_path text,
 phase text NOT NULL DEFAULT 'queued' CHECK (phase IN ('queued','submitting','running','finished')),
 salt_jid text,
 salt_proof text,
 claim_id text,
 claim_until timestamptz,
 next_attempt timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX ` + store.LegacyTablePrefix + `basic_salt_ops_due ON ` + store.LegacyTablePrefix + `basic_salt_ops(app_id,next_attempt,target) WHERE phase<>'finished';
CREATE TABLE ` + store.LegacyTablePrefix + `salt_op_jobs (
 id text PRIMARY KEY CHECK (id ~ '^[a-f0-9]{32}$'),
 app_id text NOT NULL,
 actor text NOT NULL,
 function text NOT NULL CHECK (function IN ('cmd.script','cp.push')),
 source text NOT NULL,
 digest text,
 args text NOT NULL DEFAULT '',
 request_key text,
 fingerprint text NOT NULL CHECK (fingerprint ~ '^[a-f0-9]{64}$'),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 deadline timestamptz NOT NULL DEFAULT clock_timestamp()+interval '10 minutes',
 UNIQUE(app_id,actor,request_key)
);
CREATE TABLE ` + store.LegacyTablePrefix + `salt_op_targets (
 job text NOT NULL REFERENCES ` + store.LegacyTablePrefix + `salt_op_jobs(id) ON DELETE CASCADE,
 ordinal integer NOT NULL CHECK (ordinal>=0),
 asset_id text NOT NULL,
 host_name text NOT NULL,
 host_ip text NOT NULL,
 master_id bigint NOT NULL,
 grant_id uuid NOT NULL,
 master_revision bigint NOT NULL,
 minion_id text NOT NULL,
 state text NOT NULL DEFAULT 'ready' CHECK (state IN ('ready','submitting','accepted','succeeded','failed','unknown')),
 salt_jid text,
 salt_proof text,
 pid integer NOT NULL DEFAULT 0,
 retcode integer,
 stdout text NOT NULL DEFAULT '',
 stderr text NOT NULL DEFAULT '',
 reason text NOT NULL DEFAULT '',
 claim_id text,
 next_attempt timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(job,ordinal),
 UNIQUE(job,asset_id)
);
CREATE INDEX ` + store.LegacyTablePrefix + `salt_op_targets_due ON ` + store.LegacyTablePrefix + `salt_op_targets(next_attempt,job,ordinal)
 WHERE state IN ('ready','submitting','accepted');`

type basicSaltOpPlan struct {
	app, kind, asset, grant, minion string
	master, revision                int64
	scriptDigest, sourcePath        sql.NullString
}

func (p basicSaltOpPlan) insert(ctx context.Context, tx *sql.Tx, targetID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`basic_salt_ops
 (target,app_id,kind,asset_id,grant_id,master_id,master_revision,minion_id,script_digest,source_path)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		targetID, p.app, p.kind, p.asset, p.grant, p.master, p.revision, p.minion, p.scriptDigest, p.sourcePath)
	return err
}

func (s *Service) resolveBasicSaltOps(ctx context.Context, tx *sql.Tx, actor, kind string, work agentproto.OperationWork, targets []basicTargetPlan) error {
	if !slices.ContainsFunc(targets, func(t basicTargetPlan) bool { return t.transport == "salt" }) {
		return nil
	}
	allowed, err := s.authorizeIACRoute(ctx, tx, actor, originalSaltAPI)
	if err != nil {
		return err
	}
	if !allowed {
		return &releaseError{Status: 403, Message: "当前账号没有此环境应用的 Salt 运维执行权限"}
	}
	if kind == "pushfile" && !salt.ValidSaltCollectPath(work.Path) {
		return basicInvalid("Salt 收集文件路径无效")
	}
	return s.withSaltFileTables(ctx, tx, func(control string) error {
		app := s.legacyAppID()
		for i := range targets {
			if targets[i].transport != "salt" {
				continue
			}
			server := targets[i].server
			if !validSaltSelector(server.HostName) {
				return basicInvalid("目标主机未唯一登记在当前环境")
			}
			found, err := salt.SaltTargets(ctx, tx, control, s.legacyProject(), app, server.HostName)
			if errors.Is(err, salt.ErrSaltTargetAmbiguous) {
				return basicInvalid("目标主机未唯一登记在当前环境")
			}
			if err != nil {
				return err
			}
			if len(found) != 1 || found[0].Name != server.HostName || found[0].IP != server.Address {
				return basicInvalid("目标主机未唯一登记在当前环境")
			}
			t := found[0]
			plan := basicSaltOpPlan{
				app: app, kind: kind, asset: t.AssetID, grant: t.Grant, minion: t.Minion,
				master: t.Master.ID, revision: t.Master.Revision,
			}
			if kind == "runscript" && work.ScriptDigest != "" {
				plan.scriptDigest = sql.NullString{String: work.ScriptDigest, Valid: true}
			}
			if kind == "pushfile" {
				plan.sourcePath = sql.NullString{String: work.Path, Valid: true}
			}
			targets[i].saltOp = plan
		}
		return nil
	})
}

type foundationSaltOpWork struct {
	basicSaltOpPlan
	id, job, task, actor, claim, name, address string
	phase, saltJID, saltProof                  string
	requested                                  agentproto.OperationWork
	deadline                                   time.Time
}

func (w foundationSaltOpWork) scopeKey() string {
	if w.requested.Check != "" {
		return "check:" + w.requested.Check
	}
	if w.scriptDigest.Valid && w.scriptDigest.String != "" {
		return "digest:" + w.scriptDigest.String
	}
	return "digest:" + w.requested.ScriptDigest
}

func (s *Service) claimFoundationSaltOp(ctx context.Context) (foundationSaltOpWork, error) {
	var w foundationSaltOpWork
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return w, err
	}
	defer tx.Rollback()
	var parameters []byte
	err = tx.QueryRowContext(ctx, `SELECT p.target,t.job,t.task,t.node_name,t.address,j.requester,j.deadline,j.parameters,
 p.app_id,p.kind,p.asset_id,p.grant_id::text,p.master_id,p.master_revision,p.minion_id,
 p.script_digest,p.source_path,p.phase,coalesce(p.salt_jid,''),coalesce(p.salt_proof,'')
 FROM `+store.LegacyTablePrefix+`basic_salt_ops p JOIN `+store.LegacyTablePrefix+`basic_targets t ON t.id=p.target JOIN `+store.LegacyTablePrefix+`basic_jobs j ON j.job=t.job
 WHERE p.app_id=$1 AND t.environment=$2 AND t.transport='salt' AND t.status IN ('queued','running')
 AND j.kind IN ('runscript','pushfile') AND j.deadline>clock_timestamp() AND p.phase<>'finished' AND p.next_attempt<=clock_timestamp()
 AND (p.claim_until IS NULL OR p.claim_until<=clock_timestamp())
 AND NOT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`basic_targets prev WHERE prev.job=t.job AND prev.ordinal<t.ordinal AND prev.status<>'success')
 ORDER BY p.next_attempt,t.ordinal,t.id LIMIT 1 FOR UPDATE OF j,p SKIP LOCKED`, s.legacyAppID(), s.legacyProject()).Scan(
		&w.id, &w.job, &w.task, &w.name, &w.address, &w.actor, &w.deadline, &parameters,
		&w.app, &w.kind, &w.asset, &w.grant, &w.master, &w.revision, &w.minion,
		&w.scriptDigest, &w.sourcePath, &w.phase, &w.saltJID, &w.saltProof)
	if err != nil {
		return w, err
	}
	if err := json.Unmarshal(parameters, &w.requested); err != nil {
		return w, err
	}
	if w.phase == "queued" {
		if _, err = tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"basic_targets SET status='running' WHERE id=$1", w.id); err != nil {
			return w, err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE ops_task_t SET status='running' WHERE id=$1", w.task); err != nil {
			return w, err
		}
	}
	w.claim = uid()
	if _, err = tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`basic_salt_ops SET claim_id=$2,claim_until=clock_timestamp()+interval '60 seconds'
 WHERE target=$1`, w.id, w.claim); err != nil {
		return w, err
	}
	return w, tx.Commit()
}

func (s *Service) withFoundationSaltOp(ctx context.Context, w foundationSaltOpWork, action func(*sql.Tx, salt.SaltTarget) error) error {
	tx, err := s.controlDB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	route := foundationRunScriptRoute
	if w.kind == "pushfile" {
		route = foundationPushFileRoute
	} else if w.requested.IACScript != nil {
		route = ""
	}
	routes := []string{originalSaltAPI}
	if route != "" {
		routes = append([]string{route}, routes...)
	}
	for _, uri := range routes {
		ok, err := s.authorizeIACRoute(ctx, tx, w.actor, uri)
		if err != nil {
			return err
		}
		if !ok {
			return &releaseError{Status: 403, Message: "当前环境应用的 Salt 作业权限已失效"}
		}
	}
	if w.requested.IACScript != nil {
		ok, err := s.authorizeIACComponent(ctx, tx, w.actor)
		if err != nil {
			return err
		}
		if !ok {
			return &releaseError{Status: 403, Message: "当前环境应用的 IaC 脚本权限已失效"}
		}
	}
	err = s.withSaltFileTables(ctx, tx, func(control string) error {
		if err := lockFoundationSaltOpClaim(ctx, tx, w); err != nil {
			return err
		}
		items, err := salt.SaltTargets(ctx, tx, control, s.legacyProject(), w.app, w.name)
		if err != nil {
			return err
		}
		if len(items) != 1 || items[0].AssetID != w.asset || items[0].IP != w.address || items[0].Grant != w.grant ||
			items[0].Master.ID != w.master || items[0].Master.Revision != w.revision || items[0].Minion != w.minion {
			return &releaseError{Status: 403, Message: "作业主机的 Salt 归属或主控配置已变更"}
		}
		return action(tx, items[0])
	})
	if err != nil {
		return err
	}
	return tx.Commit()
}

func lockFoundationSaltOpClaim(ctx context.Context, tx *sql.Tx, w foundationSaltOpWork) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT j.job FROM `+store.LegacyTablePrefix+`basic_jobs j JOIN `+store.LegacyTablePrefix+`basic_targets t ON t.job=j.job
 JOIN `+store.LegacyTablePrefix+`basic_salt_ops p ON p.target=t.id JOIN ops_job_t o ON o.job_oid=j.job
 WHERE j.job=$1 AND t.id=$2 AND t.status='running' AND t.transport='salt' AND j.kind=$3
 AND j.requester=$4 AND o.appid=$5 AND p.app_id=$5 AND p.claim_id=$6 AND p.phase=$7
 AND p.claim_until>clock_timestamp() AND j.deadline>clock_timestamp() AND o.status='running'
 FOR UPDATE OF j,p`, w.job, w.id, w.kind, w.actor, w.app, w.claim, w.phase).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errFoundationSaltClaimLost
	}
	return err
}

func finishFoundationSaltOp(ctx context.Context, tx *sql.Tx, w foundationSaltOpWork, out agentproto.OperationResult) error {
	if _, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`basic_salt_ops SET phase='finished',claim_id=NULL,claim_until=NULL
 WHERE target=$1 AND claim_id=$2`, w.id, w.claim); err != nil {
		return err
	}
	c := basicClaim{id: w.id, job: w.job, task: w.task, kind: w.kind}
	return completeBasicTargetFrom(ctx, tx, c, w.name, out, "Salt")
}

func (s *Service) failFoundationSaltOp(ctx context.Context, w foundationSaltOpWork, reason string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockFoundationSaltOpClaim(ctx, tx, w); err != nil {
		return err
	}
	if err = finishFoundationSaltOp(ctx, tx, w, agentproto.OperationResult{Message: reason}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) releaseFoundationSaltOp(ctx context.Context, w foundationSaltOpWork, delay time.Duration) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`basic_salt_ops SET claim_id=NULL,claim_until=NULL,next_attempt=clock_timestamp()+make_interval(secs=>$3)
 WHERE target=$1 AND claim_id=$2`, w.id, w.claim, delay.Seconds())
	return err
}

func (s *Service) processFoundationSaltOp(ctx context.Context) (bool, error) {
	w, err := s.claimFoundationSaltOp(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	call, cancel := context.WithTimeout(ctx, min(time.Until(w.deadline), 35*time.Second))
	switch w.kind {
	case "runscript":
		err = s.runFoundationSaltScript(call, w)
	case "pushfile":
		err = s.runFoundationSaltPush(call, w)
	default:
		err = fmt.Errorf("unexpected Foundation Salt op kind %q", w.kind)
	}
	cancel()
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer stop()
	var denied *releaseError
	if errors.As(err, &denied) && denied.Status == 403 {
		err = s.failFoundationSaltOp(save, w, denied.Message)
	}
	if errors.Is(err, errFoundationSaltClaimLost) {
		return true, nil
	}
	if releaseErr := s.releaseFoundationSaltOp(save, w, time.Second); releaseErr != nil {
		return true, releaseErr
	}
	return true, err
}

func (s *Service) runFoundationSaltScript(ctx context.Context, w foundationSaltOpWork) error {
	if w.phase == "submitting" {
		return s.failFoundationSaltOp(ctx, w, "Salt 脚本作业提交中断，结果未确认")
	}
	backend := s.registeredSalt()
	if w.phase == "queued" {
		var target salt.SaltTarget
		var req salt.SaltScriptRequest
		req.RunAs = w.requested.User
		req.Timeout = w.requested.Timeout
		req.Env = w.requested.Parameters
		if err := s.withFoundationSaltOp(ctx, w, func(tx *sql.Tx, active salt.SaltTarget) error {
			target = active
			if w.requested.Check != "" {
				req.BuiltinCheck = w.requested.Check
				return nil
			}
			var content string
			if w.requested.IACScript != nil {
				var raw []byte
				err := tx.QueryRowContext(ctx, `SELECT payload FROM `+store.LegacyTablePrefix+`basic_jobs WHERE job=$1 AND encode(sha256(payload),'hex')=$2`,
					w.job, w.requested.ScriptDigest).Scan(&raw)
				if errors.Is(err, sql.ErrNoRows) {
					return &releaseError{Status: 403, Message: "IaC 脚本内容快照已失效"}
				}
				if err != nil {
					return err
				}
				content = string(raw)
				if err := checkBasicScriptRules(ctx, tx, content); err != nil {
					return &releaseError{Status: 403, Message: err.Error()}
				}
				names, err := saltScriptOutputNames(ctx, tx, w)
				if err != nil {
					return &releaseError{Status: 403, Message: "IaC 脚本输出绑定已失效"}
				}
				if len(names) > 0 {
					content = deploy.CompileIACScriptOutputs(content, w.id, names)
				}
				sum := sha256.Sum256([]byte(content))
				req.ScriptType = w.requested.ScriptType
				req.Script = content
				req.Digest = hex.EncodeToString(sum[:])
				_, err = tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"basic_salt_ops SET script_digest=$2 WHERE target=$1", w.id, req.Digest)
				return err
			}
			err := tx.QueryRowContext(ctx, `SELECT content FROM ops_script_t
 WHERE appid=$1 AND lower(type)=$2 AND lower(coalesce(script_status,''))='approved'
   AND lower(coalesce(sha256,''))=$3
   AND encode(sha256(convert_to(content,'UTF8')),'hex')=$3 LIMIT 1`,
				w.app, strings.ToLower(w.requested.ScriptType), strings.ToLower(w.requested.ScriptDigest)).Scan(&content)
			if errors.Is(err, sql.ErrNoRows) {
				return &releaseError{Status: 403, Message: "当前环境的脚本库已不再包含该脚本内容"}
			}
			if err != nil {
				return err
			}
			if err := checkBasicScriptRules(ctx, tx, content); err != nil {
				return &releaseError{Status: 403, Message: err.Error()}
			}
			req.ScriptType = w.requested.ScriptType
			req.Script = content
			req.Digest = w.requested.ScriptDigest
			return nil
		}); err != nil {
			return err
		}
		before := func(c context.Context) error {
			return s.withFoundationSaltOp(c, w, func(tx *sql.Tx, _ salt.SaltTarget) error {
				_, err := tx.ExecContext(c, "UPDATE "+store.LegacyTablePrefix+"basic_salt_ops SET phase='submitting' WHERE target=$1", w.id)
				return err
			})
		}
		job, err := backend.SubmitRegisteredScript(ctx, target, req, before)
		var denied *releaseError
		if errors.As(err, &denied) || errors.Is(err, errFoundationSaltClaimLost) {
			return err
		}
		if err != nil {
			w.phase = "submitting"
			msg := "Salt 脚本提交失败"
			if errors.Is(err, salt.ErrSaltFileUnconfirmed) {
				msg = "Salt 脚本受理未确认"
			}
			return s.failFoundationSaltOp(ctx, w, msg)
		}
		w.phase = "submitting"
		return s.withFoundationSaltOp(ctx, w, func(tx *sql.Tx, _ salt.SaltTarget) error {
			if _, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`basic_salt_ops SET phase='running',salt_jid=$2,salt_proof=$3 WHERE target=$1`,
				w.id, job.JID, job.Proof); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO ops_task_log_t(task_oid,source,type,status,server_name,salt_job_oid,executed_result,created_date)
 VALUES($1,'Salt','runscript','running',$2,$3,jsonb_build_array(jsonb_build_object('logtype','running','message','Salt 脚本作业已受理','jid',$3::text,'time',to_char(clock_timestamp(),'YYYY-MM-DD HH24:MI:SS')))::text,clock_timestamp())`,
				w.task, w.name, job.JID)
			return err
		})
	}
	// phase == "running"
	var target salt.SaltTarget
	if err := s.withFoundationSaltOp(ctx, w, func(_ *sql.Tx, active salt.SaltTarget) error {
		target = active
		return nil
	}); err != nil {
		return err
	}
	res, err := backend.LookupRegisteredScript(ctx, target, salt.SaltFileJob{JID: w.saltJID, Proof: w.saltProof}, w.scopeKey())
	if err != nil {
		if errors.Is(err, salt.ErrSaltFileInvalid) {
			return s.failFoundationSaltOp(ctx, w, "Salt 脚本回执凭据无效")
		}
		return nil
	}
	combined := strings.TrimSpace(res.Stdout)
	if stderr := strings.TrimSpace(res.Stderr); stderr != "" {
		if combined != "" {
			combined += "\n" + stderr
		} else {
			combined = stderr
		}
	}
	switch res.State {
	case salt.SaltFilePending:
		return nil
	case salt.SaltFileSucceeded:
		if w.requested.IACScript != nil {
			return s.withFoundationSaltOp(ctx, w, func(tx *sql.Tx, _ salt.SaltTarget) error {
				names, err := saltScriptOutputNames(ctx, tx, w)
				if err != nil {
					return err
				}
				rc := res.RetCode
				cleanOut := res.Stdout
				var parsed map[string]string
				if len(names) > 0 {
					cleanOut, parsed = deploy.ParseIACScriptOutputs(res.Stdout, w.id, names)
					if parsed == nil {
						return finishFoundationSaltOp(ctx, tx, w, agentproto.OperationResult{
							Success: false, Message: strings.TrimSpace(cleanOut) + "\nIaC 脚本输出缺失或格式无效",
							IACScript: &agentproto.IACScriptResult{Digest: w.requested.ScriptDigest, User: w.requested.User, ExitCode: &rc},
						})
					}
				}
				msg := strings.TrimSpace(cleanOut)
				if stderr := strings.TrimSpace(res.Stderr); stderr != "" {
					if msg != "" {
						msg += "\n" + stderr
					} else {
						msg = stderr
					}
				}
				if msg == "" {
					msg = "Salt IaC 脚本执行完成"
				}
				return finishFoundationSaltOp(ctx, tx, w, agentproto.OperationResult{
					Success: true, Message: msg,
					IACScript: &agentproto.IACScriptResult{Digest: w.requested.ScriptDigest, User: w.requested.User, ExitCode: &rc, Outputs: parsed},
				})
			})
		}
		if combined == "" {
			combined = "Salt 脚本执行完成"
		}
		return s.withFoundationSaltOp(ctx, w, func(tx *sql.Tx, _ salt.SaltTarget) error {
			return finishFoundationSaltOp(ctx, tx, w, agentproto.OperationResult{
				Success: true, Message: combined,
			})
		})
	default:
		if combined == "" {
			combined = fmt.Sprintf("Salt 脚本执行失败（退出码 %d）", res.RetCode)
		}
		return s.withFoundationSaltOp(ctx, w, func(tx *sql.Tx, _ salt.SaltTarget) error {
			out := agentproto.OperationResult{Success: false, Message: combined}
			if w.requested.IACScript != nil {
				rc := res.RetCode
				out.IACScript = &agentproto.IACScriptResult{Digest: w.requested.ScriptDigest, User: w.requested.User, ExitCode: &rc}
			}
			return finishFoundationSaltOp(ctx, tx, w, out)
		})
	}
}

func saltScriptOutputNames(ctx context.Context, tx *sql.Tx, w foundationSaltOpWork) ([]string, error) {
	if strings.HasPrefix(w.job, deploy.ModelScriptTransportPrefix) {
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT coalesce(parameters->'modelScript'->'Outputs','[]'::jsonb)
 FROM `+store.LegacyTablePrefix+`basic_jobs WHERE job=$1`, w.job).Scan(&raw)
		if err != nil {
			return nil, err
		}
		var names []string
		if err := json.Unmarshal(raw, &names); err != nil {
			return nil, err
		}
		return names, nil
	}
	return nil, sql.ErrNoRows
}

func (s *Service) runFoundationSaltPush(ctx context.Context, w foundationSaltOpWork) error {
	if w.phase == "submitting" {
		return s.failFoundationSaltOp(ctx, w, "Salt 文件收集已中断，请重新发起")
	}
	var target salt.SaltTarget
	if err := s.withFoundationSaltOp(ctx, w, func(_ *sql.Tx, active salt.SaltTarget) error {
		target = active
		return nil
	}); err != nil {
		return err
	}
	before := func(c context.Context) error {
		return s.withFoundationSaltOp(c, w, func(tx *sql.Tx, _ salt.SaltTarget) error {
			_, err := tx.ExecContext(c, "UPDATE "+store.LegacyTablePrefix+"basic_salt_ops SET phase='submitting' WHERE target=$1", w.id)
			return err
		})
	}
	data, digest, err := s.registeredSalt().CollectRegisteredFile(ctx, target, w.sourcePath.String, before)
	var denied *releaseError
	if errors.As(err, &denied) || errors.Is(err, errFoundationSaltClaimLost) {
		return err
	}
	if err != nil {
		// If before() ran, phase is 'submitting'; if preflight failed before before(), phase is still 'queued'.
		failErr := s.failFoundationSaltOp(ctx, w, "Salt 收集目标文件失败或文件不是允许的常规文件")
		if errors.Is(failErr, errFoundationSaltClaimLost) {
			w.phase = "submitting"
			return s.failFoundationSaltOp(ctx, w, "Salt 收集目标文件失败或校验不通过")
		}
		return failErr
	}
	w.phase = "submitting"
	logicalPath := "/basic-collected/" + w.job + "/" + w.id + "/" + path.Base(w.sourcePath.String)
	return s.withFoundationSaltOp(ctx, w, func(tx *sql.Tx, _ salt.SaltTarget) error {
		if err := software.SaveStream(ctx, tx, w.app, w.actor, logicalPath, bytes.NewReader(data), int64(len(data))); err != nil {
			return err
		}
		return finishFoundationSaltOp(ctx, tx, w, agentproto.OperationResult{
			Success: true, SHA256: digest, Message: logicalPath,
		})
	})
}
