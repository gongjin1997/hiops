package stack

import (
	"hiops/internal/deploy/contract"
	"slices"
)

type ModelStackOrigin struct {
	App, Actor, Job, Task, Model string
}

func (o ModelStackOrigin) groupID() string {
	return contract.ResourceNetworkID("model-stack-group-v1", o.App, o.Job, o.Task)[:32]
}

func (o ModelStackOrigin) owns(d contract.Document) bool {
	return o.App != "" && o.Actor != "" && o.Job != "" && o.Task != "" && o.Model != "" &&
		d.String("appId") == o.App && d.String("createBy") == o.Actor && d.String("appModelId") == o.Model &&
		d.String("modelJobId") == o.Job && d.String("modelTaskId") == o.Task
}

// createdByTask reports whether the run has the stack creation task id.
func createdByTask(run contract.Document, id string) bool {
	return slices.ContainsFunc(run.Objects("taskList"), func(task contract.Document) bool {
		return task.String("taskId") == id && task.String("taskType") == contract.CatalogStepType
	})
}
