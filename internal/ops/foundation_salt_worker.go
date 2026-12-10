package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/node"
	"hiops/internal/node/salt"
	"hiops/internal/store"
)

const foundationSendFileRoute = httpx.LegacyPrefix + "/foundation/api/basicom/sendfile/start"

var errFoundationSaltClaimLost = errors.New("文件作业领取记录已变更")

type foundationSaltWork struct {
	basicSaltTargetPlan
	id, job, task, actor, claim, name, address string
	phase, child, step                         string
	attributesStarted                          bool
	effectiveOwner, effectiveGroup             string
	requested                                  agentproto.OperationWork
	deadline                                   time.Time
}

// A parent job shares its ordinary target order with native Agent tasks.
// The current phase and the claim's expiry survive a process restart.
func (s *Service) claimFoundationSalt(ctx context.Context) (foundationSaltWork, error) {
	var w foundationSaltWork
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return w, err
	}
	defer tx.Rollback()
	var parameters []byte
	err = tx.QueryRowContext(ctx, `SELECT p.target,t.job,t.task,t.node_name,t.address,j.requester,j.deadline,j.parameters,
 p.app_id,p.asset_id,p.grant_id::text,p.master_id,p.master_revision,p.minion_id,p.rule_version::text,
 p.source,p.destination,p.sha256,p.backup_path,p.phase,coalesce(p.salt_job,''),p.attributes_step,p.attributes_started,
 coalesce(p.effective_owner,''),coalesce(p.effective_group,'')
 FROM `+store.LegacyTablePrefix+`basic_salt_targets p JOIN `+store.LegacyTablePrefix+`basic_targets t ON t.id=p.target JOIN `+store.LegacyTablePrefix+`basic_jobs j ON j.job=t.job
 WHERE p.app_id=$1 AND t.environment=$2 AND t.transport='salt' AND t.status IN ('queued','running')
 AND j.kind='sendfile' AND j.deadline>clock_timestamp() AND p.phase<>'finished' AND p.next_attempt<=clock_timestamp()
 AND (p.claim_until IS NULL OR p.claim_until<=clock_timestamp())
 AND NOT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`basic_targets prev WHERE prev.job=t.job AND prev.ordinal<t.ordinal AND prev.status<>'success')
 ORDER BY p.next_attempt,t.ordinal,t.id LIMIT 1 FOR UPDATE OF j,p SKIP LOCKED`, s.legacyAppID(), s.legacyProject()).Scan(
		&w.id, &w.job, &w.task, &w.name, &w.address, &w.actor, &w.deadline, &parameters,
		&w.app, &w.asset, &w.grant, &w.master, &w.revision, &w.minion, &w.rule,
		&w.source, &w.destination, &w.digest, &w.backup, &w.phase, &w.child, &w.step, &w.attributesStarted, &w.effectiveOwner, &w.effectiveGroup)
	if err != nil {
		return w, err
	}
	if err := json.Unmarshal(parameters, &w.requested); err != nil {
		return w, err
	}
	if w.phase == "queued" {
		if err := salt.LockSaltAsset(ctx, tx, w.app, w.asset); err != nil {
			return w, err
		}
		var occupied bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`basic_salt_targets p JOIN `+store.LegacyTablePrefix+`basic_targets t ON t.id=p.target
 WHERE p.app_id=$1 AND p.asset_id=$2 AND p.destination=$3 AND p.target<>$4 AND t.status='running' AND p.phase IN ('backup','delivery','attributes'))
 OR EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`salt_file_targets t JOIN `+store.LegacyTablePrefix+`salt_file_jobs j ON j.id=t.job WHERE j.app_id=$1 AND t.asset_id=$2
 AND j.destination=$3 AND (t.state IN ('submitting','accepted','checking') OR
 (t.state='ready' AND j.created_at<=(SELECT created_date FROM ops_job_t WHERE job_oid=$5))))
 OR EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`salt_file_backups WHERE app_id=$1 AND asset_id=$2 AND original_path=$3
 AND state='copying' AND deadline>clock_timestamp())`, w.app, w.asset, w.destination, w.id, w.job).Scan(&occupied)
		if err != nil {
			return w, err
		}
		if occupied {
			if _, err = tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"basic_salt_targets SET next_attempt=clock_timestamp()+interval '1 second' WHERE target=$1", w.id); err != nil {
				return w, err
			}
			if err = tx.Commit(); err != nil {
				return w, err
			}
			return w, sql.ErrNoRows
		}
		w.phase = "delivery"
		if w.backup.Valid {
			w.phase = "backup"
		}
		if _, err = tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"basic_targets SET status='running' WHERE id=$1", w.id); err != nil {
			return w, err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE ops_task_t SET status='running' WHERE id=$1", w.task); err != nil {
			return w, err
		}
	}
	w.claim = uid()
	_, err = tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`basic_salt_targets SET phase=$2,claim_id=$3,claim_until=clock_timestamp()+interval '60 seconds'
 WHERE target=$1`, w.id, w.phase, w.claim)
	if err != nil {
		return w, err
	}
	return w, tx.Commit()
}

// The claim and the complete pinned registration are rechecked in short
// transactions before a host operation or a confirmed task-state transition.
func (s *Service) withFoundationSalt(ctx context.Context, w foundationSaltWork, action func(*sql.Tx, node.RegisteredSaltFile) error) error {
	tx, err := s.controlDB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	routes := []string{originalSaltAPI}
	if !w.requested.OwnerPrimaryGroup {
		routes = append([]string{foundationSendFileRoute}, routes...)
	}
	for _, route := range routes {
		ok, err := s.authorizeIACRoute(ctx, tx, w.actor, route)
		if err != nil {
			return err
		}
		if !ok {
			return &releaseError{Status: 403, Message: "当前环境应用的文件分发权限已失效"}
		}
	}
	if w.requested.OwnerPrimaryGroup {
		ok, err := s.authorizeIACComponent(ctx, tx, w.actor)
		if err != nil {
			return err
		}
		if !ok {
			return &releaseError{Status: 403, Message: "当前环境应用的 IaC 文件分发权限已失效"}
		}
	}
	err = s.withSaltFileTables(ctx, tx, func(control string) error {
		if err := lockFoundationSaltClaim(ctx, tx, w); err != nil {
			return err
		}
		if err := salt.LockSaltAsset(ctx, tx, w.app, w.asset); err != nil {
			return err
		}
		active, err := s.registeredSaltFile(ctx, tx, control, w.name, w.source, w.destination)
		if err != nil {
			return err
		}
		if active.AssetID != w.asset || active.IP != w.address || active.Grant != w.grant || active.Master.ID != w.master ||
			active.Master.Revision != w.revision || active.Minion != w.minion || active.Rule() != w.rule || active.Digest() != w.digest {
			return &releaseError{Status: 403, Message: "文件作业的主机归属、规则或文件摘要已变更"}
		}
		return action(tx, active)
	})
	if err != nil {
		return err
	}
	return tx.Commit()
}

func lockFoundationSaltClaim(ctx context.Context, tx *sql.Tx, w foundationSaltWork) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT j.job FROM `+store.LegacyTablePrefix+`basic_jobs j JOIN `+store.LegacyTablePrefix+`basic_targets t ON t.job=j.job
 JOIN `+store.LegacyTablePrefix+`basic_salt_targets p ON p.target=t.id JOIN ops_job_t o ON o.job_oid=j.job
 WHERE j.job=$1 AND t.id=$2 AND t.status='running' AND t.transport='salt' AND j.kind='sendfile'
 AND j.requester=$3 AND o.appid=$4 AND p.app_id=$4 AND p.claim_id=$5 AND p.phase=$6
 AND p.claim_until>clock_timestamp() AND j.deadline>clock_timestamp() AND o.status='running'
 AND j.digest=p.sha256 AND p.sha256=$7 AND coalesce(p.salt_job,'')=$8 AND p.attributes_step=$9 FOR UPDATE OF j,p`,
		w.job, w.id, w.actor, w.app, w.claim, w.phase, w.digest, w.child, w.step).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errFoundationSaltClaimLost
	}
	return err
}

func foundationSaltLog(ctx context.Context, tx *sql.Tx, w foundationSaltWork, step, state, message string, fields map[string]string) error {
	if fields == nil {
		fields = make(map[string]string)
	}
	fields["message"] = message
	fields["logtype"] = state
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ops_task_log_t(task_oid,source,type,status,server_name,executed_result,created_date)
 VALUES($1,'Salt',$2,$3,$4,jsonb_build_array($5::jsonb || jsonb_build_object('time',to_char(clock_timestamp(),'YYYY-MM-DD HH24:MI:SS')))::text,clock_timestamp())`,
		w.task, step, state, w.name, string(data))
	return err
}

func (s *Service) releaseFoundationSalt(ctx context.Context, w foundationSaltWork) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`basic_salt_targets SET claim_id=NULL,claim_until=NULL,next_attempt=clock_timestamp()+interval '2 seconds'
 WHERE target=$1 AND claim_id=$2`, w.id, w.claim)
	return err
}

func finishFoundationSalt(ctx context.Context, tx *sql.Tx, w foundationSaltWork, out agentproto.OperationResult) error {
	if _, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`basic_salt_targets SET phase='finished',claim_id=NULL,claim_until=NULL
 WHERE target=$1 AND claim_id=$2`, w.id, w.claim); err != nil {
		return err
	}
	c := basicClaim{id: w.id, job: w.job, task: w.task, kind: "sendfile"}
	return completeBasicTargetFrom(ctx, tx, c, w.name, out, "Salt")
}

func (s *Service) failFoundationSalt(ctx context.Context, w foundationSaltWork, reason string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockFoundationSaltClaim(ctx, tx, w); err != nil {
		return err
	}
	if err = finishFoundationSalt(ctx, tx, w, agentproto.OperationResult{Message: reason}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) processFoundationSaltJob(ctx context.Context) (bool, error) {
	w, err := s.claimFoundationSalt(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	call, cancel := context.WithTimeout(ctx, min(time.Until(w.deadline), 35*time.Second))
	switch w.phase {
	case "backup":
		err = s.foundationSaltBackup(call, w)
	case "delivery":
		err = s.foundationSaltDelivery(call, w)
	case "attributes":
		err = s.foundationSaltAttributes(call, w)
	default:
		err = fmt.Errorf("unexpected Foundation file phase %q", w.phase)
	}
	cancel()
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer stop()
	var denied *releaseError
	if errors.As(err, &denied) && denied.Status == 403 {
		err = s.failFoundationSalt(save, w, denied.Message)
	}
	if errors.Is(err, errFoundationSaltClaimLost) {
		return true, nil
	}
	if releaseErr := s.releaseFoundationSalt(save, w); releaseErr != nil {
		return true, releaseErr
	}
	return true, err
}
