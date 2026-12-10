package group

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/store"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func resumeLocalGroup(ctx context.Context, tx *sql.Tx, app string, target contract.Document, now string) (contract.Document, error) {
	if target.String("status") != "stop" || target.String("parentId") != "" {
		return nil, contract.ModelError("请选择已停止运行组的根成员作业")
	}
	run, err := runconfig.FindRunForMember(ctx, tx, app, target)
	if err != nil {
		return nil, err
	}
	if run == nil || run.String("status") != "stop" {
		return nil, contract.ModelError("无法唯一确认已停止的所属运行组")
	}
	members := run.Objects("groupMembers")
	plans := make([]*contract.DeploymentJob, 0, len(members))
	seen := map[string]bool{}
	remaining := 1000
	for _, member := range members {
		job, err := resolveRunMember(ctx, tx, app, run, member)
		if err != nil {
			return nil, err
		}
		plan, err := loadGroupControlJob(ctx, tx, app, job, seen, &remaining)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
		member["jobId"] = job["jobId"]
	}
	if err := ResolveGroupSignals(plans); err != nil {
		return nil, err
	}
	for i, plan := range plans {
		if err := saveGroupContinuation(ctx, tx, app, plan, now); err != nil {
			return nil, err
		}
		members[i]["status"], members[i]["endTime"] = plan.Job["status"], plan.Job["endDate"]
	}
	run["status"], run["endTime"], run["endDate"] = "success", now, now
	return run, contract.SaveDocument(ctx, tx, contract.ModelGroupJobFamily, run.String("id"), run)
}

func resolveRunMember(ctx context.Context, tx *sql.Tx, app string, run, member contract.Document) (contract.Document, error) {
	id := member.String("jobId")
	if id == "" && member.String("jobName") != "" {
		var matches int
		err := tx.QueryRowContext(ctx, `SELECT coalesce(min(id),''),count(*) FROM `+store.LegacyTablePrefix+`deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND coalesce(payload->>'parentId','')=''
 AND payload->>'jobName'=$3 AND (payload->>'groupId'=$4 OR ($5<>'' AND payload->>'groupId'=$5))`,
			contract.ModelJobFamily, app, member.String("jobName"), run.String("id"), run.String("jobName")).Scan(&id, &matches)
		if err != nil {
			return nil, err
		}
		if matches != 1 {
			return nil, contract.ModelError("无法唯一确认旧运行组的成员作业")
		}
	}
	job, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, id, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.ModelError("运行组成员作业不存在或不可访问")
	}
	if err != nil {
		return nil, err
	}
	group := job.String("groupId")
	if job.String("parentId") != "" || group != run.String("id") && (group == "" || group != run.String("jobName")) ||
		member.String("amId") != "" && member.String("amId") != job.String("amId") {
		return nil, contract.ModelError("运行组与作业的关联不一致")
	}
	return job, nil
}

func loadGroupControlJob(ctx context.Context, tx *sql.Tx, app string, job contract.Document, seen map[string]bool, remaining *int) (*contract.DeploymentJob, error) {
	id, plugin := job.String("jobId"), job.String("pluginType")
	if id == "" || seen[id] || *remaining < 1 {
		return nil, contract.ModelError("运行组续跑的作业关联重复或超过限制")
	}
	seen[id] = true
	*remaining -= 1
	if contract.ExternallyDispatchedJob(job) || plugin != "" && plugin != "local" {
		return nil, contract.ModelError("运行组中的提供方作业需要其登记回执")
	}
	switch job.String("status") {
	case "create", "running", "stop", "success":
	default:
		return nil, contract.ModelError("运行组包含不可恢复终态")
	}
	inputs, err := runconfig.ReadDeploymentInputs(job)
	if err != nil {
		return nil, err
	}
	plan := &contract.DeploymentJob{Job: job, Model: contract.Document{"amId": job["amId"]}, Inputs: copyDeploymentInputs(inputs), Recovery: true}
	needsModel := false
	refs := job.Objects("taskList")
	if len(refs) == 0 && job.String("status") != "success" {
		return nil, contract.ModelError("旧运行组成员缺少可恢复步骤")
	}
	for _, ref := range refs {
		taskID := ref.String("taskId")
		switch strings.ToLower(ref.String("taskType")) {
		case "app", "common":
			child, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, taskID, "jobId", app, false)
			if err != nil || child.String("parentId") != id || child.String("groupId") != job.String("groupId") {
				return nil, contract.ModelError("无法确认旧运行组的所属子作业")
			}
			if job.String("status") == "success" && child.String("status") != "success" {
				return nil, contract.ModelError("运行组父作业终态与子作业回执不一致")
			}
			nested, err := loadGroupControlJob(ctx, tx, app, child, seen, remaining)
			if err != nil {
				return nil, err
			}
			plan.Steps = append(plan.Steps, contract.DeploymentStep{Child: nested})
		case "startstep", "sleepstep":
			if *remaining < 1 {
				return nil, contract.ModelError("运行组续跑的步骤超过限制")
			}
			*remaining -= 1
			task, err := runconfig.ReadResourceJobTask(ctx, tx, app, id, taskID)
			if err != nil || !strings.EqualFold(task.String("taskType"), ref.String("taskType")) {
				return nil, contract.ModelError("无法确认旧运行组的所属控制步骤")
			}
			switch task.String("status") {
			case "create", "running", "stop", "success":
			default:
				return nil, contract.ModelError("运行组的控制步骤不可恢复")
			}
			if job.String("status") == "success" && task.String("status") != "success" {
				return nil, contract.ModelError("运行组终态与控制步骤回执不一致")
			}
			point := contract.ObjectField(task, "execBody")
			if point == nil && task.String("execBody") != "" {
				point, err = contract.DecodeDocument([]byte(task.String("execBody")))
				if err != nil {
					return nil, contract.ModelError("运行组控制步骤执行数据无效")
				}
			}
			if point == nil {
				point = contract.Document{}
			}
			point["stepType"], point["stepName"] = task["taskType"], task["taskName"]
			if strings.EqualFold(task.String("taskType"), "startStep") {
				point["stepType"] = "startStep"
			} else {
				point["stepType"] = "sleepStep"
				if skip := point.String("skip"); task.String("status") != "success" && strings.Contains(skip, ".") && runconfig.ControlVariable.MatchString(skip) {
					needsModel = true
				}
			}
			if point.String("stepName") == "" {
				point["stepName"] = ref["taskName"]
			}
			task["taskId"] = taskID
			plan.Steps = append(plan.Steps, contract.DeploymentStep{Point: point, Task: task})
		default:
			return nil, contract.ModelError("旧运行组包含需由原提供方恢复的步骤")
		}
	}
	if needsModel {
		plan.Model, err = runconfig.SavedControlModel(ctx, tx, app, job)
		if err != nil {
			return nil, err
		}
	}
	return plan, nil
}

func saveGroupContinuation(ctx context.Context, tx *sql.Tx, app string, plan *contract.DeploymentJob, now string) error {
	if plan.Job.String("status") == "success" {
		return nil
	}
	for _, st := range plan.Steps {
		if st.Child != nil {
			if err := saveGroupContinuation(ctx, tx, app, st.Child, now); err != nil {
				return err
			}
			continue
		}
		task := st.Task
		if task.String("status") == "success" {
			continue
		}
		message := st.Message
		switch {
		case st.Point["disable"] == true:
			message = "步骤已禁用，跳过"
		case st.Skip:
			message = "skip=true,步骤跳过"
		case st.Point.String("stepType") == "startStep":
			message = "发送启动命令"
		}
		if message == "" {
			return contract.ModelError("运行组等待步骤缺少启动确认")
		}
		if st.Point.String("stepType") == "sleepStep" && st.Point["skip"] != nil {
			if err := runconfig.StoreControlBody(task, st.Point); err != nil {
				return err
			}
		}
		task["status"], task["startDate"], task["endDate"] = "success", now, now
		if err := contract.SaveDocument(ctx, tx, contract.TaskFamily, task.String("taskId"), task); err != nil {
			return err
		}
		logID := contract.UUID()
		log := contract.Document{"logId": logID, "taskId": task["taskId"], "taskType": task["taskType"], "appId": app,
			"hostName": "local", "status": "success", "execResult": []contract.Document{{"time": now, "msg": message, "message": message, "status": "success"}}}
		if err := contract.SaveDocument(ctx, tx, contract.TaskLogFamily, logID, log); err != nil {
			return err
		}
	}
	plan.Job["status"], plan.Job["endDate"] = "success", now
	return contract.SaveDocument(ctx, tx, contract.ModelJobFamily, plan.Job.String("jobId"), plan.Job)
}

func resumeTrackedGroupMember(ctx context.Context, tx *sql.Tx, app string, job contract.Document) (contract.Document, error) {
	run, err := runconfig.FindRunForMember(ctx, tx, app, job)
	if err != nil {
		return nil, err
	}
	if run == nil || run.String("status") != "stop" && run.String("status") != "running" {
		return nil, contract.ModelError("无法唯一确认可重新关联的运行组")
	}
	for _, member := range run.Objects("groupMembers") {
		if member.String("jobId") == job.String("jobId") || member.String("jobId") == "" &&
			member.String("jobName") != "" && member.String("jobName") == job.String("jobName") {
			member["jobId"], member["status"] = job["jobId"], "running"
			delete(member, "endTime")
		}
	}
	run["status"] = "running"
	delete(run, "stopScope")
	delete(run, "endTime")
	delete(run, "endDate")
	return run, contract.SaveDocument(ctx, tx, contract.ModelGroupJobFamily, run.String("id"), run)
}
