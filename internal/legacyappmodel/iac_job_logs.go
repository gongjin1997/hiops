package legacyappmodel

import (
	"database/sql"
	"errors"
	"net/http"
)

const (
	IACJobPrefix    = ServicePrefix + "/iac/job"
	iacJobFamily    = "iac_job_t"
	iacSubJobFamily = "iac_sub_job_t"
)

func (s service) queryIACJobLogs(r *http.Request, _ document) (reply, error) {
	id, app := r.PathValue("id"), appID(r)
	if app == "" || len(id) > 255 || !groupKey.MatchString(id) {
		return reply{}, modelError("iac任务ID不能为空或无效")
	}
	ctx := r.Context()
	if err := s.refreshIACInstallMinion(ctx, r.PathValue("project"), app, id); err != nil {
		return reply{}, err
	}
	if err := s.refreshIACAgentJob(ctx, r.PathValue("project"), app, id); err != nil {
		return reply{}, err
	}
	if err := s.refreshStoredIACScriptJob(ctx, r.PathValue("project"), app, id); err != nil {
		return reply{}, err
	}
	if err := s.refreshIACPackage(r, app, id); err != nil {
		return reply{}, err
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	var raw []byte
	err = tx.QueryRowContext(ctx, `
SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2
 AND coalesce(nullif(payload->>'appId',''),payload->>'appid')=$3 AND coalesce(nullif(payload->>'project',''),$4)=$4`, iacJobFamily, id, app, r.PathValue("project")).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("iac任务不存在")
	}
	if err != nil {
		return reply{}, err
	}
	job, err := decodeDocument(raw)
	if err != nil {
		return reply{}, err
	}
	if isIACPackageExecutor(job.string("executor")) && job.string("project") != r.PathValue("project") {
		return reply{}, modelError("iac任务不存在")
	}
	rows, err := tx.QueryContext(ctx, `
SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'parentJobId'=$2
 AND coalesce(nullif(payload->>'appId',''),nullif(payload->>'appid',''),$3)=$3
 AND coalesce(nullif(payload->>'project',''),$4)=$4
 ORDER BY seq`, iacSubJobFamily, id, app, r.PathValue("project"))
	if err != nil {
		return reply{}, err
	}
	children, err := readDocuments(rows, "id")
	if err != nil {
		return reply{}, err
	}
	logs := make(document, len(children))
	stages := make(document, len(children))
	for _, child := range children {
		if host := child.string("host"); host != "" {
			logs[host] = child["logs"]
			if executor := job.string("executor"); executor == managedIACPackageExecutor || executor == IACFileExecutor || executor == NativeIACScriptExecutor {
				item := document{"phase": child["phase"], "status": child["status"]}
				for _, key := range []string{"fileJid", "scriptJid", "fileStatus"} {
					if v := child.string(key); v != "" {
						item[key] = v
					}
				}
				if receipt := objectField(child, "fileReceipt"); job.string("executor") == IACFileExecutor && receipt != nil {
					item["receipt"] = receipt
				}
				if executor == NativeIACScriptExecutor {
					if receipt := objectField(child, "scriptReceipt"); receipt != nil {
						item["receipt"] = receipt
					}
				}
				stages[host] = item
			}
		}
	}
	data := document{"id": id, "status": job["status"], "logs": logs, "outputs": job["outputs"], "createdDate": job["createdDate"], "lastUpdatedDate": job["lastUpdatedDate"]}
	if job.string("executor") == IACFileExecutor || job.string("executor") == NativeIACScriptExecutor {
		data["stages"] = stages
	}
	if job.string("executor") == managedIACPackageExecutor {
		data["stages"] = stages
		data["hostRegistrationState"] = job["hostRegistrationState"]
	}
	return reply{Code: "200", Data: data}, tx.Commit()
}
