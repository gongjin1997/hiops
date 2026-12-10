package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

type DeliveryRuntimeScope struct {
	IACInstallMinion              IACInstallMinionBackend
	IACAgent                      IACAgentOperations
	ModelFileApproval             string
	AuthorizeStackDeploy          func(context.Context, *sql.Tx, string, string, bool) (bool, error)
	Provider                      *Provider
	Action                        string
	Environment, EnvironmentApp   string
	AuthorizeDefaults             func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeDeploymentDictionary func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeProtectedDefaults    func(context.Context, *sql.Tx, string) (bool, error)
	CredentialKey                 string
	Authorize                     func(context.Context, *sql.Tx, string, string) (bool, error)
	DeclaredTarget                string
	ChangePlanID                  string
	AuthorizeProtectedTarget      ProtectedTargetAuthorizer
}

// ResolveDeliveryPlanHosts builds the deployment plan(s) for a delivery
// template or group without persisting anything and returns the actual target
// hosts resolved from the template and its parameters (方案 6.7 / ISS-11).
func ResolveDeliveryPlanHosts(ctx context.Context, tx *sql.Tx, app, actor, id string, isGroup bool, values []map[string]any, scope DeliveryRuntimeScope) ([]string, bool, error) {
	if app == "" || id == "" {
		return nil, false, nil
	}
	s := service{
		iacInstallMinion:                    scope.IACInstallMinion,
		provider:                            scope.Provider,
		credentialKey:                       scope.CredentialKey,
		authorizeRuntimeWrite:               scope.Authorize,
		parameterEnvironment:                scope.Environment,
		parameterApp:                        scope.EnvironmentApp,
		authorizeParameterDefaults:          scope.AuthorizeDefaults,
		authorizeProtectedParameterDefaults: scope.AuthorizeProtectedDefaults,
		authorizeDeploymentDictionary:       scope.AuthorizeDeploymentDictionary,
		authorizeStackDeploy:                scope.AuthorizeStackDeploy,
		iacAgent:                            scope.IACAgent,
		modelFileApproval:                   scope.ModelFileApproval,
	}
	defaults := s.localDeploymentDefaults(app, actor, scope.Action)
	input := deliveryInputs(values)
	if !isGroup {
		setup := document{"amId": id, "jobName": "preview", "regions": "global", "timeOut": "3600"}
		plan, err := buildDeploymentJob(ctx, tx, app, actor, setup, id, "", "", input, map[string]bool{}, new(int), true, defaults)
		if err != nil {
			return nil, false, err
		}
		hosts, hasHostSteps := collectPlanDeploymentHosts([]*deploymentJob{plan})
		return hosts, hasHostSteps, nil
	}
	group, err := findGroupForDeployment(ctx, tx, app, id, "")
	if err != nil {
		return nil, false, err
	}
	configuration := group.string("defaultFlageId")
	var baseValues map[string]document
	if defaults != nil && configuration == "global" {
		if reqs, rerr := groupParameters(ctx, tx, app, group); rerr == nil {
			baseValues, _ = defaults.globalInputs(ctx, tx, reqs, input)
		}
	} else {
		baseValues, _ = groupConfigurationInputs(ctx, tx, app, configuration)
	}
	var jobs []*deploymentJob
	var size int
	for _, member := range group.objects("amMembers") {
		jobArgs := document{"jobName": "preview_" + member.string("aliaName"), "timeOut": "3600", "regions": configuration}
		if mVer := strings.TrimSpace(member.string("amVersion")); mVer != "" {
			jobArgs["amVersion"] = mVer
		}
		if jobArgs.string("regions") == "" {
			jobArgs["regions"] = "global"
		}
		params := mergeDeploymentInputs(baseValues, input)
		plan, err := buildDeploymentJob(ctx, tx, app, actor, jobArgs, member.string("amId"), "", "preview", params, map[string]bool{}, &size, true, defaults)
		if err != nil {
			return nil, false, err
		}
		jobs = append(jobs, plan)
	}
	hosts, hasHostSteps := collectPlanDeploymentHosts(jobs)
	return hosts, hasHostSteps, nil
}

// RunDeliveryModel runs the same template interpreter and persists the same
// job, child tasks and control-step receipts as the application deployment UI.
// The engineering scheduler owns the transaction that binds this receipt.
func RunDeliveryModel(ctx context.Context, tx *sql.Tx, app, actor, model, name, region string, values []map[string]any) (string, string, error) {
	return RunDeliveryModelWithRuntime(ctx, tx, app, actor, model, name, region, values, DeliveryRuntimeScope{})
}

func RunDeliveryModelWithRuntime(ctx context.Context, tx *sql.Tx, app, actor, model, name, region string, values []map[string]any, scope DeliveryRuntimeScope) (string, string, error) {
	if app == "" || actor == "" || model == "" || strings.TrimSpace(region) == "" {
		return "", "", modelError("模板或部署环境无效")
	}
	if err := lockModelWrites(ctx, tx); err != nil {
		return "", "", err
	}
	setup := document{"amId": model, "jobName": name, "regions": region, "timeOut": "3600"}
	s := service{iacInstallMinion: scope.IACInstallMinion, provider: scope.Provider, credentialKey: scope.CredentialKey, authorizeRuntimeWrite: scope.Authorize, parameterEnvironment: scope.Environment, parameterApp: scope.EnvironmentApp, authorizeParameterDefaults: scope.AuthorizeDefaults}
	s.authorizeProtectedParameterDefaults = scope.AuthorizeProtectedDefaults
	s.authorizeDeploymentDictionary = scope.AuthorizeDeploymentDictionary
	s.authorizeStackDeploy = scope.AuthorizeStackDeploy
	s.iacAgent, s.modelFileApproval = scope.IACAgent, scope.ModelFileApproval
	plan, err := s.submitDeploymentModel(ctx, tx, app, actor, scope.Action, model, setup, deliveryInputs(values))
	if err != nil {
		return "", "", err
	}
	if scope.AuthorizeProtectedTarget != nil {
		hosts, hasHostSteps := collectPlanDeploymentHosts([]*deploymentJob{plan})
		resolvedTarget, verifiedChange, err := scope.AuthorizeProtectedTarget(ctx, tx, scope.DeclaredTarget, scope.ChangePlanID, hosts, !hasHostSteps)
		if err != nil {
			return "", "", modelError(err.Error())
		}
		if resolvedTarget != "" || verifiedChange != "" {
			if resolvedTarget != "" {
				plan.job["targetEnvironment"] = resolvedTarget
			}
			if verifiedChange != "" {
				plan.job["changePlanId"] = verifiedChange
			}
			if err := saveDocument(ctx, tx, modelJobFamily, plan.job.string("jobId"), plan.job); err != nil {
				return "", "", err
			}
		}
	}
	return plan.job.string("jobId"), plan.job.string("status"), nil
}

// RunDeliveryGroup binds the engineering run to the same persisted template
// group and member jobs that the application deployment UI displays.
func RunDeliveryGroup(ctx context.Context, tx *sql.Tx, app, actor, group, name string, values []map[string]any) (string, string, error) {
	return RunDeliveryGroupWithRuntime(ctx, tx, app, actor, group, name, values, DeliveryRuntimeScope{})
}

func RunDeliveryGroupWithRuntime(ctx context.Context, tx *sql.Tx, app, actor, group, name string, values []map[string]any, scope DeliveryRuntimeScope) (string, string, error) {
	if app == "" || actor == "" || group == "" || strings.TrimSpace(name) == "" {
		return "", "", modelError("运行组或任务名称无效")
	}
	if err := lockModelWrites(ctx, tx); err != nil {
		return "", "", err
	}
	s := service{iacInstallMinion: scope.IACInstallMinion, provider: scope.Provider, credentialKey: scope.CredentialKey, authorizeRuntimeWrite: scope.Authorize, parameterEnvironment: scope.Environment, parameterApp: scope.EnvironmentApp, authorizeParameterDefaults: scope.AuthorizeDefaults}
	s.authorizeProtectedParameterDefaults = scope.AuthorizeProtectedDefaults
	s.authorizeDeploymentDictionary = scope.AuthorizeDeploymentDictionary
	s.authorizeStackDeploy = scope.AuthorizeStackDeploy
	s.iacAgent, s.modelFileApproval = scope.IACAgent, scope.ModelFileApproval
	defaults := s.localDeploymentDefaults(app, actor, scope.Action)
	run, jobs, err := s.submitDeploymentGroupVersionWithDefaultsAndJobs(ctx, tx, app, actor, scope.Action, group, "", name, 3600, deliveryInputs(values), nil, defaults)
	if err != nil {
		return "", "", err
	}
	if scope.AuthorizeProtectedTarget != nil {
		hosts, hasHostSteps := collectPlanDeploymentHosts(jobs)
		resolvedTarget, verifiedChange, err := scope.AuthorizeProtectedTarget(ctx, tx, scope.DeclaredTarget, scope.ChangePlanID, hosts, !hasHostSteps)
		if err != nil {
			return "", "", modelError(err.Error())
		}
		if resolvedTarget != "" || verifiedChange != "" {
			if resolvedTarget != "" {
				run["targetEnvironment"] = resolvedTarget
			}
			if verifiedChange != "" {
				run["changePlanId"] = verifiedChange
			}
			if err := saveDocument(ctx, tx, modelGroupJobFamily, run.string("id"), run); err != nil {
				return "", "", err
			}
		}
	}
	return run.string("id"), run.string("status"), nil
}

// DeliveryModelFileRevision identifies exactly the engineering template graph
// covered by a file-risk admission. An empty revision needs no file approval.
func DeliveryModelFileRevision(ctx context.Context, tx *sql.Tx, app, id string, group bool) (string, error) {
	var parts []string
	var usesFile bool
	seen := make(map[string]bool)
	budget := 1000
	var visitModel func(string, int) error
	var visitSteps func([]document, int) error
	visitSteps = func(steps []document, depth int) error {
		if depth >= 30 {
			return nil
		}
		for _, step := range steps {
			if budget == 0 {
				break
			}
			budget--
			if step["disable"] == true {
				continue
			}
			switch step.string("stepType") {
			case "sendFile":
				usesFile = true
			case "app":
				if err := visitModel(step.string("amId"), depth+1); err != nil {
					return err
				}
			case "common":
				children, err := readCommonSteps(step)
				if err == nil {
					if err := visitSteps(children, depth+1); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	visitModel = func(id string, depth int) error {
		if id == "" || seen[id] || budget == 0 || depth >= 30 {
			return nil
		}
		seen[id], budget = true, budget-1
		row, err := findDocument(ctx, tx, modelFamily, id, "amId", app, true)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		raw, err := json.Marshal(row)
		if err != nil {
			return err
		}
		parts = append(parts, resourceNetworkID(id, string(raw)))
		return visitSteps(row.objects("steps"), depth)
	}
	if group {
		row, err := findDocument(ctx, tx, modelGroupFamily, id, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		raw, err := json.Marshal(row["amMembers"])
		if err != nil {
			return "", err
		}
		parts = append(parts, resourceNetworkID(id, row.string("defaultFlageId"), string(raw)))
		for _, member := range row.objects("amMembers") {
			if err := visitModel(member.string("amId"), 0); err != nil {
				return "", err
			}
		}
	} else if err := visitModel(id, 0); err != nil {
		return "", err
	}
	if !usesFile {
		return "", nil
	}
	return resourceNetworkID(append([]string{"engineering-model-file-v1", app, id}, parts...)...), nil
}

func deliveryInputs(values []map[string]any) map[string]document {
	input := map[string]document{}
	for _, v := range values {
		k := document(v).string("key")
		if k == "" {
			k = document(v).string("name")
		}
		if k != "" {
			input[k] = document(v)
		}
	}
	return input
}
