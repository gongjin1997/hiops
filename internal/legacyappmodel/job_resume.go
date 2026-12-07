package legacyappmodel

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"
)

// Resume a detached standalone package deployment by tracking the same Salt
// process. Previously sent stages keep their JIDs and are never submitted here.
func resumeTrackedPackageJob(r *http.Request, tx *sql.Tx, app string, job document) error {
	if job.string("status") != "stop" || job.string("stopScope") != "scheduler" || job.string("parentId") != "" {
		return modelError("只有本地调度已停止的根部署作业可以恢复对账")
	}
	ctx, id, project := r.Context(), job.string("jobId"), r.PathValue("project")
	var ready bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc j
WHERE j.family=$1 AND j.id=$2 AND j.payload->>'appid'=$3 AND j.payload->>'project'=$4
 AND j.payload->>'executor' IN ($5,$7) AND j.payload->>'status'='running'
 AND EXISTS (SELECT 1 FROM liveops_deployment_doc child WHERE child.family=$6 AND child.payload->>'appid'=$3
  AND child.payload->>'parentJobId'=$2 AND child.payload->>'status'='running'
  AND child.payload->>'phase' IN ('file','script') AND nullif(child.payload->>'jid','') IS NOT NULL))`,
		iacJobFamily, id, app, project, iacPackageExecutor, iacSubJobFamily, managedIACPackageExecutor).Scan(&ready)
	if err != nil {
		return err
	}
	if !ready {
		return modelError("未找到仍需对账的所属 Salt 作业")
	}
	delete(job, "stopScope")
	delete(job, "providerStatus")
	delete(job, "endDate")
	job["status"], job["resumeBy"], job["resumeDate"] = "running", r.Header.Get("userid"), time.Now().Format(timeFormat)
	return saveDocument(ctx, tx, modelJobFamily, id, job)
}

func resumeLocalModelJob(ctx context.Context, tx *sql.Tx, app string, job document, now string, visited map[string]bool) error {
	id := job.string("jobId")
	if id == "" || visited[id] || len(visited) >= 1000 {
		return modelError("部署续跑任务关联异常")
	}
	visited[id] = true
	if job.string("pluginType") != "local" || job.string("groupId") != "" || job.string("providerJobId") != "" {
		return modelError("外部或运行组部署需要登记的执行提供方确认续跑")
	}
	if job.string("status") == "success" {
		return nil
	}
	if job.string("status") != "stop" {
		return modelError("只有已停止的独立本地部署可续跑")
	}
	tasks := job.objects("taskList")
	if len(tasks) == 0 {
		return modelError("部署续跑没有已登记步骤")
	}
	for _, step := range tasks {
		taskID := step.string("taskId")
		switch strings.ToLower(step.string("taskType")) {
		case "app", "common":
			child, err := findDocument(ctx, tx, modelJobFamily, taskID, "jobId", app, false)
			if err != nil || child.string("parentId") != id {
				return modelError("部署续跑缺少所属子作业")
			}
			if err := resumeLocalModelJob(ctx, tx, app, child, now, visited); err != nil {
				return err
			}
		case "startstep", "sleepstep":
			task, err := readResourceJobTask(ctx, tx, app, id, taskID)
			if err != nil || !strings.EqualFold(task.string("taskType"), step.string("taskType")) {
				return modelError("部署续跑缺少所属本地控制步骤")
			}
			if task.string("status") == "success" {
				continue
			}
			switch task.string("status") {
			case "stop", "create", "running":
			default:
				return modelError("部署续跑步骤已进入不可恢复状态")
			}
			task["taskId"], task["status"], task["startDate"], task["endDate"] = taskID, "success", now, now
			if err := saveDocument(ctx, tx, taskFamily, taskID, task); err != nil {
				return err
			}
			msg := "续跑启动控制步骤"
			if strings.EqualFold(step.string("taskType"), "sleepStep") {
				msg = "模板独立续跑，等待步骤跳过"
			}
			logID := uuid()
			log := document{"logId": logID, "taskId": taskID, "taskType": task["taskType"], "appId": app,
				"hostName": "local", "status": "success", "execResult": []document{{"time": now, "msg": msg, "message": msg, "status": "success"}}}
			if err := saveDocument(ctx, tx, taskLogFamily, logID, log); err != nil {
				return err
			}
		default:
			return modelError("部署续跑包含外部步骤，需要执行提供方")
		}
	}
	job["status"], job["endDate"] = "success", now
	return saveDocument(ctx, tx, modelJobFamily, id, job)
}
