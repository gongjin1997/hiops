package stack

import (
	"hiops/internal/deploy/contract"
)

type ModelStackOrigin struct {
	App, Actor, Job, Task, Model string
}

const CatalogStatusName = "状态检查"
const CatalogStatusBuiltin = "stack-status-v1"

func (o ModelStackOrigin) groupID() string {
	return contract.ResourceNetworkID("model-stack-group-v1", o.App, o.Job, o.Task)[:32]
}

func (o ModelStackOrigin) owns(d contract.Document) bool {
	return o.App != "" && o.Actor != "" && o.Job != "" && o.Task != "" && o.Model != "" &&
		d.String("appId") == o.App && d.String("createBy") == o.Actor && d.String("appModelId") == o.Model &&
		d.String("modelJobId") == o.Job && d.String("modelTaskId") == o.Task
}
