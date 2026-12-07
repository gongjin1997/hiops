package legacyappmodel

import (
	"context"
	"database/sql"
	"time"
)

func (s service) retryHWCResourceStack(ctx context.Context, tx *sql.Tx, app, actor, role string, stack document) (reply, error) {
	if actor == "" {
		return reply{}, modelError("无法识别资源订单重试操作人")
	}
	id := stack.string("id")
	var kind, phase string
	switch stack.string("providerPhase") {
	case "agent-failed":
		if role != "admin" {
			return reply{}, modelError("重试资源节点需要当前环境管理员权限")
		}
		if s.resourceAgent == nil {
			return reply{}, modelError("未配置资源节点操作")
		}
		kind, phase = "initAgent", "requires-agent"
	case "report-failed":
		if s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.HWCReportKey == "" {
			return reply{}, modelError("未配置开通服务订购回传")
		}
		kind, phase = "reportSubResult", "requires-report"
	case "deployment-blocked":
		kind, phase = "deployApp", "requires-deployment"
	default:
		return reply{}, modelError("资源栈当前阶段需由云提供方处理")
	}
	taskID := resourceNetworkID(id, kind)
	task, err := findDocument(ctx, tx, resourceTaskFamily, taskID, "taskId", app, false)
	if err != nil {
		return reply{}, err
	}
	if task.string("taskType") != kind || task.string("opsId") != id || task.string("status") != "fail" {
		return reply{}, modelError("资源栈任务当前不能重试")
	}
	if kind == "initAgent" {
		if err := retryResourceAgentNodes(task, actor, false); err != nil {
			return reply{}, err
		}
	}
	if kind == "reportSubResult" && (task.string("reportKey") == "" || objectField(task, "execBody") == nil) {
		return reply{}, modelError("资源栈缺少待重试的订购回传")
	}
	delete(task, "endTime")
	delete(stack, "endTime")
	task["status"], stack["status"] = "create", "running"
	task["lastUpdateBy"], stack["lastUpdateBy"] = actor, actor
	updateHWCComputeStage(stack, task, phase, "已提交资源栈任务重试")
	if err := persistHWCResourceDeployment(ctx, tx, stack, task); err != nil {
		return reply{}, err
	}
	return reply{Code: "200"}, nil
}

func retryResourceAgentNodes(task document, actor string, verifyOnly bool) error {
	nodes, err := resourceAgentNodes(task, nil, nil)
	if err != nil {
		return err
	}
	failed := false
	for i := range nodes {
		node := &nodes[i]
		if node.Phase != "fail" {
			continue
		}
		switch node.Status {
		case "failed", "expired", "succeeded":
			if node.Attempt >= 100 || node.Work == "" {
				return modelError("节点回执不满足重试条件")
			}
		default:
			return modelError("先核对节点绑定与未确认的节点作业")
		}
		failed = true
		// Check counters remain increasing across attempts so that a previous
		// status receipt cannot be reused by a second successful start.
		node.Attempt++
		node.Phase, node.Status, node.State, node.Work = "start", "retry", "", ""
		if verifyOnly {
			node.Phase = "verify"
			node.Check++
		}
		node.Actor = actor
	}
	if !failed {
		return modelError("资源栈缺少可重试的失败节点")
	}
	task["agentNodes"] = nodes
	task["retryAt"] = time.Now().Format(timeFormat)
	return nil
}
