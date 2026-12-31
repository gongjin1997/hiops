package workflow

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

func (s *Service) dispatchKernelRunTx(ctx context.Context, tx *sql.Tx, proj Project, execItems []PlanItem, in dispatchInputs, actorID string, ov ExecutionOverrides) (execution.Run, int, error) {
	if s.ExecutionService == nil {
		return execution.Run{}, 0, errors.New("未挂载统一执行内核服务")
	}
	pvCache, chains := in.versions, in.chains
	groups := GroupPlanItemsForExecution(execItems, proj.Scenario == ScenarioRollback)

	var stageRoot string
	budget := rolloutBudget{}
	steps := make([]execution.StepSpec, 0, len(groups)*2)
	indexes := make(map[string]version.DeploymentIndex, len(pvCache))

	for _, g := range groups {
		first := *g.Items[0]

		// resolvePlanScripts already read and locked all executable versions.
		// Do not borrow another connection while holding the project lock.
		pv, ok := pvCache[first.ToVersionID]
		if !ok {
			return execution.Run{}, 0, planChanged()
		}
		idx, ok := indexes[pv.ID]
		if !ok {
			var err error
			idx, err = version.IndexDeployment(pv.Services, pv.Artifacts)
			if err != nil {
				return execution.Run{}, 0, planChanged()
			}
			indexes[pv.ID] = idx
		}
		svcSpec := idx.Services[g.ServiceName]
		if svcSpec == nil || svcSpec.DeployTimeoutSeconds <= 0 {
			return execution.Run{}, 0, planChanged()
		}

		settings, err := svcSpec.Rollout()
		if err != nil {
			return execution.Run{}, 0, planChanged()
		}
		chain := chains[first.ID]
		if len(chain) > 0 {
			settings.DeployTimeoutSeconds = rollbackTimeout(chain)
		}
		roll := budget.plan(proj.Scenario, &first, len(g.Items), settings, ov)
		timeoutSec := roll.timeout
		deps := g.DependsOn
		stepType, inputObj, stepErr := buildStepSpecForItem(proj, first, pv, *svcSpec, chain)
		if stepErr != nil {
			return execution.Run{}, 0, &GateError{
				Status:  http.StatusUnprocessableEntity,
				Message: stepErr.Error(),
				Violations: []httpx.GateViolation{{
					Gate:    "deploy_mode",
					Code:    "DEPLOY_MODE_UNSUPPORTED",
					Message: stepErr.Error(),
					Target:  g.ServiceName,
				}},
			}
		}

		// Collect all unique target hosts in deterministic plan order for merged host steps (B11).
		groupHosts := make([]string, 0, len(g.Items))
		seenHost := make(map[string]bool, len(g.Items))
		for _, it := range g.Items {
			if !seenHost[it.TargetKey] {
				seenHost[it.TargetKey] = true
				groupHosts = append(groupHosts, it.TargetKey)
			}
		}

		// B02 Step 2 + B11 #5: For host script steps, stage each service artifact across ALL hosts
		// in ONE merged parallel sendArtifact step (BatchSize=0), then run the merged rolling script step.
		stepDeps := deps
		if stepType == "script" {
			if stageRoot == "" {
				if err := tx.QueryRowContext(ctx, `SELECT stage_root FROM env_environments WHERE id=$1`, proj.EnvID).Scan(&stageRoot); err != nil {
					return execution.Run{}, 0, planWriteError()
				}
				if !agentproto.ValidStageRoot(stageRoot) {
					return execution.Run{}, 0, &GateError{Status: http.StatusConflict, Message: "请先核对环境的制品暂存根目录"}
				}
			}
			inputObj["hosts"] = groupHosts
			sources := make(map[string]HostSource, len(g.Items))
			for _, it := range g.Items {
				sources[it.TargetKey] = it.hostSource()
			}
			inputObj["sources"] = sources
			artifactDir := path.Join(stageRoot, proj.Product, pv.Version, g.ServiceName)
			inputObj["artifactDir"] = artifactDir

			var artStepKeys []string
			for _, artRef := range svcSpec.ArtifactRefs {
				artStepKey := "artsvc:" + g.StepKey + ":" + artRef
				filename := idx.Filenames[artRef]
				in := ArtifactInput{
					VersionID: pv.ID, ArtifactID: artRef, Filename: filename, Product: proj.Product,
					Version: pv.Version, ServiceName: g.ServiceName, StageRoot: stageRoot, Timeout: timeoutSec,
				}
				if first.Action == ActionRemove {
					in.Action = "uninstall"
				}
				artInput, _ := json.Marshal(struct {
					ArtifactInput
					Hosts []string `json:"hosts"`
				}{in, groupHosts})
				artCancel := true
				steps = append(steps, execution.StepSpec{
					Key:          artStepKey,
					Name:         fmt.Sprintf("%s（%d 台）下发制品 %s", g.ServiceName, len(groupHosts), filename),
					ExecutorType: "sendArtifact",
					DependsOn:    deps,
					Input:        artInput,
					Policy: execution.StepPolicy{
						RetryCount:            svcSpec.FailurePolicy.RetryCount,
						RetryIntervalSeconds:  svcSpec.FailurePolicy.RetryIntervalSeconds,
						BatchSize:             0, // B11 #5: artifact staging runs in parallel across all hosts
						CancelOthersOnFailure: &artCancel,
						TimeoutSeconds:        timeoutSec + 60,
					},
				})
				artStepKeys = append(artStepKeys, artStepKey)
			}
			if len(artStepKeys) > 0 {
				stepDeps = artStepKeys
			}
		}

		title := fmt.Sprintf("%s [%s] (%s)", g.ServiceName, first.TargetKey, first.Action)
		if len(groupHosts) > 1 {
			title = fmt.Sprintf("%s（%d 台，%s）", g.ServiceName, len(groupHosts), first.Action)
		}
		serviceSteps, err := roll.compile(g.StepKey, title, stepType, stepDeps, inputObj, pv, svcSpec)
		if err != nil {
			return execution.Run{}, 0, err
		}
		steps = append(steps, serviceSteps...)
	}

	overallTimeout := ov.OverallTimeoutSeconds
	if overallTimeout <= 0 {
		overallTimeout = budget.seconds()
	}
	run, err := s.ExecutionService.CreateRunTx(ctx, tx, execution.CreateRunRequest{
		EnvID:             proj.EnvID,
		Kind:              execution.KindDeliveryPlan,
		DatabaseRevisions: in.registrations.Encode(),
		SourceRef:         proj.ID,
		Name:              fmt.Sprintf("%s (%s %s)", proj.Name, scenarioLabel(proj.Scenario), proj.TargetVersion),
		ServiceName:       proj.Product,
		Actor:             actorID,
		Steps:             steps,
		Policy:            execution.RunPolicy{OverallTimeoutSeconds: overallTimeout},
	})
	if err != nil {
		return execution.Run{}, 0, err
	}

	if err := proj.checkHostOwnersTx(ctx, tx, run.ID); err != nil {
		return execution.Run{}, 0, err
	}

	// Bind execution run & step IDs onto project and ALL plan items in each merged group inside the SAME tx (B06 / B11).
	stepIDByKey := make(map[string]string, len(run.Steps))
	for _, st := range run.Steps {
		stepIDByKey[st.StepKey] = st.ID
	}
	for _, group := range groups {
		stepID := stepIDByKey[group.StepKey]
		if stepID == "" {
			return execution.Run{}, 0, planWriteError()
		}
		for _, item := range group.Items {
			item.ExecutionStepID = stepID
		}
	}
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3, plan_digest=$4, plan_frozen=true, current_step='deploy_run', execution_run_id=$5, param_snapshot_id=$6, verify_run_id='', updated_at=now()
 WHERE environment_id=$1 AND id=$2`, proj.EnvID, proj.ID, StatusRunning, proj.PlanDigest, run.ID, proj.ParamSnapshotID); err != nil {
		return execution.Run{}, 0, err
	}
	if err := bindAttemptTx(ctx, tx, proj, run.ID, execItems, false); err != nil {
		return execution.Run{}, 0, err
	}
	return run, overallTimeout, nil
}

// 取得实例锁后再读一次，才能看见等待期间刚完成的其他交付。
func (p Project) checkHostOwnersTx(ctx context.Context, tx *sql.Tx, runID string) error {
	msg, err := site.LockedHostConflict(ctx, tx, p.EnvID, p.Product, runID)
	if msg != "" {
		return &GateError{Status: http.StatusConflict, Message: msg}
	}
	return err
}

// 首次下发、重试原任务、重建任务都从锁定的服务定义开始新的一次执行。
// 只清空本次目标的旧回执。复用任务时要求任务和步骤的绑定都没有改变。
func bindAttemptTx(ctx context.Context, tx *sql.Tx, p Project, runID string, items []PlanItem, reuse bool) error {
	ids, steps, checks := make(pq.StringArray, len(items)), make(pq.StringArray, len(items)), make(pq.StringArray, len(items))
	for i := range items {
		ids[i], steps[i], checks[i] = items[i].ID, items[i].ExecutionStepID, items[i].CheckStatus
	}
	return writePlanRows(ctx, tx, len(items), `UPDATE delivery_v2_plan_items AS item
 SET execution_id=$3, execution_step_id=link.step_id, param_snapshot_id=$8, execution_status='pending',
     check_status=link.check_state, check_details='{}', duration_ms=0,
     attempt_count=item.attempt_count+1, started_at=NULL, finished_at=NULL, last_error=''
 FROM unnest($4::text[], $5::text[], $6::text[]) AS link(item_id, step_id, check_state)
 WHERE item.environment_id=$1 AND item.project_id=$2 AND item.id=link.item_id
 AND (NOT $7 OR (item.execution_id=$3 AND item.execution_step_id=link.step_id AND item.param_snapshot_id=$8))`,
		p.EnvID, p.ID, runID, ids, steps, checks, reuse, p.ParamSnapshotID)
}

func buildStepSpecForItem(proj Project, it PlanItem, pv version.ProductVersion, svcSpec version.ServiceSpec, chain []SQLRollbackStep) (string, map[string]any, error) {
	timeoutSec := svcSpec.DeployTimeoutSeconds
	if it.TargetKind == "container" {
		if strings.TrimSpace(it.ManifestRevisionID) == "" {
			return "", nil, fmt.Errorf("容器服务 %s 缺少已绑定的环境容器清单修订（manifestRevisionId）", it.ServiceName)
		}
		return "containerDeploy", map[string]any{
			"product":               proj.Product,
			"serviceName":           it.ServiceName,
			"versionId":             it.ToVersionID,
			"version":               it.ToVersion,
			"manifestRevisionId":    it.ManifestRevisionID,
			"expectedRenderDigest":  it.RenderDigest,
			"replicas":              it.Replicas,
			"spec":                  it.Spec,
			"rolloutTimeoutSeconds": timeoutSec,
			"paramSnapshotId":       proj.ParamSnapshotID,
			"managedByWorkflow":     true,
		}, nil
	}
	if it.TargetKind == "database" {
		if it.Action == ActionRollback {
			if len(chain) == 0 {
				return "", nil, fmt.Errorf("服务 %s 缺少已校验的数据库回退链", it.ServiceName)
			}
			return "sqlTool", rollbackStepInput(proj, it, chain), nil
		}
		conn, ok := version.ResolveServiceConnection(pv, svcSpec)
		if !ok {
			return "", nil, fmt.Errorf("服务 %s 缺少数据库连接声明", it.ServiceName)
		}
		return "sqlTool", map[string]any{
			"envId":           proj.EnvID,
			"serviceName":     it.ServiceName,
			"versionId":       pv.ID,
			"sqlFile":         svcSpec.SQLFile,
			"sqlVersion":      svcSpec.SQLVersion,
			"timeoutSeconds":  timeoutSec,
			"paramSnapshotId": proj.ParamSnapshotID,
			"connection":      conn,
			"targetKey":       it.TargetKey,
		}, nil
	}
	// B03: Select action-specific script from product version (install/upgrade/rollback/uninstall with fallback).
	matchedScript := pv.ScriptForPlan(it.ServiceName, it.Action)
	if matchedScript != nil {
		return "script", map[string]any{
			"envId":           proj.EnvID,
			"serviceName":     it.ServiceName,
			"versionId":       pv.ID,
			"version":         it.ToVersion,
			"product":         proj.Product,
			"action":          version.PlanScriptAction(it.Action),
			"scriptName":      matchedScript.Name,
			"scriptType":      matchedScript.Type,
			"scriptDigest":    matchedScript.SHA256,
			"timeout":         timeoutSec,
			"hosts":           []string{it.TargetKey},
			"paramSnapshotId": proj.ParamSnapshotID,
		}, nil
	}
	return "", nil, fmt.Errorf("服务 %s 没有可执行的部署方式：版本里没有该服务的部署脚本、SQL 或容器清单", it.ServiceName)
}

const preparationPrefix = "prepare:"

func preparationKey(group string, i int) string {
	return fmt.Sprintf("%s%d:%s", preparationPrefix, i+1, group)
}

// 在同一执行中展开版本步骤。最终动作保留服务的稳定标识，其直接依赖同时界定待核对和重试的范围。
// 上游服务只等待最终动作。准备步骤既不会提前写入台账，也不会再启动一份堆栈。
func (r serviceRollout) compile(group, title, kind string, base []string, input map[string]any, pv version.ProductVersion, svc *version.ServiceSpec) ([]execution.StepSpec, error) {
	final := execution.StepSpec{Key: group, Name: title, ExecutorType: kind, DependsOn: base, Policy: r.policy}
	if kind == "script" {
		final.Policy.TimeoutSeconds += 60
		input["timeout"] = r.timeout
	} else if kind == "sqlTool" && len(r.steps) > 0 {
		input["timeoutSeconds"] = r.timeout
	}
	var steps []execution.StepSpec
	graph := contract.NewStepGraph(base)
	var scripts map[string]*version.ScriptEntry
	if len(r.steps) > 0 && kind == "script" {
		scripts = make(map[string]*version.ScriptEntry)
		for i := range pv.Scripts {
			sc := &pv.Scripts[i]
			if sc.Service == svc.Name {
				scripts[sc.Name] = sc
			}
		}
	}
	for i, st := range r.steps {
		key := preparationKey(group, i)
		terminal := i == len(r.steps)-1
		if terminal {
			key = group
		}
		deps := graph.Add(st.Key, key, st.DependsOn, st.Disable)
		if st.Disable {
			continue
		}
		if terminal {
			if st.Type != kind || !graph.EndsAt(key) {
				return nil, planChanged()
			}
			final.Name = title + " · " + st.Title()
			if kind == "script" {
				// 专用升级脚本取代安装动作，不能把安装专用参数传给它。
				sc := scripts[st.Config.String("scriptName")]
				if sc == nil || sc.Action != "install" || st.Config.String("scriptDigest") != sc.SHA256 {
					return nil, planChanged()
				}
				if input["scriptName"] == sc.Name {
					bindTemplateParams(input, st)
				}
			}
			if len(steps) > 0 {
				final.DependsOn = nil
				for _, k := range base {
					if transferStep(k) {
						final.DependsOn = append(final.DependsOn, k)
					}
				}
				for _, step := range steps {
					final.DependsOn = append(final.DependsOn, step.Key)
				}
			}
			break
		}
		sp := execution.StepSpec{Key: key, Name: svc.Name + " · " + st.Title(), ExecutorType: st.Type, DependsOn: deps, Policy: st.Policy}
		switch st.Type {
		case "startStep", "sleepStep":
			sp.Input = st.ControlInput()
		case "script":
			sc := scripts[st.Config.String("scriptName")]
			if sc == nil || sc.Action != "prepare" || st.Config.String("scriptDigest") != sc.SHA256 {
				return nil, planChanged()
			}
			args := maps.Clone(input)
			timeout := cmp.Or(st.Policy.TimeoutSeconds, svc.DeployTimeoutSeconds)
			args["scriptName"], args["scriptDigest"], args["scriptType"], args["timeout"] = sc.Name, sc.SHA256, sc.Type, timeout
			bindTemplateParams(args, st)
			sp.Policy.TimeoutSeconds = timeout + 60
			sp.Input, _ = json.Marshal(args)
		default:
			return nil, planChanged()
		}
		steps = append(steps, sp)
	}
	final.Input, _ = json.Marshal(input)
	return append(steps, final), nil
}

func bindTemplateParams(input map[string]any, st version.ProductStep) {
	if params := st.Config["params"]; params != nil {
		input["templateParams"] = params
	}
	if user := st.Config.String("execUser"); user != "" {
		input["expectedUser"] = user
	}
}
