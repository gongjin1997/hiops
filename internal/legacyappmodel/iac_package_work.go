package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"liveops/internal/legacycmdb"
)

var errPackageNotSent = errors.New("部署操作未交付")

const iacPackageFileReady = "file-confirmed"

func iacPackageExpired(job document, now time.Time) bool {
	t, err := time.Parse(time.RFC3339Nano, job.string("packageDeadline"))
	return err != nil || !now.Before(t)
}

func packageActorRequest(ctx context.Context, job document) *http.Request {
	r, _ := http.NewRequestWithContext(ctx, http.MethodPost, IACJobPrefix+"/execJob", nil)
	r.SetPathValue("project", job.string("project"))
	r.Header.Set("userid", job.string("createdBy"))
	r.Header.Set("appid", job.string("appid"))
	r.Header.Set("LiveOps-Role", "admin")
	return r
}

func (s service) dispatchManagedPackageStage(ctx context.Context, cloud *CloudRuntime, job, sub document, script bool) error {
	prior, claimed, stage := "queued", "dispatching", "file"
	payload := document{"client": "local_async", "type": "saltstack", "fun": "cp.get_file", "tgt": []string{sub.string("host")}, "arg": []string{"salt://file/" + job.string("packageFile"), job.string("packageTarget")}}
	if script {
		prior, claimed, stage = iacPackageFileReady, "script-dispatch", "script"
		payload["fun"], payload["arg"] = "cmd.script", []string{"salt://script/" + job.string("scriptFile"), "runas=" + job.string("execUser")}
	}
	if sub.string("status") != prior || cloud == nil || cloud.iacPackageGateway() != job.string("packageGateway") {
		return nil
	}
	actor := packageActorRequest(ctx, job)
	if !cloud.stagedIACPackageAuthorized(actor, job, job.string("scriptFile")) {
		sub["status"] = "fail"
		setIACLog(sub, stage, "已登记的部署包或脚本不再匹配")
		return s.persistIACSubJob(ctx, job, sub, prior)
	}
	ready, err := s.claimManagedPackageStage(ctx, job, sub, stage, prior, claimed, false)
	if err != nil || !ready {
		return err
	}
	if !script && !cloud.stagedPackageBytesMatch(job) {
		sub["status"] = "fail"
		setIACLog(sub, stage, "暂存包与此次受理摘要不一致")
		return s.persistIACSubJob(ctx, job, sub, prior)
	}
	onWire := false
	response, err := cloud.saltMasterOperationBefore(ctx, "saltstack", payload, func(ctx context.Context) (bool, error) {
		var err error
		onWire, err = s.claimManagedPackageStage(ctx, job, sub, stage, prior, claimed, true)
		return onWire, err
	})
	if !onWire {
		// A login/read failure occurs before the send fence. Its queued stage
		// remains retryable. Explicit authorization decisions were already saved.
		if errors.Is(err, errPackageNotSent) {
			return nil
		}
		return err
	}
	jid := ""
	if err == nil {
		jid, err = saltAcceptedJob(response, sub.string("host"))
	}
	sub["phase"], sub["jid"], sub["status"] = stage, jid, "running"
	if err != nil {
		var rejected runtimeOperationRejected
		if errors.As(err, &rejected) {
			sub["status"] = "fail"
			setIACLog(sub, stage, "提供方已明确拒绝本节点的部署操作")
		} else {
			sub["status"] = "unconfirmed"
			setIACLog(sub, stage, "提交后未取得可归属的回执，等待到期核对")
		}
	} else {
		sub[stage+"Jid"] = jid
		setIACLog(sub, stage, "提供方已受理本节点的部署操作")
	}
	return s.persistIACSubJob(ctx, job, sub, claimed)
}

func (s service) claimManagedPackageStage(ctx context.Context, job, sub document, stage, prior, claimed string, send bool) (bool, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	current, err := s.currentPackageJob(ctx, tx, job)
	if err != nil || current == nil || current.string("hostRegistrationState") != "active" || iacPackageExpired(current, time.Now()) {
		return false, err
	}
	mirror, err := findDocument(ctx, tx, modelJobFamily, job.string("id"), "jobId", job.string("appid"), false)
	if err != nil {
		return false, err
	}
	state := ""
	if mirror.string("stopScope") == "scheduler" {
		state = "stop"
	}
	allowed, err := s.permittedPackageHost(ctx, tx, current, sub.string("host"))
	if err != nil {
		return false, err
	}
	if !allowed {
		state = "fail"
	}
	stored, err := findIACPackageSub(ctx, tx, current, sub.string("id"))
	if err != nil || stored == nil || stored.string("status") != prior || stored.string("host") != sub.string("host") {
		return false, err
	}
	if state != "" {
		stored["status"] = state
		setIACLog(stored, stage, "作业已暂停或本次节点授权已变更")
		if err := saveDocument(ctx, tx, iacSubJobFamily, stored.string("id"), stored); err != nil {
			return false, err
		}
		return false, aggregateIACJob(ctx, tx, current.string("appid"), current.string("id"))
	}
	if !send {
		return true, nil
	}
	stored["status"], stored["phase"], stored["jid"], stored["sentAt"] = claimed, stage, "", workerTimestamp(time.Now())
	if err := saveDocument(ctx, tx, iacSubJobFamily, stored.string("id"), stored); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s service) currentPackageJob(ctx context.Context, tx *sql.Tx, want document) (document, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appid'=$3
 AND payload->>'project'=$4 AND payload->>'createdBy'=$5 AND payload->>'executor'=$6`,
		iacJobFamily, want.string("id"), want.string("appid"), want.string("project"), want.string("createdBy"), managedIACPackageExecutor).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeDocument(raw)
}

func findIACPackageSub(ctx context.Context, tx *sql.Tx, job document, id string) (document, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appid'=$3 AND payload->>'parentJobId'=$4`,
		iacSubJobFamily, id, job.string("appid"), job.string("id")).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeDocument(raw)
}

// Closing the host registrations and mirroring the terminal state are part of
// one transaction. Legacy, pre-upgrade jobs have no removal rights.
func completeIACPackageHosts(ctx context.Context, tx *sql.Tx, job document, children []document) error {
	if job.string("executor") != managedIACPackageExecutor || job.string("hostRegistrationState") != "active" || len(children) == 0 {
		return nil
	}
	for _, ch := range children {
		if !terminalJob(ch.string("status")) {
			return nil
		}
	}
	if err := legacycmdb.ReleaseDeploymentHosts(ctx, tx, job.string("project"), job.string("appid"), job.string("id"), job.string("createdBy")); err != nil {
		return err
	}
	job["hostRegistrationState"] = "released"
	job["hostRegistrationClosedAt"] = workerTimestamp(time.Now())
	job["packageFilesState"] = "cleanup"
	return nil
}

func (s service) expireManagedIACPackage(ctx context.Context, job document) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := s.currentPackageJob(ctx, tx, job)
	if err != nil || current == nil || current.string("hostRegistrationState") != "active" || !iacPackageExpired(current, time.Now()) {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appid'=$2
 AND payload->>'parentJobId'=$3 AND payload->>'status' NOT IN ('success','fail','stop','timeout')`, iacSubJobFamily, job.string("appid"), job.string("id"))
	if err != nil {
		return err
	}
	children, err := readDocuments(rows, "id")
	if err != nil {
		return err
	}
	for _, ch := range children {
		ch["status"] = "timeout"
		setIACLog(ch, ch.string("phase"), "作业已到期，保留已有的提供方回执")
		if err := saveDocument(ctx, tx, iacSubJobFamily, ch.string("id"), ch); err != nil {
			return err
		}
	}
	return aggregateIACJob(ctx, tx, current.string("appid"), current.string("id"))
}

func (s service) refreshManagedPackage(ctx context.Context, job document, cloud *CloudRuntime) error {
	if job.string("hostRegistrationState") == "active" && iacPackageExpired(job, time.Now()) {
		return s.expireManagedIACPackage(ctx, job)
	}
	if job.string("hostRegistrationState") == "released" {
		if job.string("packageFilesState") == "cleanup" {
			return s.cleanManagedPackageFiles(ctx, job)
		}
		return nil
	}
	if cloud == nil || cloud.iacPackageGateway() != job.string("packageGateway") {
		return nil
	}
	if job.string("hostRegistrationState") != "active" {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'parentJobId'=$2
 AND payload->>'appid'=$3 AND payload->>'status' IN ('queued','file-confirmed','running') ORDER BY seq`,
		iacSubJobFamily, job.string("id"), job.string("appid"))
	if err != nil {
		return err
	}
	children, err := readDocuments(rows, "id")
	if err != nil {
		return err
	}
	for _, sub := range children {
		switch sub.string("status") {
		case "queued", iacPackageFileReady:
			if err := s.dispatchManagedPackageStage(ctx, cloud, job, sub, sub.string("status") == iacPackageFileReady); err != nil {
				return err
			}
		case "running":
			if err := s.observeManagedPackageStage(ctx, cloud, job, sub); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s service) observeManagedPackageStage(ctx context.Context, cloud *CloudRuntime, job, sub document) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	allowed, checkErr := s.permittedPackageHost(ctx, tx, job, sub.string("host"))
	_ = tx.Rollback()
	if checkErr != nil {
		return checkErr
	}
	if !allowed {
		if sub.string("phase") == "file" {
			sub["status"] = "fail"
			setIACLog(sub, "script", "节点身份或执行权限已变更，后继脚本未派发")
			return s.persistIACSubJob(ctx, job, sub, "running")
		}
		return nil
	}
	result, err := cloud.lookupSaltHost(ctx, sub.string("host"), sub.string("jid"), "saltstack")
	if err != nil || result == nil {
		return nil
	}
	if sub.string("phase") == "script" {
		out := csbObject(result)
		if out.string("retcode") == "" {
			return nil
		}
		sub["status"] = "success"
		if out.string("retcode") != "0" {
			sub["status"] = "fail"
		}
		setIACLog(sub, "script", strings.TrimSpace(out.string("stderr")+"\n"+out.string("stdout")))
		return s.persistIACSubJob(ctx, job, sub, "running")
	}
	if sub.string("phase") != "file" {
		return nil
	}
	if !saltConfirmedPackageResult(result, job.string("packageTarget"), job.string("packageFile")) {
		sub["status"] = "fail"
		setIACLog(sub, "file", "提供方未确认本次登记的目标路径")
		return s.persistIACSubJob(ctx, job, sub, "running")
	}
	sub["fileStatus"] = "success"
	sub["status"] = iacPackageFileReady
	setIACLog(sub, "file", "已确认文件分发")
	if err := s.persistIACSubJob(ctx, job, sub, "running"); err != nil {
		return err
	}
	return s.dispatchManagedPackageStage(ctx, cloud, job, sub, true)
}
