package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

func resourceTemplateSteps(ctx context.Context, tx *sql.Tx, app, id string, ancestors map[string]bool, count *int) ([]document, error) {
	if ancestors[id] || len(ancestors) >= 30 || *count >= 1000 {
		return nil, modelError("资源部署模板包含循环或步骤超过限制")
	}
	model, err := findDocument(ctx, tx, modelFamily, id, "amId", app, true)
	if errors.Is(err, sql.ErrNoRows) {
		return []document{}, nil
	}
	if err != nil {
		return nil, err
	}
	ancestors[id] = true
	defer delete(ancestors, id)
	children := []document{}
	for offset, step := range model.objects("steps") {
		if step == nil {
			continue
		}
		if *count >= 1000 {
			return nil, modelError("资源部署模板步骤超过限制")
		}
		*count = *count + 1
		name, kind := step.string("stepName"), step.string("stepType")
		// The old endpoint gave every planned step a display ID. Derive one
		// from its position so the original tree can retain selection on refresh.
		identifier := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s:%d", id, offset))))
		data := document{"taskId": identifier[:32], "taskName": name, "taskType": kind, "status": "create"}
		copyResourceStepFields(data, step, kind)
		branch := document{"type": kind, "label": name, "data": data}
		copyResourceTaskDisplay(branch, data)
		if kind == "app" && step.string("amId") != "" {
			descendants, err := resourceTemplateSteps(ctx, tx, app, step.string("amId"), ancestors, count)
			if err != nil {
				return nil, err
			}
			branch["children"] = descendants
		}
		children = append(children, branch)
	}
	return children, nil
}

func resourceJobSteps(ctx context.Context, tx *sql.Tx, app string, job document, ancestors map[string]bool, count *int) ([]document, error) {
	jobID := job.string("jobId")
	if jobID == "" || ancestors[jobID] || len(ancestors) >= 30 || *count >= 1000 {
		return nil, modelError("资源部署作业包含循环或步骤超过限制")
	}
	ancestors[jobID] = true
	defer delete(ancestors, jobID)
	children := []document{}
	for _, ref := range job.objects("taskList") {
		if ref == nil {
			continue
		}
		if *count >= 1000 {
			return nil, modelError("资源部署作业步骤超过限制")
		}
		*count = *count + 1
		taskID, kind, name := ref.string("taskId"), ref.string("taskType"), ref.string("taskName")
		data := document{"taskId": taskID, "taskType": kind, "taskName": name}
		branch := document{"type": kind, "label": name, "data": data}
		switch strings.ToLower(kind) {
		case "app", "common":
			child, err := findDocument(ctx, tx, modelJobFamily, taskID, "jobId", app, false)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if child != nil && child.string("parentId") == jobID {
				descendants, err := resourceJobSteps(ctx, tx, app, child, ancestors, count)
				if err != nil {
					return nil, err
				}
				branch["children"], data["status"] = descendants, child["status"]
			}
		default:
			task, err := readResourceJobTask(ctx, tx, app, jobID, taskID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if task != nil {
				for _, key := range []string{"status", "startDate", "endDate", "createDate"} {
					if value, ok := task[key]; ok {
						data[key] = value
					}
				}
				if name == "" {
					name = task.string("taskName")
					data["taskName"], branch["label"] = name, name
				}
				exec := objectField(task, "execBody")
				if exec == nil {
					exec, _ = decodeDocument([]byte(task.string("execBody")))
				}
				copyResourceStepFields(data, exec, kind)
				if kind == "sleepStep" {
					if tree, err := resourceWaitingLogs(ctx, tx, app, job, data); err != nil {
						return nil, err
					} else if tree != nil {
						ids := make([]string, 0, len(tree))
						for _, dep := range tree {
							ids = append(ids, dep.string("jobId"))
						}
						branch["dependJobs"] = tree
						branch["startAmId"] = strings.Join(ids, ",")
					}
				}
			}
		}
		// Several 1.9.13.296 task consumers use the direct fields.
		copyResourceTaskDisplay(branch, data)
		children = append(children, branch)
	}
	return children, nil
}

func readResourceJobTask(ctx context.Context, tx *sql.Tx, app, jobID, taskID string) (document, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc
WHERE family='dp_appmodel_task_t' AND id=$1 AND payload->>'jobId'=$2
 AND (payload->>'appId' IS NULL OR payload->>'appId'=$3)`, taskID, jobID, app).Scan(&raw)
	if err != nil {
		return nil, err
	}
	return decodeDocument(raw)
}

func copyResourceStepFields(dst, source document, kind string) {
	switch kind {
	case "sleepStep":
		for _, key := range []string{"startAmId", "startName"} {
			if value := source.string(key); value != "" {
				dst[key] = value
			}
		}
		if name := source.string("amName"); name != "" {
			dst["startAmName"] = name
		}
	case "createHedsEC2":
		if value, ok := source["isE4X"]; ok {
			dst["isE4X"] = value
		}
	}
}

func resourceWaitingLogs(ctx context.Context, tx *sql.Tx, app string, job, step document) ([]document, error) {
	group, model := job.string("groupId"), step.string("startAmId")
	if group == "" || model == "" {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,jsonb_build_object('jobName',payload->'jobName','status',payload->'status',
 'amName',payload->'amName', 'amId',payload->'amId') FROM liveops_deployment_doc
WHERE family='dp_appmodel_job_t' AND payload->>'appId'=$1
 AND payload->>'groupId'=$2 AND payload->>'amId'=$3
 ORDER BY seq LIMIT 100`, app, group, model)
	if err != nil {
		return nil, err
	}
	return readDocuments(rows, "jobId")
}

func copyResourceTaskDisplay(branch, data document) {
	for _, key := range []string{"taskId", "taskName", "taskType", "status", "startAmId", "startAmName", "startName"} {
		if _, exists := branch[key]; exists {
			continue
		}
		if value, ok := data[key]; ok {
			branch[key] = value
		}
	}
}

func resourceE4xChoice(children []document) string {
	choice := ""
	for _, child := range children {
		if child.string("taskType") == "createHedsEC2" {
			choice = objectField(child, "data").string("isE4X")
		}
	}
	return choice
}
