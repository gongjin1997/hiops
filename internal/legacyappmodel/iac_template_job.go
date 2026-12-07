package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
)

const IACTemplatePrefix = IACJobPrefix + "/template"

func (s service) queryIACTemplateJob(r *http.Request, _ document) (reply, error) {
	query := r.URL.Query()
	jobID := query.Get("jobId")
	group, err := strconv.ParseBool(query.Get("isGroup"))
	if err != nil || !groupKey.MatchString(jobID) || len(jobID) > 255 {
		return reply{}, modelError("请指定 jobId 与 isGroup")
	}
	ctx, app := r.Context(), appID(r)
	if app == "" {
		return reply{}, modelError("缺少当前应用")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	family, idKey := modelJobFamily, "jobId"
	if group {
		family, idKey = modelGroupJobFamily, "id"
	}
	job, err := findDocument(ctx, tx, family, jobID, idKey, app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("模板作业不存在或不可访问")
	}
	if err != nil {
		return reply{}, err
	}
	rows := []document{job}
	timeout, create, end := job["timeOut"], job["createDate"], job["endDate"]
	if group {
		if err := fillGroupJobs(ctx, tx, app, job); err != nil {
			return reply{}, err
		}
		timeout, create, end = job["timeout"], job["createTime"], job["endDate"]
		if end == nil {
			end = job["endTime"]
		}
		rows = []document{}
		for _, member := range job.objects("groupMembers") {
			child, _ := member["job"].(document)
			if child != nil && (job.string("executor") != "local-control" || child.string("groupId") == jobID) {
				rows = append(rows, child)
			}
		}
	}
	if seconds, err := strconv.Atoi(document{"value": timeout}.string("value")); err == nil {
		timeout = seconds
	}
	subJobs := make([]document, 0, len(rows))
	for _, child := range rows {
		shape, err := readIACTemplateSubJob(ctx, tx, app, child)
		if err != nil {
			return reply{}, err
		}
		if err := s.addXACProgress(ctx, tx, app, r.Header.Get("userid"), r.Header.Get("LiveOps-Role") == "admin", child, shape); err != nil {
			return reply{}, err
		}
		subJobs = append(subJobs, shape)
	}
	return reply{Code: "200", Data: document{
		"jobId": jobID, "isGroup": group, "status": job["status"], "timeout": timeout,
		"createDate": create, "endDate": end, "subJobs": subJobs,
	}}, tx.Commit()
}

func readIACTemplateSubJob(ctx context.Context, tx *sql.Tx, app string, job document) (document, error) {
	out := document{}
	for _, field := range []string{"amId", "amName", "status", "createDate", "endDate", "jobId", "pluginType"} {
		out[field] = job[field]
	}
	tasks := []document{}
	links := job.objects("taskList")
	if len(links) == 0 && job.string("esImportState") == esImportPending {
		rows, err := tx.QueryContext(ctx, `SELECT id,jsonb_build_object('taskName',payload->'taskName','taskType',payload->'taskType')
 FROM liveops_deployment_doc WHERE family=$1 AND payload->>'taskType'=$2 AND payload->>'jobId'=$3
 AND payload->>'appId'=$4 AND payload->>'esImportSourceApp'=$5 AND payload->>'esImportState'=$6
 ORDER BY seq LIMIT 1000`, taskFamily, historicalGaussTaskType, job.string("jobId"), app, job.string("esImportSourceApp"), esImportPending)
		if err != nil {
			return nil, err
		}
		links, err = readDocuments(rows, "taskId")
		if err != nil {
			return nil, err
		}
	}
	for _, link := range links {
		id := link.string("taskId")
		if id == "" {
			continue
		}
		task := document{"taskId": id, "taskName": link["taskName"], "taskType": link["taskType"], "createDate": link["createDate"], "logs": []document{}}
		entry, err := readResourceJobTask(ctx, tx, app, job.string("jobId"), id)
		if errors.Is(err, sql.ErrNoRows) {
			if link.string("taskType") == "app" || link.string("taskType") == "common" {
				child, childErr := findDocument(ctx, tx, modelJobFamily, id, "jobId", app, false)
				if childErr != nil && !errors.Is(childErr, sql.ErrNoRows) {
					return nil, childErr
				}
				if child.string("parentId") == job.string("jobId") {
					task["createDate"] = child["createDate"]
				}
				tasks = append(tasks, task)
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		task["createDate"] = entry["createDate"]
		if job.string("esImportState") == esImportPending && link.string("taskType") == historicalGaussTaskType {
			task["status"], task["endDate"] = entry["status"], entry["endDate"]
		}
		rows, err := tx.QueryContext(ctx, `
SELECT id,payload
 FROM liveops_deployment_doc WHERE family=$1 AND payload->>'taskId'=$2
   AND (payload->>'appId' IS NULL OR payload->>'appId'=$3)
 ORDER BY seq`, taskLogFamily, id, app)
		if err != nil {
			return nil, err
		}
		logs, err := readDocuments(rows, "logId")
		if err != nil {
			return nil, err
		}
		for i, entry := range logs {
			public := document{}
			for _, field := range []string{"logId", "taskId", "status", "taskType", "jid", "hostName", "hostIp", "execResult", "filePath"} {
				if value, present := entry[field]; present {
					public[field] = value
				}
			}
			logs[i] = public
		}
		task["logs"] = logs
		tasks = append(tasks, task)
	}
	out["tasks"] = tasks
	return out, nil
}
