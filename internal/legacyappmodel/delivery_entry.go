package legacyappmodel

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
	AuthorizeMaster               func(context.Context, *sql.Tx, string, string) (bool, error)
	AuthorizeCSBStack             func(context.Context, *sql.Tx, string, string, bool) (bool, error)
	Provider                      *Provider
	Action                        string
	Environment, EnvironmentApp   string
	AuthorizeDefaults             func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeDeploymentDictionary func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeProtectedDefaults    func(context.Context, *sql.Tx, string) (bool, error)
	CredentialKey                 string
	Authorize                     func(context.Context, *sql.Tx, string, string) (bool, error)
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
	s.authorizeMasterReport = scope.AuthorizeMaster
	s.authorizeCSBStack = scope.AuthorizeCSBStack
	s.iacAgent, s.modelFileApproval = scope.IACAgent, scope.ModelFileApproval
	plan, err := s.submitDeploymentModel(ctx, tx, app, actor, scope.Action, model, setup, deliveryInputs(values))
	if err != nil {
		return "", "", err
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
	s.authorizeMasterReport = scope.AuthorizeMaster
	s.authorizeCSBStack = scope.AuthorizeCSBStack
	s.iacAgent, s.modelFileApproval = scope.IACAgent, scope.ModelFileApproval
	run, err := s.submitDeploymentGroup(ctx, tx, app, actor, scope.Action, group, name, 3600, deliveryInputs(values), nil)
	if err != nil {
		return "", "", err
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
