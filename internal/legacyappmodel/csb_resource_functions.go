package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
)

type cloudELBFunctionReads struct {
	Expanded   bool `json:"expanded,omitempty"`
	Dictionary bool `json:"dictionary,omitempty"`
	Global     bool `json:"global,omitempty"`
}

func (s service) cloudELBFunctionScope(work runtimeWork) DeploymentFunctionScope {
	return DeploymentFunctionScope{Environment: s.parameterEnvironment, App: work.appID, Actor: work.actor, StepType: cloudELBStep}
}

func (s service) checkResourceFunctionReads(ctx context.Context, tx *sql.Tx, work runtimeWork, kind string, reads cloudELBFunctionReads) (bool, error) {
	scope := DeploymentFunctionScope{Environment: s.parameterEnvironment, App: work.appID, Actor: work.actor, StepType: kind}
	if reads.Dictionary {
		ok, err := s.deploymentFunctionReadAllowed(ctx, tx, scope, false)
		if err != nil || !ok {
			return ok, err
		}
	}
	if reads.Global {
		return s.deploymentFunctionReadAllowed(ctx, tx, scope, true)
	}
	return true, nil
}

func (s service) resourceFunctionResolver(tx *sql.Tx, reads *cloudELBFunctionReads) DeploymentFunctionResolver {
	supplied := s.deploymentFunctionResolver(tx)
	return DeploymentFunctionResolver{
		Dictionary: func(ctx context.Context, scope DeploymentFunctionScope, code string) (*string, error) {
			reads.Dictionary = true
			return supplied.Dictionary(ctx, scope, code)
		},
		GlobalParameter: func(ctx context.Context, scope DeploymentFunctionScope, key string) (*string, error) {
			reads.Global = true
			return supplied.GlobalParameter(ctx, scope, key)
		},
	}
}

func (s service) resolveCloudELBFunctions(ctx context.Context, tx *sql.Tx, work runtimeWork, in *CSBStackInput) error {
	resolver := s.resourceFunctionResolver(tx, &in.FunctionReads)
	scope := s.cloudELBFunctionScope(work)
	expand := func(row document, fields []string) error {
		for _, key := range fields {
			text, ok := row[key].(string)
			if !ok || !hasDeploymentFunction(text) {
				continue
			}
			value, err := resolveDeploymentFunctionText(ctx, text, scope, resolver)
			if err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return err
				}
				return modelError("负载均衡部署函数未获得允许的参数值")
			}
			if len(value) > maxCSBStackBody {
				return errCloudELBInput
			}
			in.FunctionReads.Expanded = true
			row[key] = value
		}
		return nil
	}
	if err := expand(in.Resource, elbNormalFields); err != nil {
		return err
	}
	ports, _ := cloudELBObjects(in.Resource["protocolPort"])
	for _, port := range ports {
		if err := expand(port, []string{"listenerPort", "poolPort", "monitorPort"}); err != nil {
			return err
		}
	}
	return nil
}

func (s service) resolveOwnedStackInput(ctx context.Context, tx *sql.Tx, app, task string,
	job, run document, work runtimeWork, step admittedStackStep) (CSBStackInput, string, error) {
	if step.Input.ECS != nil {
		return s.resolveECS(ctx, tx, task, job, run, work, step)
	}
	if step.Input.EKS != nil {
		return s.resolveEKS(ctx, tx, task, job, run, work, step)
	}
	if step.Input.Component != nil {
		return s.resolveComponent(ctx, tx, task, job, run, work, step)
	}
	if step.Input.ECR != nil {
		return s.resolveECR(ctx, tx, task, job, run, work, step)
	}
	if step.ELBResolved != nil && step.Input.stepType() == cloudELBStep {
		in := *step.ELBResolved
		if err := s.checkResourceNodes(ctx, tx, app, in.Directory); err != nil {
			return in, "", err
		}
		name, err := s.provider.PrepareCSBStackForActor(app, work.stackBinding, work.actor, in)
		return in, name, err
	}
	in, name, err := s.resolveStackInput(ctx, tx, app, job, run, work, step.Input)
	if err != nil || !in.FunctionReads.Expanded {
		return in, name, err
	}
	// Store the resolved resource on its admitted step, before waiting for a
	// conflicting stack or preparing an attempt. Retries must reuse these bytes.
	step.ELBResolved = &in
	work.stackSteps[task] = step
	if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
		return in, "", err
	}
	return in, name, nil
}
