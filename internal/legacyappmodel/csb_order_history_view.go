package legacyappmodel

import (
	"context"
	"database/sql"
	"slices"
	"strconv"
)

func couldBeArchivedCSBCombination(order document) bool {
	return order.string("esImportSourceApp") != "" && (order.string("executor") == "" || order.string("executor") == csbResourceExecutor) && order.string("deployAppId") != "" && order.string("deployConfId") != ""
}

// The archive records the original summary, even when its listener missed
// the accepted job. Query-time evidence is never written back to this graph.
func publicOrderTasks(ctx context.Context, tx *sql.Tx, app string, order document) ([]document, error) {
	tasks, err := resourceTasks(ctx, tx, app, order.string("id"))
	if err != nil {
		return nil, err
	}
	if couldBeArchivedCSBCombination(order) {
		if err := reviewCSBCombination(ctx, tx, app, order, tasks); err != nil {
			return nil, err
		}
	}
	for i, step := range tasks {
		tasks[i] = withoutCSBDeploymentImportReference(step)
		delete(tasks[i], "execBody")
		if step.string("taskType") == e4xConfigTask || step.string("taskType") == "deployApp" && step.string("esImportSourceApp") != "" {
			delete(tasks[i], "macList")
		}
	}
	if order.string("executor") == csbAppExecutor {
		slices.SortStableFunc(tasks, func(a, b document) int {
			i, _ := strconv.Atoi(a.string("orderBy"))
			j, _ := strconv.Atoi(b.string("orderBy"))
			return i - j
		})
	}
	return tasks, nil
}

func reviewCSBCombination(ctx context.Context, tx *sql.Tx, app string, order document, tasks []document) error {
	var apps, computes []document
	hasCSB := order.string("executor") == csbResourceExecutor
	for _, step := range tasks {
		switch step.string("taskType") {
		case "createEC2":
			computes = append(computes, step)
			hasCSB = hasCSB || step.string("csbOrderReceipt") != ""
		case "deployApp":
			apps = append(apps, step)
			hasCSB = hasCSB || step.string(historicalCSBDeployCandidate) != ""
		}
	}
	if !hasCSB {
		return nil
	}
	var job document
	var err error
	if len(apps) == 1 {
		job, err = historicalCSBDeploymentJob(ctx, tx, app, order, apps[0])
		if err != nil {
			return err
		}
	}
	status := "unconfirmed"
	if job != nil {
		switch job.string("status") {
		case "create", "running", "success", "fail", "timeout", "stop":
			status = job.string("status")
		}
	}
	for _, step := range apps {
		step["historicalRecordedStatus"] = step["status"]
		step["historicalCSBDeployment"] = true
		step["status"] = status
		delete(step, "execResult")
		if job != nil {
			step["execResult"] = map[string]any{"jobId": job["jobId"]}
		}
	}
	order["historicalDeploymentStatus"] = status
	recorded := order.string("status")
	order["historicalRecordedStatus"] = recorded
	if recorded == "stop" && order.string("stopScope") == "scheduler" {
		return nil
	}
	// A definitive failed computation can end the order before application
	// admission. Seeing a successful computation alone cannot finish it.
	if len(computes) == 1 && (computes[0].string("status") == "fail" || computes[0].string("status") == "timeout") {
		order["status"] = computes[0]["status"]
		return nil
	}
	switch status {
	case "fail", "timeout", "stop":
		order["status"] = status
	case "create", "running":
		order["status"] = "running"
	case "success":
		complete := len(computes) == 1 && computes[0].string("status") == "success" && recorded == "success"
		for _, step := range tasks {
			if step.string("taskType") != csbReportKind && step.string("status") != "success" {
				complete = false
			}
		}
		if !complete {
			order["status"] = "unconfirmed"
		}
	default:
		order["status"] = "unconfirmed"
	}
	return nil
}
