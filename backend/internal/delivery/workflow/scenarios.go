package workflow

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// commandAllowedStatuses is the SINGLE centralized state-transition table for all
// Track-2 delivery workflow commands (B06). Every mutating command validates its
// starting state against this table under a FOR UPDATE row lock.
var commandAllowedStatuses = map[string]map[string]bool{
	"plan":    {StatusDraft: true, StatusPlanned: true},
	"start":   {StatusPlanned: true, StatusFailed: true, StatusStopped: true},
	"retry":   {StatusFailed: true, StatusStopped: true, StatusPendingAcceptance: true},
	"skip":    {StatusPlanned: true, StatusStopped: true, StatusFailed: true, StatusPendingAcceptance: true},
	"waive":   {StatusPlanned: true, StatusStopped: true, StatusFailed: true, StatusVerifyFailed: true, StatusPendingAcceptance: true},
	"verify":  {StatusPlanned: true, StatusPendingAcceptance: true, StatusVerifyFailed: true, StatusFailed: true, StatusStopped: true},
	"abandon": {StatusDraft: true, StatusPlanned: true, StatusStopped: true, StatusVerifyFailed: true, StatusPendingAcceptance: true, StatusFailed: true},
	"accept":  {StatusPendingAcceptance: true, StatusPlanned: true, StatusFailed: true},
	"replan":  {StatusPlanned: true, StatusFailed: true, StatusStopped: true},
	"stop":    {StatusRunning: true, StatusVerifying: true},
}

var commandChineseLabel = map[string]string{
	"plan":    "生成计划",
	"start":   "开始执行",
	"retry":   "重试失败项",
	"skip":    "跳过计划项",
	"waive":   "豁免计划项",
	"verify":  "执行调测",
	"abandon": "放弃工程",
	"accept":  "验收工程",
	"replan":  "重新规划",
	"stop":    "停止执行",
}

// ValidateProjectCommandState checks whether command is allowed in the project's
// current status and freeze state, returning a 409 GateError when disallowed (B06).
func ValidateProjectCommandState(command, status string, planFrozen bool) error {
	if command == "plan" && planFrozen {
		return &GateError{
			Status:  http.StatusConflict,
			Message: "交付计划已冻结，不能重新生成计划",
			Violations: []httpx.GateViolation{{
				Code:    "plan_frozen",
				Message: "计划已冻结或已启动执行，请使用重新规划或新建工程",
			}},
		}
	}
	allowed, ok := commandAllowedStatuses[command]
	if !ok {
		return &GateError{
			Status:  http.StatusBadRequest,
			Message: fmt.Sprintf("未知交付工程命令: %s", command),
		}
	}
	if !allowed[status] {
		label := commandChineseLabel[command]
		if label == "" {
			label = command
		}
		code := "invalid_project_state"
		if status == StatusRunning {
			code = "execution_in_flight"
		} else if status == StatusAccepted || status == StatusAbandoned {
			code = "project_finished"
		}
		return &GateError{
			Status:  http.StatusConflict,
			Message: fmt.Sprintf("工程当前处于“%s”状态，不允许执行“%s”", status, label),
			Violations: []httpx.GateViolation{{
				Code:    code,
				Message: fmt.Sprintf("当前状态（%s）不支持%s操作", status, label),
			}},
		}
	}
	return nil
}

func scenarioStep(key, label, description string, children ...StepTemplate) StepTemplate {
	return StepTemplate{Key: key, Label: label, Description: description, Children: children}
}

// 场景定义决定创建页的阶段预览、工程进度和详情页的步骤树。
var scenarioRegistry = []ScenarioDefinition{
	{
		Code:            ScenarioDeploy,
		RequiresVersion: true,
		Label:           "全量部署",
		Description:     "基于产品版本与部署规划，按向导完成新站点的全量部署与验收",
		Steps: []StepTemplate{
			scenarioStep("scene_confirm", "场景确认", "选择本次部署的服务，生成可预览的部署计划"),
			scenarioStep("prepare", "部署前准备", "核对版本制品与自动登记脚本、工程参数取值与现场预检结果",
				scenarioStep("version_scripts", "脚本登记与制品核对", "版本脚本在引入与规划时自动登记并同步至节点，核对制品摘要与脚本清单"),
				scenarioStep("site_plan_params", "现场规划与参数确认", "核对服务到主机映射、实例规格与必填参数取值"),
				scenarioStep("precheck", "部署前检查", "逐主机检查接入和在线、端口冲突、数据库连通性与证书有效期"),
			),
			scenarioStep("execute", "部署与调测", "在统一执行内核上按依赖图或 M1→M2→M3 顺序执行部署，并运行服务检查",
				scenarioStep("deploy_run", "分层服务部署", "按版本依赖或 M1/M2 串行失败即停、M3 并行策略执行部署"),
				scenarioStep("verify", "服务全量调测", "执行版本与环境定义的服务健康检查项"),
			),
			scenarioStep("accept", "验收", "汇总计划项执行结果、检查结果与豁免依据，由后端校验门控并固化不可变验收报告"),
		},
	},
	{
		Code:            ScenarioUpgrade,
		RequiresVersion: true,
		Label:           "补丁升级",
		Description:     "基于现网台账与目标版本差异，仅升级发生变化的服务（可选强制重装）",
		Steps: []StepTemplate{
			scenarioStep("scene_confirm", "场景确认", "对比现网台账与目标版本差异，生成最小变更升级计划"),
			scenarioStep("prepare", "升级前准备", "核对版本新增/变更脚本自动登记结果，补齐新增参数并执行升级前预检",
				scenarioStep("version_scripts", "增量脚本登记", "摘要不变的脚本自动沿用，新增或变更脚本随版本自动登记"),
				scenarioStep("site_plan_params", "新增参数确认", "补齐目标版本新增必填参数并核对运行中规格"),
				scenarioStep("precheck", "升级前检查", "核验升级目标主机在线、连通性与版本差异"),
			),
			scenarioStep("execute", "升级与调测", "仅对发生变化的服务执行升级部署并验证服务健康",
				scenarioStep("deploy_run", "服务升级部署", "按依赖顺序执行变更服务的升级"),
				scenarioStep("verify", "服务调测", "验证已升级服务的运行状态"),
			),
			scenarioStep("accept", "验收", "固化不可变升级验收报告并核对现网台账版本更新"),
		},
	},
	{
		Code:        ScenarioScaleOut,
		Label:       "规格扩容",
		Description: "依据部署规划与现网台账差异，仅在新增主机或变更容器副本规格上执行扩容",
		Steps: []StepTemplate{
			scenarioStep("scene_confirm", "场景确认", "识别部署规划中新增的主机或调整后的容器副本规格"),
			scenarioStep("prepare", "扩容前准备", "核对现网台账运行中规格、确认扩容模板与新节点预检",
				scenarioStep("site_plan_params", "规格与新增主机确认", "对比现网台账运行中规格与目标规划"),
				scenarioStep("precheck", "扩容前检查", "检查新增主机的接入、在线和连通性"),
			),
			scenarioStep("execute", "执行与调测", "仅在新增节点/变更容器副本上执行扩容并运行服务调测",
				scenarioStep("deploy_run", "服务扩容部署", "在新增主机或容器集群上执行扩容"),
				scenarioStep("verify", "服务调测", "检查扩容后服务实例健康状态"),
			),
			scenarioStep("accept", "验收", "生成不可变扩容验收报告并确认现网台账包含新实例"),
		},
	},
	{
		Code:        ScenarioDialingTest,
		Label:       "服务调测",
		Description: "不执行安装或升级，快速校验现网各服务实例的健康检查项",
		Steps: []StepTemplate{
			scenarioStep("scene_confirm", "场景确认", "选择需要调测的服务并生成仅检查计划"),
			scenarioStep("execute", "服务调测", "批量执行所有选定服务的健康检查项"),
			scenarioStep("accept", "验收", "汇总调测通过率与豁免项，生成调测验收报告"),
		},
	},
	{
		Code:        ScenarioRollback,
		Label:       "回滚",
		Description: "把服务实例回退到现网台账中记录的上一个已运行版本并重新验证",
		Steps: []StepTemplate{
			scenarioStep("scene_confirm", "场景确认", "从现网台账读取每个服务实例当前版本与上一版本，生成回滚计划"),
			scenarioStep("prepare", "回滚前检查", "验证上一版本脚本登记与目标节点在线可用性"),
			scenarioStep("execute", "回滚与调测", "按依赖逆序/版本策略回退服务版本，随后运行服务调测",
				scenarioStep("deploy_run", "服务回滚部署", "按上一版本模板与制品执行回滚"),
				scenarioStep("verify", "服务调测", "验证回滚后的服务健康状态"),
			),
			scenarioStep("accept", "验收", "核对现网台账已回到上一版本并固化回滚验收报告"),
		},
	},
}

var scenarioRegistryMap = func() map[string]ScenarioDefinition {
	m := make(map[string]ScenarioDefinition, len(scenarioRegistry))
	for _, def := range scenarioRegistry {
		m[def.Code] = def
	}
	return m
}()

// ListScenarios returns all registered delivery scenario definitions.
func ListScenarios() []ScenarioDefinition {
	out := make([]ScenarioDefinition, len(scenarioRegistry))
	copy(out, scenarioRegistry)
	return out
}

// GetScenarioDefinition returns one registered scenario definition.
func GetScenarioDefinition(code string) (ScenarioDefinition, bool) {
	def, ok := scenarioRegistryMap[code]
	return def, ok
}

// 已验收的工程显示最后一个阶段。其余工程按实际步骤定位，包括停止和放弃后的工程。
func (d ScenarioDefinition) stageFor(step string, accepted bool) (int, string) {
	if accepted && len(d.Steps) > 0 {
		return len(d.Steps), d.Steps[len(d.Steps)-1].Label
	}
	for i, stage := range d.Steps {
		if stage.contains(step) {
			return i + 1, stage.Label
		}
	}
	return 0, ""
}

func (t StepTemplate) contains(key string) bool {
	return t.Key == key || slices.ContainsFunc(t.Children, func(c StepTemplate) bool { return c.contains(key) })
}

// EvalContext supplies live backend evidence used to compute step-tree status & gates.
type EvalContext struct {
	Project        Project
	PlanItems      []PlanItem
	Summary        ProjectSummary
	PrecheckOK     bool
	precheckPassed map[string]bool
	PrecheckReason string
	ParamsValid    bool
	// StopReason is the reason recorded when an operator stopped the run; shown
	// on the page so a stopped project says why it stopped.
	StopReason string
}

func (sum ProjectSummary) hasExecutionBlocker() bool {
	return sum.UnconfirmedItems > 0 || sum.FailedItems > 0 || sum.CancelledItems > 0
}

func (sum ProjectSummary) deploymentComplete() bool {
	return sum.RunningItems == 0 && !sum.hasExecutionBlocker() &&
		sum.SucceededItems+sum.WaivedItems == sum.ExecutableItems
}

func (sum ProjectSummary) executionBlocker(items []PlanItem) string {
	var reasons []string
	if sum.UnconfirmedItems > 0 {
		reasons = append(reasons, fmt.Sprintf("%d 项待核对", sum.UnconfirmedItems))
	}
	if sum.FailedItems > 0 {
		reasons = append(reasons, fmt.Sprintf("%d 项失败", sum.FailedItems))
	}
	if sum.CancelledItems > 0 {
		reasons = append(reasons, fmt.Sprintf("%d 项已取消", sum.CancelledItems))
	}
	hint := "请重试或带理由豁免"
	switch {
	case sum.UnconfirmedItems > 0:
		hint = "请先核对执行结果"
	case sum.CancelledItems > 0:
		hint = "请重试或核实后跳过"
	}
	return withDetail("存在 "+strings.Join(reasons, "、")+"，"+hint, firstExecFailure(items))
}

func (ec EvalContext) blockExecution(node *StepNode) {
	node.Status = StepStatusBlocked
	if ec.Summary.FailedItems > 0 {
		node.Status = StepStatusFailed
	}
	node.GateReason = prefixStopped(ec, ec.Summary.executionBlocker(ec.PlanItems))
}

// Reconcile unknown outcomes first. Prefer the original failure to
// downstream cancellations, then the earliest item in plan order.
func firstExecFailure(items []PlanItem) string {
	var first *PlanItem
	var best int
	for i := range items {
		it := &items[i]
		if it.Waived || it.Action == ActionSkip || it.Action == ActionCheck {
			continue
		}
		var priority int
		switch it.ExecutionStatus {
		case execution.StatusUnconfirmed, execution.StatusManualIntervention:
			priority = 3
		case execution.StatusFailed:
			priority = 2
		case execution.StatusCancelled:
			priority = 1
		default:
			continue
		}
		if priority > best || (priority == best && it.Seq < first.Seq) {
			first, best = it, priority
		}
	}
	if first == nil {
		return ""
	}
	what := strings.TrimSpace(first.LastError)
	if what == "" {
		what = map[string]string{execution.StatusFailed: "执行失败", execution.StatusCancelled: "执行已取消", execution.StatusUnconfirmed: "结果待核对", execution.StatusManualIntervention: "需要人工处理"}[first.ExecutionStatus]
	}
	return serviceLabel(*first) + "：" + clipReason(what)
}

// firstCheckFailure names the earliest outstanding check failure.
func firstCheckFailure(items []PlanItem) string {
	var first *PlanItem
	for i := range items {
		it := &items[i]
		if it.Action == ActionSkip || it.CheckStatus != "failed" {
			continue
		}
		if first == nil || it.Seq < first.Seq {
			first = it
		}
	}
	if first == nil {
		return ""
	}
	return serviceLabel(*first) + "检查未通过"
}

func serviceLabel(it PlanItem) string {
	name := strings.TrimSpace(it.ServiceName)
	if name == "" {
		name = it.ID
	}
	if t := strings.TrimSpace(it.TargetKey); t != "" && t != name {
		return "服务「" + name + "」（" + t + "）"
	}
	return "服务「" + name + "」"
}

func clipReason(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= 120 {
		return s
	}
	return string([]rune(s)[:120]) + "…"
}

func withDetail(reason, detail string) string {
	if detail == "" {
		return reason
	}
	return reason + "。先看" + detail
}

func stoppedNote(ec EvalContext) string {
	if ec.Project.Status != StatusStopped {
		return ""
	}
	if r := strings.TrimSpace(ec.StopReason); r != "" {
		return "执行已停止（" + clipReason(r) + "）"
	}
	return "执行已停止"
}

func prefixStopped(ec EvalContext, reason string) string {
	if note := stoppedNote(ec); note != "" {
		return note + "。" + reason
	}
	return reason
}

const manualRemovalReason = "下线实例待人工确认，请核实后确认已下线"

func pendingRemoval(items []PlanItem) bool {
	return slices.ContainsFunc(items, func(it PlanItem) bool {
		return it.Action == ActionRemove && it.ExecutionStatus == ExecStatusPendingManualConfirm && !it.Waived
	})
}

// Only a child registered under this scenario can advance its parent.
// The request may name that parent or the actual child, never a sibling.
func nextProjectStep(steps []StepNode, current, expected string) (string, error) {
	for i, node := range steps {
		if node.Key != current && !slices.ContainsFunc(node.Children, func(child StepNode) bool { return child.Key == current }) {
			continue
		}
		if expected != "" && expected != node.Key && expected != current {
			return "", &GateError{Status: http.StatusConflict, Message: "工程步骤已被其他操作改变，请刷新后再试"}
		}
		if i+1 == len(steps) {
			return "", &GateError{Status: http.StatusConflict, Message: "工程已到最后一步，不能继续推进"}
		}
		if !node.GateSatisfied {
			return "", &GateError{
				Status: http.StatusUnprocessableEntity, Message: "当前步骤门控未满足，不能进入下一步",
				Violations: []httpx.GateViolation{{Code: "step_gate_blocked", Message: node.GateReason}},
			}
		}
		return steps[i+1].Key, nil
	}
	return "", &GateError{Status: http.StatusConflict, Message: "当前步骤不属于工程场景，请刷新后再试"}
}

// EvaluateStepTree evaluates the scenario's step tree purely from backend evidence.
func EvaluateStepTree(ec EvalContext) []StepNode {
	def, ok := scenarioRegistryMap[ec.Project.Scenario]
	if !ok {
		return nil
	}
	return evalStepTemplates(def.Steps, ec)
}

func evalStepTemplates(tpls []StepTemplate, ec EvalContext) []StepNode {
	nodes := make([]StepNode, 0, len(tpls))
	for _, tpl := range tpls {
		node := StepNode{
			Key:         tpl.Key,
			Label:       tpl.Label,
			Description: tpl.Description,
			Status:      StepStatusPending,
		}
		if len(tpl.Children) > 0 {
			node.Children = evalStepTemplates(tpl.Children, ec)
		}
		applyStepEvaluation(&node, ec)
		nodes = append(nodes, node)
	}
	return nodes
}

const failedVerification = "本轮服务调测未成功结束，请重新调测"

func (ec EvalContext) verificationFailure() string {
	if ec.Summary.ChecksPending > 0 {
		return "服务检查结果不完整，请重新调测"
	}
	return failedVerification
}

// Both a deployment's verification step and standalone dialing use the
// current check results. A settled failure must not mask pending receipts.
func (ec EvalContext) evaluateChecks(node *StepNode, hasPlan, checksDone bool) {
	active, waiting, failure := "服务健康检查正在内核中异步执行", "请先执行服务调测检查", "存在 %d 项服务检查失败"
	if ec.Project.Scenario == ScenarioDialingTest {
		active, waiting, failure = "服务调测正在内核中执行", "尚未执行服务调测", "存在 %d 项调测失败"
	}
	switch {
	case ec.Project.Status == StatusVerifying:
		node.Status, node.GateReason = StepStatusActive, active
	case missingExecutionSnapshot(ec.Project, ec.PlanItems):
		node.Status, node.GateReason = StepStatusBlocked, missingVerificationSnapshot
	case ec.Summary.ChecksFailed > 0:
		node.Status = StepStatusFailed
		node.GateReason = withDetail(fmt.Sprintf(failure, ec.Summary.ChecksFailed), firstCheckFailure(ec.PlanItems))
	case ec.Project.Status == StatusVerifyFailed:
		node.Status, node.GateReason = StepStatusFailed, ec.verificationFailure()
	case checksDone && hasPlan && ec.Summary.ChecksSkipped == len(ec.PlanItems):
		node.Status, node.GateSatisfied = StepStatusSkipped, true
	case checksDone && hasPlan && (ec.Summary.ChecksPassed > 0 || ec.Summary.ChecksUnconfig > 0 || ec.Summary.ChecksWaived > 0):
		node.Status, node.GateSatisfied = StepStatusDone, true
	default:
		node.Status, node.GateReason = StepStatusPending, waiting
	}
}

func applyStepEvaluation(node *StepNode, ec EvalContext) {
	hasPlan := len(ec.PlanItems) > 0 && ec.Project.PlanDigest != ""
	precheckOK := ec.Project.Scenario == ScenarioDialingTest || ec.PrecheckOK
	execDone := ec.Summary.deploymentComplete()
	checksDone := ec.Summary.ChecksFailed == 0 && ec.Summary.ChecksPending == 0 && ec.Project.Status != StatusVerifyFailed
	if ec.Project.Status == StatusAccepted {
		node.Status, node.GateSatisfied = StepStatusDone, true
		if ec.Project.Scenario == ScenarioRollback && ec.Summary.SucceededItems == 0 && node.Key != "scene_confirm" && node.Key != "accept" {
			node.Status = StepStatusSkipped
		} else if node.Key == "deploy_run" && ec.Summary.ExecutableItems == 0 && hasPlan {
			node.Status = StepStatusSkipped
		}
		return
	}
	if ec.Project.Status == StatusAbandoned {
		switch node.Key {
		case "scene_confirm":
			if hasPlan {
				node.Status, node.GateSatisfied = StepStatusDone, true
			} else {
				node.Status, node.GateSatisfied, node.GateReason = StepStatusSkipped, false, "工程已放弃"
			}
			return
		case "version_scripts":
			if hasPlan {
				node.Status, node.GateSatisfied = StepStatusDone, true
			} else {
				node.Status, node.GateSatisfied, node.GateReason = StepStatusSkipped, false, "工程已放弃"
			}
			return
		case "site_plan_params", "precheck", "prepare":
			if ec.Project.PlanFrozen {
				node.Status, node.GateSatisfied = StepStatusDone, true
			} else {
				node.Status, node.GateSatisfied, node.GateReason = StepStatusSkipped, false, "工程已放弃"
			}
			return
		case "accept":
			node.Status, node.GateSatisfied, node.GateReason = StepStatusSkipped, false, "工程已放弃"
			return
		}
	}

	switch node.Key {
	case "scene_confirm":
		if hasPlan {
			node.Status = StepStatusDone
			node.GateSatisfied = true
		} else {
			node.Status = StepStatusActive
			node.GateSatisfied = false
			node.GateReason = "请先生成并预览交付计划"
		}
	case "version_scripts":
		node.Status = StepStatusDone
		node.GateSatisfied = true
	case "site_plan_params":
		if ec.ParamsValid {
			node.Status = StepStatusDone
			node.GateSatisfied = true
		} else {
			node.Status = StepStatusBlocked
			node.GateSatisfied = false
			node.GateReason = "存在必填参数缺失或类型校验不通过"
		}
	case "precheck":
		if precheckOK {
			node.Status = StepStatusDone
			node.GateSatisfied = true
		} else if ec.PrecheckReason != "" {
			node.Status = StepStatusBlocked
			node.GateReason = ec.PrecheckReason
		} else {
			node.Status = StepStatusPending
			node.GateSatisfied = false
			node.GateReason = "尚未执行部署前预检"
		}
	case "prepare":
		if hasPlan && ec.ParamsValid && precheckOK {
			node.Status = StepStatusDone
			node.GateSatisfied = true
		} else if !hasPlan {
			node.Status = StepStatusPending
			node.GateSatisfied = false
			node.GateReason = "需先完成场景确认与计划生成"
		} else {
			node.Status = StepStatusActive
			node.GateSatisfied = false
			switch {
			case ec.PrecheckReason != "":
				node.GateReason = ec.PrecheckReason
			case !ec.ParamsValid:
				node.GateReason = "现场参数校验未通过"
			default:
				node.GateReason = "部署前预检尚未通过"
			}
		}
	case "deploy_run":
		switch {
		case ec.Summary.RunningItems > 0:
			node.Status = StepStatusActive
			node.GateReason = fmt.Sprintf("仍有 %d 个服务实例在执行中", ec.Summary.RunningItems)
		case ec.Summary.hasExecutionBlocker():
			ec.blockExecution(node)
		case pendingRemoval(ec.PlanItems):
			node.Status = StepStatusActive
			node.GateReason = manualRemovalReason
		case ec.Summary.ExecutableItems > 0 && execDone:
			node.Status = StepStatusDone
			node.GateSatisfied = true
		case ec.Summary.ExecutableItems == 0 && hasPlan:
			node.Status = StepStatusSkipped
			node.GateSatisfied = true
		default:
			node.Status = StepStatusPending
			node.GateReason = "尚未启动服务部署执行"
		}
	case "verify":
		ec.evaluateChecks(node, hasPlan, checksDone)
	case "execute":
		if ec.Project.Scenario == ScenarioDialingTest {
			ec.evaluateChecks(node, hasPlan, checksDone)
		} else if ec.Project.Status == StatusVerifying {
			node.Status = StepStatusActive
			node.GateReason = "服务验证进行中"
		} else if execDone && checksDone && hasPlan && missingExecutionSnapshot(ec.Project, ec.PlanItems) {
			node.Status, node.GateReason = StepStatusBlocked, missingVerificationSnapshot
		} else if execDone && checksDone && hasPlan {
			node.Status = StepStatusDone
			node.GateSatisfied = true
		} else if ec.Summary.RunningItems > 0 {
			node.Status = StepStatusActive
			node.GateReason = "服务部署或调测进行中"
		} else if ec.Summary.hasExecutionBlocker() {
			ec.blockExecution(node)
		} else if ec.Summary.ChecksFailed > 0 {
			node.Status = StepStatusFailed
			node.GateReason = prefixStopped(ec, withDetail(fmt.Sprintf("存在 %d 项服务检查失败，请修复重测或带理由豁免", ec.Summary.ChecksFailed), firstCheckFailure(ec.PlanItems)))
		} else if ec.Project.Status == StatusVerifyFailed {
			node.Status, node.GateReason = StepStatusFailed, ec.verificationFailure()
		} else if pendingRemoval(ec.PlanItems) {
			node.Status = StepStatusActive
			node.GateReason = manualRemovalReason
		} else {
			node.Status = StepStatusPending
			node.GateReason = "等待启动部署与调测"
		}
	case "accept":
		switch ec.Project.Status {
		case StatusAccepted:
			node.Status = StepStatusDone
			node.GateSatisfied = true
		case StatusAbandoned:
			node.Status = StepStatusSkipped
			node.GateSatisfied = false
			node.GateReason = "工程已放弃"
		default:
			if ec.Summary.CanAccept {
				node.Status = StepStatusActive
				node.GateSatisfied = true
			} else {
				node.Status = StepStatusBlocked
				node.GateSatisfied = false
				node.GateReason = ec.Summary.AcceptBlocker
			}
		}
	}
	if ec.Project.Status == StatusAbandoned && (node.Status == StepStatusPending || node.Status == StepStatusActive) {
		node.Status = StepStatusSkipped
		node.GateSatisfied = false
		node.GateReason = "工程已放弃"
	}
}
