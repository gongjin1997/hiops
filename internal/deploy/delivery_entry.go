package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/group"
	"hiops/internal/deploy/model"
	"hiops/internal/httpx"
)

func deliveryProtectedTargetError(err error) error {
	var re *httpx.ReleaseError
	if errors.As(err, &re) {
		return contract.ModelError(re.Message)
	}
	var business contract.ModelError
	if errors.As(err, &business) {
		return business
	}
	return err
}

type DeliveryRuntimeScope struct {
	IACInstallMinion              contract.IACInstallMinionBackend
	IACAgent                      contract.IACAgentOperations
	ModelFileApproval             string
	AuthorizeStackDeploy          func(context.Context, *sql.Tx, string, string, bool) (bool, error)
	Provider                      *contract.Provider
	Action                        string
	Environment, EnvironmentApp   string
	AuthorizeDefaults             func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeDeploymentDictionary func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeProtectedDefaults    func(context.Context, *sql.Tx, string) (bool, error)
	CredentialKey                 string
	Authorize                     func(context.Context, *sql.Tx, string, string) (bool, error)
	DeclaredTarget                string
	ChangePlanID                  string
	AuthorizeProtectedTarget      contract.ProtectedTargetAuthorizer
	DeployTimeoutSeconds          int64
}

func deliveryGroupService(scope DeliveryRuntimeScope) group.Service {
	base := contract.Service{
		IACInstallMinion:                    scope.IACInstallMinion,
		Provider:                            scope.Provider,
		CredentialKey:                       scope.CredentialKey,
		AuthorizeRuntimeWrite:               scope.Authorize,
		ParameterEnvironment:                scope.Environment,
		ParameterApp:                        scope.EnvironmentApp,
		AuthorizeParameterDefaults:          scope.AuthorizeDefaults,
		AuthorizeProtectedParameterDefaults: scope.AuthorizeProtectedDefaults,
		AuthorizeDeploymentDictionary:       scope.AuthorizeDeploymentDictionary,
		AuthorizeStackDeploy:                scope.AuthorizeStackDeploy,
		IACAgent:                            scope.IACAgent,
		ModelFileApproval:                   scope.ModelFileApproval,
	}
	return group.New(base)
}

// ResolveDeliveryPlanHosts builds the deployment plan(s) for a delivery
// template or group without persisting anything and returns the actual target
// hosts resolved from the template and its parameters (方案 6.7 / ISS-11).
func ResolveDeliveryPlanHosts(ctx context.Context, tx *sql.Tx, app, actor, id string, isGroup bool, values []map[string]any, scope DeliveryRuntimeScope) ([]string, bool, bool, error) {
	if app == "" || id == "" {
		return nil, false, false, nil
	}
	s := deliveryGroupService(scope)
	defaults := s.LocalDeploymentDefaults(app, actor, scope.Action)
	input := deliveryInputs(values)
	if !isGroup {
		setup := contract.Document{"amId": id, "jobName": "preview", "regions": "global", "timeOut": "3600"}
		plan, err := group.BuildDeploymentJob(ctx, tx, app, actor, setup, id, "", "", input, map[string]bool{}, new(int), true, defaults)
		if err != nil {
			return nil, false, false, err
		}
		hosts, hasHostSteps, hasDynamicHosts := group.CollectPlanDeploymentHosts([]*contract.DeploymentJob{plan})
		return hosts, hasHostSteps, hasDynamicHosts, nil
	}
	grpDoc, err := model.FindGroupForDeployment(ctx, tx, app, id, "")
	if err != nil {
		return nil, false, false, err
	}
	configuration := grpDoc.String("defaultFlageId")
	var baseValues map[string]contract.Document
	if defaults != nil && configuration == "global" {
		if reqs, rerr := model.GroupParameters(ctx, tx, app, grpDoc); rerr == nil {
			baseValues, _ = defaults.GlobalInputs(ctx, tx, reqs, input)
		}
	} else {
		baseValues, _ = group.GroupConfigurationInputs(ctx, tx, app, configuration)
	}
	var jobs []*contract.DeploymentJob
	var size int
	for _, member := range grpDoc.Objects("amMembers") {
		jobArgs := contract.Document{"jobName": "preview_" + member.String("aliaName"), "timeOut": "3600", "regions": configuration}
		if mVer := strings.TrimSpace(member.String("amVersion")); mVer != "" {
			jobArgs["amVersion"] = mVer
		}
		if jobArgs.String("regions") == "" {
			jobArgs["regions"] = "global"
		}
		params := group.MergeDeploymentInputs(baseValues, input)
		plan, err := group.BuildDeploymentJob(ctx, tx, app, actor, jobArgs, member.String("amId"), "", "preview", params, map[string]bool{}, &size, true, defaults)
		if err != nil {
			return nil, false, false, err
		}
		jobs = append(jobs, plan)
	}
	hosts, hasHostSteps, hasDynamicHosts := group.CollectPlanDeploymentHosts(jobs)
	return hosts, hasHostSteps, hasDynamicHosts, nil
}

// RunDeliveryModel runs the same template interpreter and persists the same
// job, child tasks and control-step receipts as the application deployment UI.
// The engineering scheduler owns the transaction that binds this receipt.
func RunDeliveryModel(ctx context.Context, tx *sql.Tx, app, actor, modelID, name, region string, values []map[string]any) (string, string, error) {
	return RunDeliveryModelWithRuntime(ctx, tx, app, actor, modelID, name, region, values, DeliveryRuntimeScope{})
}

func RunDeliveryModelWithRuntime(ctx context.Context, tx *sql.Tx, app, actor, modelID, name, region string, values []map[string]any, scope DeliveryRuntimeScope) (string, string, error) {
	if app == "" || actor == "" || modelID == "" || strings.TrimSpace(region) == "" {
		return "", "", contract.ModelError("模板或部署环境无效")
	}
	if err := contract.LockModelWrites(ctx, tx); err != nil {
		return "", "", err
	}
	timeoutSec := normalizeDeliveryTimeout(scope.DeployTimeoutSeconds)
	setup := contract.Document{"amId": modelID, "jobName": name, "serviceName": name, "regions": region, "timeOut": strconv.FormatInt(timeoutSec, 10)}
	s := deliveryGroupService(scope)
	plan, err := s.SubmitDeploymentModel(ctx, tx, app, actor, scope.Action, modelID, setup, deliveryInputs(values))
	if err != nil {
		return "", "", err
	}
	if scope.AuthorizeProtectedTarget != nil {
		hosts, hasHostSteps, hasDynamicHosts := group.CollectPlanDeploymentHosts([]*contract.DeploymentJob{plan})
		resolvedTarget, verifiedChange, err := scope.AuthorizeProtectedTarget(ctx, tx, scope.DeclaredTarget, scope.ChangePlanID, hosts, !hasHostSteps, hasDynamicHosts)
		if err != nil {
			return "", "", deliveryProtectedTargetError(err)
		}
		if resolvedTarget != "" || verifiedChange != "" {
			if resolvedTarget != "" {
				plan.Job["targetEnvironment"] = resolvedTarget
			}
			if verifiedChange != "" {
				plan.Job["changePlanId"] = verifiedChange
			}
			if err := contract.SaveDocument(ctx, tx, contract.ModelJobFamily, plan.Job.String("jobId"), plan.Job); err != nil {
				return "", "", err
			}
		}
	}
	return plan.Job.String("jobId"), plan.Job.String("status"), nil
}

// RunDeliveryGroup binds the engineering run to the same persisted template
// group and member jobs that the application deployment UI displays.
func RunDeliveryGroup(ctx context.Context, tx *sql.Tx, app, actor, groupID, name string, values []map[string]any) (string, string, error) {
	return RunDeliveryGroupWithRuntime(ctx, tx, app, actor, groupID, name, values, DeliveryRuntimeScope{})
}

func RunDeliveryGroupWithRuntime(ctx context.Context, tx *sql.Tx, app, actor, groupID, name string, values []map[string]any, scope DeliveryRuntimeScope) (string, string, error) {
	if app == "" || actor == "" || groupID == "" || strings.TrimSpace(name) == "" {
		return "", "", contract.ModelError("运行组或任务名称无效")
	}
	if err := contract.LockModelWrites(ctx, tx); err != nil {
		return "", "", err
	}
	s := deliveryGroupService(scope)
	defaults := s.LocalDeploymentDefaults(app, actor, scope.Action)
	timeoutSec := int(normalizeDeliveryTimeout(scope.DeployTimeoutSeconds))
	run, jobs, err := s.SubmitDeploymentGroupVersionWithDefaultsAndJobs(ctx, tx, app, actor, scope.Action, groupID, "", name, timeoutSec, deliveryInputs(values), nil, defaults)
	if err != nil {
		return "", "", err
	}
	if scope.AuthorizeProtectedTarget != nil {
		hosts, hasHostSteps, hasDynamicHosts := group.CollectPlanDeploymentHosts(jobs)
		resolvedTarget, verifiedChange, err := scope.AuthorizeProtectedTarget(ctx, tx, scope.DeclaredTarget, scope.ChangePlanID, hosts, !hasHostSteps, hasDynamicHosts)
		if err != nil {
			return "", "", deliveryProtectedTargetError(err)
		}
		if resolvedTarget != "" || verifiedChange != "" {
			if resolvedTarget != "" {
				run["targetEnvironment"] = resolvedTarget
			}
			if verifiedChange != "" {
				run["changePlanId"] = verifiedChange
			}
			if err := contract.SaveDocument(ctx, tx, contract.ModelGroupJobFamily, run.String("id"), run); err != nil {
				return "", "", err
			}
		}
	}
	return run.String("id"), run.String("status"), nil
}

// DeliveryModelFileRevision identifies exactly the engineering template graph
// covered by a file-risk admission. An empty revision needs no file approval.
func DeliveryModelFileRevision(ctx context.Context, tx *sql.Tx, app, id string, isGroup bool) (string, error) {
	var parts []string
	var usesFile bool
	seen := make(map[string]bool)
	budget := 1000
	var visitModel func(string, int) error
	var visitSteps func([]contract.Document, int) error
	visitSteps = func(steps []contract.Document, depth int) error {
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
			switch step.String("stepType") {
			case "sendFile":
				usesFile = true
			case "app":
				if err := visitModel(step.String("amId"), depth+1); err != nil {
					return err
				}
			case "common":
				children, err := contract.ReadCommonSteps(step)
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
		row, err := contract.FindDocument(ctx, tx, contract.ModelFamily, id, "amId", app, true)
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
		parts = append(parts, contract.ResourceNetworkID(id, string(raw)))
		return visitSteps(row.Objects("steps"), depth)
	}
	if isGroup {
		row, err := contract.FindDocument(ctx, tx, contract.ModelGroupFamily, id, "id", app, false)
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
		parts = append(parts, contract.ResourceNetworkID(id, row.String("defaultFlageId"), string(raw)))
		for _, member := range row.Objects("amMembers") {
			if err := visitModel(member.String("amId"), 0); err != nil {
				return "", err
			}
		}
	} else if err := visitModel(id, 0); err != nil {
		return "", err
	}
	if !usesFile {
		return "", nil
	}
	return contract.ResourceNetworkID(append([]string{"engineering-model-file-v1", app, id}, parts...)...), nil
}

func deliveryInputs(values []map[string]any) map[string]contract.Document {
	input := map[string]contract.Document{}
	for _, v := range values {
		k := contract.Document(v).String("key")
		if k == "" {
			k = contract.Document(v).String("name")
		}
		if k != "" {
			input[k] = contract.Document(v)
		}
	}
	return input
}

const (
	defaultDeliveryTimeoutSeconds = 3600
	maxDeliveryTimeoutSeconds     = 7 * 24 * 3600
)

func normalizeDeliveryTimeout(sec int64) int64 {
	if sec < 1 || sec > maxDeliveryTimeoutSeconds {
		return defaultDeliveryTimeoutSeconds
	}
	return sec
}

func parsePositiveTimeout(v any) int64 {
	switch x := v.(type) {
	case float64:
		if math.Trunc(x) != x || x < 1 || x > maxDeliveryTimeoutSeconds {
			return 0
		}
		return int64(x)
	case int:
		if x < 1 || x > maxDeliveryTimeoutSeconds {
			return 0
		}
		return int64(x)
	case int64:
		if x < 1 || x > maxDeliveryTimeoutSeconds {
			return 0
		}
		return x
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		if err != nil || n < 1 || n > maxDeliveryTimeoutSeconds {
			return 0
		}
		return n
	default:
		return 0
	}
}

func docExplicitTimeout(doc contract.Document) int64 {
	for _, key := range []string{"deployTimeout", "timeOut", "timeout"} {
		if n := parsePositiveTimeout(doc[key]); n > 0 {
			return n
		}
	}
	return 0
}

// EstimateDeliveryTemplateTimeout computes the deploy wait timeout for a template
// or run group when the service catalog does not specify one: explicit template
// deployTimeout/timeOut or the sum of enabled step timeouts, clamped to [1, 604800].
// Returns 0 when neither the template nor its steps declare explicit timeouts.
func EstimateDeliveryTemplateTimeout(ctx context.Context, tx *sql.Tx, app, id string, isGroup bool) (int64, error) {
	if app == "" || id == "" {
		return 0, nil
	}
	seen := make(map[string]bool)
	budget := 1000
	var stepSum int64
	var explicit int64
	var visitModel func(string, int) error
	var visitSteps func([]contract.Document, int) error
	visitSteps = func(steps []contract.Document, depth int) error {
		if depth >= 30 {
			return nil
		}
		for _, step := range steps {
			if budget == 0 {
				break
			}
			budget--
			if step == nil || step["disable"] == true {
				continue
			}
			switch step.String("stepType") {
			case "app":
				if err := visitModel(step.String("amId"), depth+1); err != nil {
					return err
				}
			case "common":
				if children, err := contract.ReadCommonSteps(step); err == nil {
					if err := visitSteps(children, depth+1); err != nil {
						return err
					}
				}
			default:
				t := docExplicitTimeout(step)
				if t == 0 && strings.EqualFold(step.String("stepType"), "sleepStep") {
					t = parsePositiveTimeout(step["sleepTime"])
				}
				if t > 0 {
					stepSum += t
					if stepSum > maxDeliveryTimeoutSeconds {
						stepSum = maxDeliveryTimeoutSeconds
					}
				}
			}
		}
		return nil
	}
	visitModel = func(mid string, depth int) error {
		if mid == "" || seen[mid] || budget == 0 || depth >= 30 {
			return nil
		}
		seen[mid], budget = true, budget-1
		row, err := contract.FindDocument(ctx, tx, contract.ModelFamily, mid, "amId", app, true)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if depth == 0 && explicit == 0 {
			explicit = docExplicitTimeout(row)
		}
		return visitSteps(row.Objects("steps"), depth)
	}
	if isGroup {
		row, err := contract.FindDocument(ctx, tx, contract.ModelGroupFamily, id, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		explicit = docExplicitTimeout(row)
		for _, member := range row.Objects("amMembers") {
			if err := visitModel(member.String("amId"), 0); err != nil {
				return 0, err
			}
		}
	} else if err := visitModel(id, 0); err != nil {
		return 0, err
	}
	if explicit > 0 && explicit >= stepSum {
		return normalizeDeliveryTimeout(explicit), nil
	}
	if stepSum > 0 {
		return normalizeDeliveryTimeout(stepSum), nil
	}
	if explicit > 0 {
		return normalizeDeliveryTimeout(explicit), nil
	}
	return 0, nil
}
