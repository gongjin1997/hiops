package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

func readStoredIACScriptJob(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, env, app, id string) (document, error) {
	if env == "" || app == "" || id == "" {
		return nil, nil
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2
 AND payload->>'appid'=$3 AND payload->>'executor'=$4
 AND (payload->>'project'=$5 OR (coalesce(payload->>'project','')='' AND coalesce(payload->>'scriptDeadline','')=''))`,
		iacJobFamily, id, app, iacSaltExecutor, env).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeDocument(raw)
}

func (s service) refreshStoredIACScriptJob(ctx context.Context, env, app, id string) error {
	job, err := readStoredIACScriptJob(ctx, s.db, env, app, id)
	if err != nil || job == nil {
		return err
	}
	managed := job.string("scriptDeadline") != ""
	rows, err := s.db.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'parentJobId'=$2
 AND payload->>'appid'=$3 AND ($4::boolean=false OR payload->>'project'=$5)
 AND (payload->>'status' IN ('queued','dispatching','running','unconfirmed') OR payload->>'scriptCleanup'='pending') ORDER BY seq`,
		iacSubJobFamily, id, app, managed, env)
	if err != nil {
		return err
	}
	subs, err := readDocuments(rows, "id")
	if err != nil {
		return err
	}
	cloud := s.provider.iacScriptCloud(env, app)
	check, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	var outcome error
	for _, sub := range subs {
		if check.Err() != nil {
			break
		}
		outcome = errors.Join(outcome, s.refreshIACScriptSub(check, cloud, job, sub, managed))
	}
	return outcome
}

func (s service) refreshIACScriptSub(ctx context.Context, cloud *CloudRuntime, job, sub document, managed bool) error {
	prior := sub.string("status")
	if terminalJob(prior) {
		return s.cleanIACScriptStage(ctx, job, sub)
	}
	expired := iacScriptExpired(job, sub, managed)
	waitingForJID := prior != "running" || sub.string("jid") == ""
	if expired && (managed || waitingForJID) {
		return s.timeoutIACScriptSub(ctx, job, sub, prior)
	}
	if waitingForJID {
		if managed && prior == "queued" {
			return s.dispatchIACScript(ctx, cloud, job, sub)
		}
		return nil
	}
	if cloud == nil || !cloud.saltDirectoryReady() {
		if expired {
			return s.timeoutIACScriptSub(ctx, job, sub, prior)
		}
		return nil
	}
	if managed {
		if _, ok := cloud.iacScriptRegistration(job); !ok {
			return nil
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		allowed, err := s.iacScriptNodeMatches(ctx, tx, job, sub)
		_ = tx.Rollback()
		if err != nil || !allowed {
			return err
		}
	}
	result, err := cloud.lookupIACScriptReceipt(ctx, sub.string("host"), sub.string("jid"), job.string("type"))
	if msg := result.string("hostFailure"); err == nil && result.string("retcode") == "" && msg != "" {
		sub["status"] = "fail"
		setIACLog(sub, "checkJid", msg)
		if err := s.persistIACSubJob(ctx, job, sub, prior); err != nil {
			return err
		}
		return s.cleanIACScriptStage(ctx, job, sub)
	}
	if err != nil || result.string("retcode") == "" {
		if iacScriptExpired(job, sub, managed) {
			return s.timeoutIACScriptSub(ctx, job, sub, prior)
		}
		return nil
	}
	state, stdout := completeIACScriptOutputs(sub, result)
	sub["status"] = state
	content := strings.TrimRight(result.string("stderr")+"\n"+stdout, "\n")
	content = strings.TrimPrefix(content, "\n")
	if content == "" {
		content = "执行退出码 " + result.string("retcode")
	}
	setIACLog(sub, "end", content)
	if err := s.persistIACSubJob(ctx, job, sub, prior); err != nil {
		return err
	}
	return s.cleanIACScriptStage(ctx, job, sub)
}

func iacScriptExpired(job, sub document, managed bool) bool {
	if managed {
		deadline, err := time.Parse(time.RFC3339Nano, job.string("scriptDeadline"))
		return err != nil || !time.Now().Before(deadline)
	}
	timeout, err := strconv.Atoi(job.string("timeout"))
	created, parseErr := time.ParseInLocation(timeFormat, sub.string("createdDate"), time.Local)
	return err == nil && timeout > 0 && parseErr == nil && time.Since(created) > time.Duration(timeout)*time.Second
}

func (s service) timeoutIACScriptSub(ctx context.Context, job, sub document, prior string) error {
	sub["status"] = "timeout"
	setIACLog(sub, "timeout", "等待提供方确认超时")
	if err := s.persistIACSubJob(ctx, job, sub, prior); err != nil {
		return err
	}
	return s.cleanIACScriptStage(ctx, job, sub)
}

func (s service) cleanIACScriptStage(ctx context.Context, job, sub document) error {
	if sub.string("scriptCleanup") != "pending" || job.string("scriptDeadline") == "" || !validIACScriptStageName(sub) {
		return nil
	}
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	tx, err := s.lockWrites(persist)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stored, err := findIACPackageSub(persist, tx, job, sub.string("id"))
	if err != nil || stored == nil || !terminalJob(stored.string("status")) || stored.string("project") != job.string("project") ||
		stored.string("scriptCleanup") != "pending" || !validIACScriptStageName(stored) {
		return err
	}
	removed, err := removeStagedPackageItem(job.string("scriptRoot"), stored.string("scriptFile"), stored.string("scriptStageSHA256"), stored.string("scriptIdentity"))
	if err != nil {
		return err
	}
	stored["scriptCleanup"] = "retained"
	if removed {
		stored["scriptCleanup"] = "completed"
	}
	if err := saveDocument(persist, tx, iacSubJobFamily, stored.string("id"), stored); err != nil {
		return err
	}
	return tx.Commit()
}
