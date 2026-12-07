package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func (s service) refreshIACPackage(r *http.Request, app, id string) error {
	ctx := r.Context()
	var raw []byte
	err := s.db.QueryRowContext(ctx,
		"SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appid'=$3"+
			" AND payload->>'executor' IN ($4,$6) AND payload->>'project'=$5",
		iacJobFamily, id, app, iacPackageExecutor, r.PathValue("project"), managedIACPackageExecutor).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	job, err := decodeDocument(raw)
	if err != nil {
		return err
	}
	cloud := s.provider.iacPackageCloud(r.PathValue("project"), app)
	if job.string("executor") == managedIACPackageExecutor {
		return s.refreshManagedPackage(ctx, job, cloud)
	}
	if cloud == nil || !cloud.saltDirectoryReady() || s.checkManagedTargets == nil {
		return nil
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'parentJobId'=$2"+
			" AND payload->>'appid'=$3 AND payload->>'status'='running' ORDER BY seq",
		iacSubJobFamily, id, app)
	if err != nil {
		return err
	}
	children, err := readDocuments(rows, "id")
	if err != nil {
		return err
	}
	check, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	for _, sub := range children {
		if check.Err() != nil {
			break
		}
		host := sub.string("host")
		out, err := cloud.lookupSaltHost(check, host, sub.string("jid"), "saltstack")
		if err != nil || out == nil {
			created, parseErr := time.ParseInLocation(timeFormat, job.string("createdDate"), time.Local)
			if parseErr == nil && time.Since(created) > 300*time.Second {
				sub["status"] = "timeout"
				setIACLog(sub, sub.string("phase"), "等待提供方确认超时")
				if err := s.persistIACSubJob(ctx, job, sub, "running"); err != nil {
					return err
				}
			}
			continue
		}
		if sub.string("phase") == "file" {
			if err := s.advanceIACPackageScript(r, job, sub, out); err != nil {
				return err
			}
		} else if sub.string("phase") == "script" {
			result, ok := out.(map[string]any)
			if !ok || document(result).string("retcode") == "" {
				continue
			}
			sub["status"] = "success"
			if document(result).string("retcode") != "0" {
				sub["status"] = "fail"
			}
			setIACLog(sub, "script", strings.TrimSpace(document(result).string("stderr")+"\n"+document(result).string("stdout")))
			if err := s.persistIACSubJob(ctx, job, sub, "running"); err != nil {
				return err
			}
		}
	}
	return s.cleanupIACPackage(ctx, job)
}

func (s service) advanceIACPackageScript(r *http.Request, job, sub document, result any) error {
	ctx := r.Context()
	if !saltConfirmedPackageResult(result, job.string("packageTarget"), job.string("packageFile")) {
		sub["status"] = "fail"
		setIACLog(sub, "file", "文件分发未确认已登记的目标路径")
		return s.persistIACSubJob(ctx, job, sub, "running")
	}
	var stopped bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'stopScope'='scheduler')`,
		modelJobFamily, job.string("id"), job.string("appid")).Scan(&stopped); err != nil {
		return err
	}
	if stopped {
		sub["status"] = "stop"
		setIACLog(sub, "file", "文件分发已确认，调度停止后未执行脚本")
		return s.persistIACSubJob(ctx, job, sub, "running")
	}

	actor := r.Clone(ctx)
	actor.Header.Set("userid", job.string("createdBy"))
	actor.Header.Set("LiveOps-Role", "admin")
	script, host := job.string("scriptFile"), sub.string("host")
	cloud := s.provider.cloudRuntime
	allowed, err := s.checkManagedTargets(actor, []string{host})
	if err != nil {
		return err
	}
	if !allowed || !cloud.stagedIACPackageAuthorized(actor, job, script) {
		sub["status"] = "fail"
		setIACLog(sub, "script", "作业创建者、已登记节点或脚本授权已变更")
		return s.persistIACSubJob(ctx, job, sub, "running")
	}

	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	got, err := tx.ExecContext(ctx,
		"UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{status}','\"script-dispatch\"')"+
			" WHERE family=$1 AND id=$2 AND payload->>'appid'=$3 AND payload->>'parentJobId'=$4"+
			" AND payload->>'status'='running' AND payload->>'phase'='file' AND payload->>'jid'=$5"+
			" AND EXISTS (SELECT 1 FROM liveops_deployment_doc j WHERE j.family=$6 AND j.id=$4 AND j.payload->>'appId'=$3"+
			" AND coalesce(j.payload->>'stopScope','')<>'scheduler')",
		iacSubJobFamily, sub.string("id"), job.string("appid"), job.string("id"), sub.string("jid"), modelJobFamily)
	if err != nil {
		return err
	}
	n, err := got.RowsAffected()
	if err != nil || n != 1 {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	sub["phase"] = "script"
	setIACLog(sub, "file", "已确认文件分发")
	allowed, err = s.checkManagedTargets(actor, []string{host})
	if err != nil || !allowed {
		sub["status"] = "fail"
		setIACLog(sub, "script", "节点或环境授权已变更")
		return s.persistIACSubJob(ctx, job, sub, "script-dispatch")
	}
	jid, err := cloud.submitSaltScript(ctx, host, script, job.string("execUser"), "saltstack")
	sub["status"], sub["jid"] = "running", jid
	if err != nil {
		sub["status"] = "unconfirmed"
		setIACLog(sub, "script", "脚本提交未返回有效 JID")
	} else {
		setIACLog(sub, "script", "原 Salt 主控已确认部署脚本")
	}
	return s.persistIACSubJob(ctx, job, sub, "script-dispatch")
}

func (c *CloudRuntime) stagedIACPackageAuthorized(r *http.Request, job document, filename string) bool {
	if !validCloudComputeID(job.string("id")) || filename != "package-"+job.string("id")+".sh" {
		return false
	}
	root, err := os.OpenRoot(c.catalog.SaltScriptRoot)
	if err != nil {
		return false
	}
	defer root.Close()
	file, err := root.Open(filename)
	if err != nil {
		return false
	}
	defer file.Close()
	code, err := io.ReadAll(io.LimitReader(file, (128<<10)+1))
	if err != nil || len(code) > 128<<10 {
		return false
	}
	reg, err := c.registeredSaltCommand(r, job.string("execUser"), string(code))
	return err == nil && reg.Package != nil && reg.Package.validForStoredJob(job) && reg.Package.Target == job.string("packageTarget") &&
		job.string("packageFile") == iacStageFileName(job.string("id"), reg.Package.Name)
}

func (s service) cleanupIACPackage(ctx context.Context, job document) error {
	id := job.string("id")
	var open bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM liveops_deployment_doc WHERE family=$1"+
		" AND payload->>'parentJobId'=$2 AND payload->>'appid'=$3 AND payload->>'status' NOT IN ('success','fail','stop','timeout'))",
		iacSubJobFamily, id, job.string("appid")).Scan(&open)
	if err != nil || open {
		return err
	}
	return removeOwnedPackageFiles(s.provider.cloudRuntime, job)
}

func removeOwnedPackageFiles(cloud *CloudRuntime, job document) error {
	id := job.string("id")
	for _, item := range []struct{ root, name, prefix string }{
		{cloud.catalog.SaltFileRoot, job.string("packageFile"), "job-" + id + "-"},
		{cloud.catalog.SaltScriptRoot, job.string("scriptFile"), "package-" + id + "."},
	} {
		if !validCloudComputeID(item.name) || !strings.HasPrefix(item.name, item.prefix) {
			continue
		}
		dir, err := os.OpenRoot(item.root)
		if err != nil {
			return err
		}
		err = dir.Remove(item.name)
		closeErr := dir.Close()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func saveIACPackageDeploymentView(ctx context.Context, tx *sql.Tx, app string, job document, children []document) error {
	id := job.string("id")
	mirror, err := findDocument(ctx, tx, modelJobFamily, id, "jobId", app, false)
	if err != nil {
		return err
	}
	state, stamp := job.string("status"), job.string("lastUpdatedDate")
	locallyStopped := mirror.string("stopScope") == "scheduler"
	if locallyStopped {
		mirror["providerStatus"] = state
	} else {
		mirror["status"] = state
	}
	if !locallyStopped && (state == "success" || state == "fail" || state == "timeout" || state == "stop") {
		mirror["endDate"] = stamp
	}
	var taskList []document
	for _, stage := range []struct{ kind, name, logType string }{
		{"sendFile", "文件分发", "file"}, {"script", "脚本执行", "script"},
	} {
		taskID := resourceNetworkID(id, stage.kind)
		taskList = append(taskList, document{"taskId": taskID, "taskName": stage.name, "taskType": stage.kind})
		task := document{"taskId": taskID, "taskName": stage.name, "jobId": id, "appId": app, "taskType": stage.kind,
			"createDate": job["createdDate"], "startDate": job["createdDate"], "status": "create"}
		ready, active, failed, stopped := len(children) > 0, false, false, false
		var waiting, expired bool
		for _, ch := range children {
			logs := []document{}
			for _, item := range ch.objects("logs") {
				if item.string("logType") == stage.logType {
					logs = append(logs, document{"time": item["createDate"], "msg": item["logText"], "message": item["logText"]})
				}
			}
			subState := ch.string("status")
			hostState := "create"
			if stage.logType == "file" && ch.string("phase") == "script" {
				hostState = "success"
			} else if ch.string("phase") == stage.logType {
				hostState = subState
			}
			if job.string("executor") == managedIACPackageExecutor && stage.logType == "file" && ch.string("fileStatus") == "success" {
				hostState = "success"
			}
			if job.string("executor") == managedIACPackageExecutor {
				waiting = waiting || hostState == "unconfirmed"
				expired = expired || hostState == "timeout"
			}
			ready = ready && hostState == "success"
			active = active || hostState == "running" || hostState == "dispatching" || hostState == "script-dispatch" || hostState == iacPackageFileReady
			failed = failed || hostState == "fail" || job.string("executor") != managedIACPackageExecutor && (hostState == "timeout" || hostState == "unconfirmed")
			stopped = stopped || hostState == "stop"
			if len(logs) > 0 {
				hostID := resourceNetworkID(taskID, ch.string("host"))
				log := document{"logId": hostID, "taskId": taskID, "taskType": stage.kind, "hostName": ch["host"],
					"status": hostState, "appId": app, "execResult": logs}
				if err := saveDocument(ctx, tx, taskLogFamily, hostID, log); err != nil {
					return err
				}
			}
		}
		switch {
		case failed:
			task["status"], task["endDate"] = "fail", stamp
		case expired:
			task["status"], task["endDate"] = "timeout", stamp
		case waiting:
			task["status"] = "unconfirmed"
		case ready:
			task["status"], task["endDate"] = "success", stamp
		case active:
			task["status"] = "running"
		case stopped || locallyStopped:
			task["status"], task["endDate"] = "stop", stamp
		}
		if err := saveDocument(ctx, tx, taskFamily, taskID, task); err != nil {
			return err
		}
	}
	mirror["taskList"] = taskList
	if err := saveDocument(ctx, tx, modelJobFamily, id, mirror); err != nil {
		return err
	}
	if !locallyStopped && terminalJob(state) {
		_, err = updateRunFromMember(ctx, tx, app, mirror, stamp)
		return err
	}
	return nil
}
