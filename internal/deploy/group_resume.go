package deploy

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/store"
	"strings"
)

func resumeLocalGroup(ctx context.Context, tx *sql.Tx, app string, target document, now string) (document, error) {
	if target.string("status") != "stop" || target.string("parentId") != "" {
		return nil, modelError("请选择已停止运行组的根成员作业")
	}
	run, err := findRunForMember(ctx, tx, app, target)
	if err != nil {
		return nil, err
	}
	if run == nil || run.string("status") != "stop" {
		return nil, modelError("无法唯一确认已停止的所属运行组")
	}
	members := run.objects("groupMembers")
	plans := make([]*deploymentJob, 0, len(members))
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
	if err := resolveGroupSignals(plans); err != nil {
		return nil, err
	}
	for i, plan := range plans {
		if err := saveGroupContinuation(ctx, tx, app, plan, now); err != nil {
			return nil, err
		}
		members[i]["status"], members[i]["endTime"] = plan.job["status"], plan.job["endDate"]
	}
	run["status"], run["endTime"], run["endDate"] = "success", now, now
	return run, saveDocument(ctx, tx, modelGroupJobFamily, run.string("id"), run)
}

func resolveRunMember(ctx context.Context, tx *sql.Tx, app string, run, member document) (document, error) {
	id := member.string("jobId")
	if id == "" && member.string("jobName") != "" {
		var matches int
		err := tx.QueryRowContext(ctx, `SELECT coalesce(min(id),''),count(*) FROM `+store.LegacyTablePrefix+`deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND coalesce(payload->>'parentId','')=''
 AND payload->>'jobName'=$3 AND (payload->>'groupId'=$4 OR ($5<>'' AND payload->>'groupId'=$5))`,
			modelJobFamily, app, member.string("jobName"), run.string("id"), run.string("jobName")).Scan(&id, &matches)
		if err != nil {
			return nil, err
		}
		if matches != 1 {
			return nil, modelError("无法唯一确认旧运行组的成员作业")
		}
	}
	job, err := findDocument(ctx, tx, modelJobFamily, id, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, modelError("运行组成员作业不存在或不可访问")
	}
	if err != nil {
		return nil, err
	}
	group := job.string("groupId")
	if job.string("parentId") != "" || group != run.string("id") && (group == "" || group != run.string("jobName")) ||
		member.string("amId") != "" && member.string("amId") != job.string("amId") {
		return nil, modelError("运行组与作业的关联不一致")
	}
	return job, nil
}

func loadGroupControlJob(ctx context.Context, tx *sql.Tx, app string, job document, seen map[string]bool, remaining *int) (*deploymentJob, error) {
	id, plugin := job.string("jobId"), job.string("pluginType")
	if id == "" || seen[id] || *remaining < 1 {
		return nil, modelError("运行组续跑的作业关联重复或超过限制")
	}
	seen[id] = true
	*remaining -= 1
	if externallyDispatchedJob(job) || plugin != "" && plugin != "local" {
		return nil, modelError("运行组中的提供方作业需要其登记回执")
	}
	switch job.string("status") {
	case "create", "running", "stop", "success":
	default:
		return nil, modelError("运行组包含不可恢复终态")
	}
	inputs, err := readDeploymentInputs(job)
	if err != nil {
		return nil, err
	}
	plan := &deploymentJob{job: job, model: document{"amId": job["amId"]}, inputs: copyDeploymentInputs(inputs), recovery: true}
	needsModel := false
	refs := job.objects("taskList")
	if len(refs) == 0 && job.string("status") != "success" {
		return nil, modelError("旧运行组成员缺少可恢复步骤")
	}
	for _, ref := range refs {
		taskID := ref.string("taskId")
		switch strings.ToLower(ref.string("taskType")) {
		case "app", "common":
			child, err := findDocument(ctx, tx, modelJobFamily, taskID, "jobId", app, false)
			if err != nil || child.string("parentId") != id || child.string("groupId") != job.string("groupId") {
				return nil, modelError("无法确认旧运行组的所属子作业")
			}
			if job.string("status") == "success" && child.string("status") != "success" {
				return nil, modelError("运行组父作业终态与子作业回执不一致")
			}
			nested, err := loadGroupControlJob(ctx, tx, app, child, seen, remaining)
			if err != nil {
				return nil, err
			}
			plan.steps = append(plan.steps, deploymentStep{child: nested})
		case "startstep", "sleepstep":
			if *remaining < 1 {
				return nil, modelError("运行组续跑的步骤超过限制")
			}
			*remaining -= 1
			task, err := readResourceJobTask(ctx, tx, app, id, taskID)
			if err != nil || !strings.EqualFold(task.string("taskType"), ref.string("taskType")) {
				return nil, modelError("无法确认旧运行组的所属控制步骤")
			}
			switch task.string("status") {
			case "create", "running", "stop", "success":
			default:
				return nil, modelError("运行组的控制步骤不可恢复")
			}
			if job.string("status") == "success" && task.string("status") != "success" {
				return nil, modelError("运行组终态与控制步骤回执不一致")
			}
			point := objectField(task, "execBody")
			if point == nil && task.string("execBody") != "" {
				point, err = decodeDocument([]byte(task.string("execBody")))
				if err != nil {
					return nil, modelError("运行组控制步骤执行数据无效")
				}
			}
			if point == nil {
				point = document{}
			}
			point["stepType"], point["stepName"] = task["taskType"], task["taskName"]
			if strings.EqualFold(task.string("taskType"), "startStep") {
				point["stepType"] = "startStep"
			} else {
				point["stepType"] = "sleepStep"
				if skip := point.string("skip"); task.string("status") != "success" && strings.Contains(skip, ".") && controlVariable.MatchString(skip) {
					needsModel = true
				}
			}
			if point.string("stepName") == "" {
				point["stepName"] = ref["taskName"]
			}
			task["taskId"] = taskID
			plan.steps = append(plan.steps, deploymentStep{point: point, task: task})
		default:
			return nil, modelError("旧运行组包含需由原提供方恢复的步骤")
		}
	}
	if needsModel {
		plan.model, err = savedControlModel(ctx, tx, app, job)
		if err != nil {
			return nil, err
		}
	}
	return plan, nil
}

func saveGroupContinuation(ctx context.Context, tx *sql.Tx, app string, plan *deploymentJob, now string) error {
	if plan.job.string("status") == "success" {
		return nil
	}
	for _, step := range plan.steps {
		if step.child != nil {
			if err := saveGroupContinuation(ctx, tx, app, step.child, now); err != nil {
				return err
			}
			continue
		}
		task := step.task
		if task.string("status") == "success" {
			continue
		}
		message := step.message
		switch {
		case step.point["disable"] == true:
			message = "步骤已禁用，跳过"
		case step.skip:
			message = "skip=true,步骤跳过"
		case step.point.string("stepType") == "startStep":
			message = "发送启动命令"
		}
		if message == "" {
			return modelError("运行组等待步骤缺少启动确认")
		}
		if step.point.string("stepType") == "sleepStep" && step.point["skip"] != nil {
			if err := storeControlBody(task, step.point); err != nil {
				return err
			}
		}
		task["status"], task["startDate"], task["endDate"] = "success", now, now
		if err := saveDocument(ctx, tx, taskFamily, task.string("taskId"), task); err != nil {
			return err
		}
		logID := uuid()
		log := document{"logId": logID, "taskId": task["taskId"], "taskType": task["taskType"], "appId": app,
			"hostName": "local", "status": "success", "execResult": []document{{"time": now, "msg": message, "message": message, "status": "success"}}}
		if err := saveDocument(ctx, tx, taskLogFamily, logID, log); err != nil {
			return err
		}
	}
	plan.job["status"], plan.job["endDate"] = "success", now
	return saveDocument(ctx, tx, modelJobFamily, plan.job.string("jobId"), plan.job)
}

func resumeTrackedGroupMember(ctx context.Context, tx *sql.Tx, app string, job document) (document, error) {
	run, err := findRunForMember(ctx, tx, app, job)
	if err != nil {
		return nil, err
	}
	if run == nil || run.string("status") != "stop" && run.string("status") != "running" {
		return nil, modelError("无法唯一确认可重新关联的运行组")
	}
	for _, member := range run.objects("groupMembers") {
		if member.string("jobId") == job.string("jobId") || member.string("jobId") == "" &&
			member.string("jobName") != "" && member.string("jobName") == job.string("jobName") {
			member["jobId"], member["status"] = job["jobId"], "running"
			delete(member, "endTime")
		}
	}
	run["status"] = "running"
	delete(run, "stopScope")
	delete(run, "endTime")
	delete(run, "endDate")
	return run, saveDocument(ctx, tx, modelGroupJobFamily, run.string("id"), run)
}
