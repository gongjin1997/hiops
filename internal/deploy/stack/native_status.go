package stack

import (
	"hiops/internal/deploy/contract"
)

func stackStatusCommand(stack, command contract.Document) bool {
	o := ModelStackOrigin{App: stack.String("appId"), Actor: stack.String("createBy"), Job: stack.String("modelJobId"),
		Task: stack.String("modelTaskId"), Model: stack.String("appModelId")}
	hostLog, group := stack.String("modelHostLogId"), stack.String("modelGroupId")
	return o.owns(stack) && hostLog != "" && group == o.groupID() &&
		stack.String("stackId") == contract.ResourceNetworkID("model-stack-host-v1", group, hostLog)[:32] &&
		command.String("name") == CatalogStatusName && command.String("type") == "script" &&
		command["script"] == "" && command.String("builtin") == CatalogStatusBuiltin
}
