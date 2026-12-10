package group

import (
	"context"
	"database/sql"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func resumeLocalModelJob(ctx context.Context, tx *sql.Tx, app string, job contract.Document, now string, visited map[string]bool) error {
	id := job.String("jobId")
	if id == "" || visited[id] || len(visited) >= 1000 {
		return contract.ModelError("部署续跑任务关联异常")
	}
	visited[id] = true
	if job.String("pluginType") != "local" || job.String("groupId") != "" || job.String("providerJobId") != "" {
		return contract.ModelError("外部或运行组部署需要登记的执行提供方确认续跑")
	}
	if job.String("status") == "success" {
		return nil
	}
	if job.String("status") != "stop" {
		return contract.ModelError("只有已停止的独立本地部署可续跑")
	}
	tasks := job.Objects("taskList")
	if len(tasks) == 0 {
		return contract.ModelError("部署续跑没有已登记步骤")
	}
	for _, step := range tasks {
		taskID := step.String("taskId")
		switch strings.ToLower(step.String("taskType")) {
		case "app", "common":
			child, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, taskID, "jobId", app, false)
			if err != nil || child.String("parentId") != id {
				return contract.ModelError("部署续跑缺少所属子作业")
			}
			if err := resumeLocalModelJob(ctx, tx, app, child, now, visited); err != nil {
				return err
			}
		case "startstep", "sleepstep":
			task, err := runconfig.ReadResourceJobTask(ctx, tx, app, id, taskID)
			if err != nil || !strings.EqualFold(task.String("taskType"), step.String("taskType")) {
				return contract.ModelError("部署续跑缺少所属本地控制步骤")
			}
			if task.String("status") == "success" {
				continue
			}
			switch task.String("status") {
			case "stop", "create", "running":
			default:
				return contract.ModelError("部署续跑步骤已进入不可恢复状态")
			}
			task["taskId"], task["status"], task["startDate"], task["endDate"] = taskID, "success", now, now
			if err := contract.SaveDocument(ctx, tx, contract.TaskFamily, taskID, task); err != nil {
				return err
			}
			msg := "续跑启动控制步骤"
			if strings.EqualFold(step.String("taskType"), "sleepStep") {
				msg = "模板独立续跑，等待步骤跳过"
			}
			logID := contract.UUID()
			log := contract.Document{"logId": logID, "taskId": taskID, "taskType": task["taskType"], "appId": app,
				"hostName": "local", "status": "success", "execResult": []contract.Document{{"time": now, "msg": msg, "message": msg, "status": "success"}}}
			if err := contract.SaveDocument(ctx, tx, contract.TaskLogFamily, logID, log); err != nil {
				return err
			}
		default:
			return contract.ModelError("部署续跑包含外部步骤，需要执行提供方")
		}
	}
	job["status"], job["endDate"] = "success", now
	return contract.SaveDocument(ctx, tx, contract.ModelJobFamily, id, job)
}
