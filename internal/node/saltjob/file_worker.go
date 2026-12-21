package saltjob

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/node/salt"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"time"
)

type saltFileWork struct {
	job, actor, app, source, destination              string
	ordinal                                           int
	asset, name, address, minion, grant, rule, digest string
	master, revision                                  int64
	previous, claim                                   string
	upstream                                          salt.SaltFileJob
	expired                                           bool
	makeDirs                                          bool
	foundation                                        bool
	managed, backup                                   bool
	backupPath, backupClaim                           string
}

var errSaltBackupActive = errors.New("此文件已有运维操作正在执行")

func (s *Service) ClaimSaltFile(ctx context.Context) (saltFileWork, error) {
	var w saltFileWork
	w.claim = store.UID()
	err := s.DB.QueryRowContext(ctx, `WITH due AS (
 SELECT t.job,t.ordinal,t.state FROM node_salt_file_targets t JOIN node_salt_file_jobs j ON j.id=t.job
 WHERE j.app_id=$1 AND t.state IN ('ready','submitting','accepted','checking') AND t.next_attempt<=clock_timestamp()
 AND (t.state <> 'ready' OR (NOT EXISTS (
   SELECT 1 FROM node_basic_salt_targets f JOIN ops_basic_targets parent ON parent.id=f.target
   WHERE f.app_id=j.app_id AND f.asset_id=t.asset_id AND f.destination=j.destination AND parent.status='running'
   AND f.phase IN ('backup','delivery','attributes') AND f.salt_job IS DISTINCT FROM j.id)
 AND NOT EXISTS (
   SELECT 1 FROM node_salt_file_targets earlier JOIN node_salt_file_jobs prior ON prior.id=earlier.job
   WHERE earlier.asset_id=t.asset_id AND prior.app_id=j.app_id AND prior.destination=j.destination
   AND earlier.state IN ('ready','submitting','accepted','checking') AND (prior.created_at,prior.id)<(j.created_at,j.id)
   AND (earlier.state<>'ready' OR NOT EXISTS(SELECT 1 FROM node_basic_salt_targets parent WHERE parent.salt_job=j.id)))))
 ORDER BY t.next_attempt,t.job,t.ordinal LIMIT 1 FOR UPDATE OF t SKIP LOCKED
) UPDATE node_salt_file_targets t SET state=CASE WHEN d.state IN ('ready','submitting') THEN 'submitting' ELSE 'checking' END,
 claim_id=$2,next_attempt=clock_timestamp()+interval '50 seconds',updated_at=clock_timestamp()
 FROM due d,node_salt_file_jobs j WHERE (t.job,t.ordinal)=(d.job,d.ordinal) AND j.id=d.job
 RETURNING t.job,t.ordinal,j.app_id,j.actor,j.source,j.destination,t.asset_id,t.host_name,t.host_ip,t.master_id,
 t.grant_id::text,t.master_revision,t.minion_id,t.sha256,t.rule_version::text,d.state,
 coalesce(t.upstream_jid,''),coalesce(t.upstream_proof,''),j.deadline<=clock_timestamp(),j.make_dirs, j.managed_backup IS NOT NULL,coalesce(j.managed_backup,false),coalesce(t.backup_path,''),
 EXISTS(SELECT 1 FROM node_basic_salt_targets p WHERE p.salt_job=j.id)`, s.LegacyAppID(), w.claim).Scan(
		&w.job, &w.ordinal, &w.app, &w.actor, &w.source, &w.destination, &w.asset, &w.name, &w.address, &w.master,
		&w.grant, &w.revision, &w.minion, &w.digest, &w.rule, &w.previous, &w.upstream.JID, &w.upstream.Proof, &w.expired, &w.makeDirs, &w.managed, &w.backup, &w.backupPath, &w.foundation)
	return w, err
}

func (s *Service) saltFileAuthority(ctx context.Context, tx *sql.Tx, w saltFileWork) (registeredSaltFile, error) {
	var target registeredSaltFile
	var foundation bool
	ok, err := s.AuthorizeIACRoute(ctx, tx, w.actor, originalSaltAPI)
	if err != nil {
		return target, err
	}
	if !ok || w.app != s.LegacyAppID() {
		return target, &httpx.ReleaseError{Status: 403, Message: "文件分发授权已失效"}
	}
	if w.managed {
		if err := LockManagedActor(ctx, tx, s.LegacyProject(), w.actor, true); err != nil {
			return target, err
		}
	}
	err = s.WithSaltFileTables(ctx, tx, func(control string) error {
		if w.managed {
			if err := checkManagedChannel(ctx, tx, s.LegacyProject(), w.app, w.asset); err != nil {
				return err
			}
		}
		var e error
		var parentValid bool
		e = tx.QueryRowContext(ctx, `SELECT t.status='running' AND p.phase='delivery' AND o.status='running'
 AND j.deadline>clock_timestamp() AND j.requester=$2 AND o.appid=$3 AND p.grant_id::text=$4 AND j.digest=$5
 FROM node_basic_salt_targets p JOIN ops_basic_targets t ON t.id=p.target
 JOIN ops_basic_jobs j ON j.job=t.job JOIN ops_jobs o ON o.job_oid=j.job WHERE p.salt_job=$1 FOR SHARE OF j,t,p`, w.job, w.actor, w.app, w.grant, w.digest).Scan(&parentValid)
		switch {
		case e == nil && !parentValid:
			return &httpx.ReleaseError{Status: 409, Message: "普通分发作业已终止或不再拥有该目标"}
		case e == nil:
			foundation = true
		case !errors.Is(e, sql.ErrNoRows):
			return e
		}
		if w.previous == "ready" {
			if e = salt.LockSaltAsset(ctx, tx, w.app, w.asset); e != nil {
				return e
			}
			var busy bool
			e = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_salt_file_backups
 WHERE app_id=$1 AND asset_id=$2 AND original_path=$3 AND state='copying' AND deadline>clock_timestamp()
 AND NOT ($5<>'' AND claim_id=$5 AND version_path=$6))
 OR EXISTS(SELECT 1 FROM node_basic_salt_targets p JOIN ops_basic_targets t ON t.id=p.target
 WHERE p.app_id=$1 AND p.asset_id=$2 AND p.destination=$3 AND p.phase IN ('backup','delivery','attributes')
 AND t.status='running' AND p.salt_job IS DISTINCT FROM $4)`, w.app, w.asset, w.destination, w.job, w.backupClaim, w.backupPath).Scan(&busy)
			if e != nil {
				return e
			}
			if busy {
				return errSaltBackupActive
			}
		}
		target, e = s.RegisteredSaltFile(ctx, tx, control, w.name, w.source, w.destination)
		if e != nil {
			return e
		}
		if target.AssetID != w.asset || target.IP != w.address || target.Minion != w.minion || target.Master.ID != w.master ||
			target.Master.Revision != w.revision || target.Grant != w.grant || target.rule != w.rule || target.digest != w.digest {
			return &httpx.ReleaseError{Status: 403, Message: "作业的主机、主控或文件登记已变更"}
		}
		var valid bool
		e = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_salt_file_targets t JOIN node_salt_file_jobs j ON j.id=t.job
 WHERE j.app_id=$1 AND t.job=$2 AND t.ordinal=$3 AND t.claim_id=$4 AND t.state IN ('submitting','checking')
 AND t.next_attempt>clock_timestamp() AND j.deadline>clock_timestamp())`, w.app, w.job, w.ordinal, w.claim).Scan(&valid)
		if e == nil && !valid {
			return &httpx.ReleaseError{Status: 409, Message: "作业领取或时限已失效"}
		}
		return e
	})
	if err == nil && foundation {
		ok, err = s.AuthorizeIACRoute(ctx, tx, w.actor, s.FoundationSendFileRoute)
		if err == nil && !ok {
			err = &httpx.ReleaseError{Status: 403, Message: "普通文件分发权限已失效"}
		}
	}
	return target, err
}

func (s *Service) CurrentSaltFileAuthority(ctx context.Context, w saltFileWork) (registeredSaltFile, error) {
	tx, err := s.controlDB().BeginTx(ctx, nil)
	if err != nil {
		return registeredSaltFile{}, err
	}
	defer tx.Rollback()
	target, err := s.saltFileAuthority(ctx, tx, w)
	if err != nil {
		return target, err
	}
	return target, tx.Commit()
}

type saltFileOutcome struct {
	state, reason string
	upstream      salt.SaltFileJob
}

func (s *Service) RunSaltFileWork(ctx context.Context, w saltFileWork) saltFileOutcome {
	if w.previous == "submitting" {
		return saltFileOutcome{state: "unknown", reason: "提交中断，主控是否已受理未确认"}
	}
	if w.expired {
		if w.previous == "ready" {
			return saltFileOutcome{state: "failed", reason: "作业在提交前已超时"}
		}
		return saltFileOutcome{state: "unknown", reason: "已过回执时限，文件分发结果未确认"}
	}
	target, err := s.CurrentSaltFileAuthority(ctx, w)
	if err != nil {
		var denied *httpx.ReleaseError
		if !errors.As(err, &denied) {
			if w.previous == "ready" {
				return saltFileOutcome{state: "ready", reason: "等待授权记录可用"}
			}
			return saltFileOutcome{state: "accepted", upstream: w.upstream}
		}
		if w.previous == "ready" {
			return saltFileOutcome{state: "failed", reason: "提交前主机或文件授权已失效"}
		}
		return saltFileOutcome{state: "unknown", reason: "提交后主机或文件授权已失效"}
	}
	if w.previous == "ready" {
		confirm := func(ctx context.Context) error {
			if w.foundation || w.managed {
				if err := s.RegisteredSalt().CheckRegisteredFileDeliveryTarget(ctx, target.SaltTarget, w.destination); err != nil {
					return err
				}
			}
			if w.backup {
				if err := s.prepareManagedBackup(ctx, w, target); err != nil {
					return err
				}
			}
			_, err := s.CurrentSaltFileAuthority(ctx, w)
			return err
		}
		job, e := s.RegisteredSalt().SubmitRegisteredFile(ctx, target.SaltTarget, w.source, w.destination, w.digest, w.makeDirs, confirm)
		switch {
		case e == nil:
			return saltFileOutcome{state: "accepted", upstream: job}
		case errors.Is(e, errManagedBackup):
			return saltFileOutcome{state: "failed", reason: "未能核实原文件备份，未分发目标文件"}
		case errors.Is(e, errSaltBackupActive):
			return saltFileOutcome{state: "ready", reason: "等待已登记文件的版本备份"}
		case errors.Is(e, salt.ErrSaltFileSourceMismatch):
			return saltFileOutcome{state: "failed", reason: "主控所报源文件摘要与登记不符"}
		case errors.Is(e, salt.ErrSaltFileNotSent), errors.Is(e, salt.ErrSaltFileRejected), errors.Is(e, salt.ErrSaltFileInvalid):
			return saltFileOutcome{state: "failed", reason: "主控未受理已登记的文件分发"}
		default:
			return saltFileOutcome{state: "unknown", reason: "未取得可靠的主控受理回执"}
		}
	}
	result, e := s.RegisteredSalt().LookupRegisteredFile(ctx, target.SaltTarget, w.upstream, w.destination, w.digest)
	if errors.Is(e, salt.ErrSaltFileInvalid) {
		return saltFileOutcome{state: "unknown", reason: "已保存的回查凭据不再适用于此作业"}
	}
	if e != nil || result == salt.SaltFilePending {
		return saltFileOutcome{state: "accepted", upstream: w.upstream}
	}
	switch result {
	case salt.SaltFileSucceeded:
		return saltFileOutcome{state: "succeeded"}
	case salt.SaltFileFailed:
		return saltFileOutcome{state: "failed", reason: "主控报告目标文件分发失败"}
	case salt.SaltFileDigestMismatch:
		return saltFileOutcome{state: "failed", reason: "目标文件或摘要与登记不符"}
	default:
		return saltFileOutcome{state: "unknown", reason: "目标文件未得到可核对的回执"}
	}
}

func (s *Service) FinishSaltFile(ctx context.Context, w saltFileWork, out saltFileOutcome) error {
	tx, err := s.controlDB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A response that arrives after revocation must not publish a success or
	// schedule a lookup on a replacement destination.
	if out.state == "succeeded" || out.state == "accepted" {
		if _, err = s.saltFileAuthority(ctx, tx, w); err != nil {
			var denied *httpx.ReleaseError
			if !errors.As(err, &denied) {
				return err
			}
			out = saltFileOutcome{state: "unknown", reason: "主控或授权变更，无法确认本次回执"}
		}
	}
	// Terminal lookups only return a verdict. Keep the original accepted JID and proof.
	var updated int64
	err = s.RoleEnvironmentSQL(ctx, tx, s.LegacyProject(), func() error {
		res, e := tx.ExecContext(ctx, `UPDATE node_salt_file_targets SET state=$1,reason=$2,claim_id=NULL,
 upstream_jid=coalesce(NULLIF($3,''),upstream_jid),upstream_proof=coalesce(NULLIF($4,''),upstream_proof),next_attempt=clock_timestamp()+interval '2 seconds',updated_at=clock_timestamp()
 WHERE job=$5 AND ordinal=$6 AND claim_id=$7 AND state IN ('submitting','checking')`, out.state, out.reason, out.upstream.JID, out.upstream.Proof, w.job, w.ordinal, w.claim)
		if e != nil {
			return e
		}
		updated, e = res.RowsAffected()
		return e
	})
	if err != nil {
		return err
	}
	if updated == 1 && (out.state == "succeeded" || out.state == "failed" || out.state == "unknown") {
		prefix := "legacy.salt.file."
		if w.managed {
			prefix = "node.salt.managed_file."
		}
		if err = auditpkg.Record(ctx, tx, s.LegacyProject(), w.actor, prefix+out.state, w.job+"/"+w.asset); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) ProcessSaltFiles(ctx context.Context) (bool, error) {
	w, err := s.ClaimSaltFile(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	call, cancel := context.WithTimeout(ctx, 25*time.Second)
	out := s.RunSaltFileWork(call, w)
	cancel()
	// Keep the short receipt commit independent of a shutdown during network
	// I/O. An ambiguous submission is settled once and is never issued again.
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer stop()
	return true, s.FinishSaltFile(save, w, out)
}
