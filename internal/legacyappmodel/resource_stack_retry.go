package legacyappmodel

import (
	"context"
	"database/sql"
)

func (s service) retryLocalResourceStack(ctx context.Context, tx *sql.Tx, app, actor, stackID string, stack document) (reply, error) {
	if stack.string("executor") != "local-control" || stack.string("providerJobId") != "" {
		return reply{}, modelError("资源重试需要原执行提供方接受请求")
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM liveops_deployment_doc
WHERE family='op_service_task_t' AND payload->>'opsId'=$1
 AND (payload->>'appId' IS NULL OR payload->>'appId'=$2)
 AND lower(coalesce(payload->>'status','')) IN ('fail','timeout','stop')
 ORDER BY seq LIMIT 1001 FOR UPDATE`, stackID, app)
	if err != nil {
		return reply{}, err
	}
	tasks, err := readDocuments(rows, "taskId")
	if err != nil {
		return reply{}, err
	}
	if len(tasks) == 0 {
		return reply{}, modelError("资源重试需要原执行提供方接受请求")
	}
	if len(tasks) > 1000 {
		return reply{}, modelError("待重试资源任务超过数量限制")
	}
	execution := make([]document, len(tasks))
	for i, task := range tasks {
		if task.string("executor") != "local-control" || task.string("taskType") != "deployApp" || task.string("providerJobId") != "" {
			return reply{}, modelError("资源重试需要原执行提供方接受请求")
		}
		execution[i], err = readResourceExecution(task)
		if err != nil {
			return reply{}, err
		}
	}
	jobs := make([]string, 0, len(tasks))
	for i, task := range tasks {
		result, err := s.retryLocalInitDeployment(ctx, tx, app, actor, ResourceStackPrefix+"/modifyStatckStatus", task.string("taskId"), stackID, task, stack, execution[i])
		if err != nil {
			return reply{}, err
		}
		jobs = append(jobs, result.Fields.string("jobId"))
	}
	return reply{Code: "200", Fields: document{"jobIds": jobs}}, nil
}

// Historical resource task records store their execution body as either an
// object or a JSON-encoded string.
func readResourceExecution(task document) (document, error) {
	switch value := task["execBody"].(type) {
	case map[string]any:
		return document(value), nil
	case string:
		if value == "" || value == "-" {
			return nil, nil
		}
		body, err := decodeDocument([]byte(value))
		if err != nil {
			return nil, modelError("初始化任务执行记录无效，无法确认执行方")
		}
		return body, nil
	case nil:
		return nil, nil
	default:
		return nil, modelError("初始化任务执行记录无效，无法确认执行方")
	}
}
