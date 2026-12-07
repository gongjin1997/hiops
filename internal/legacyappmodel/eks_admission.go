package legacyappmodel

import (
	"context"
	"database/sql"
	"strings"
)

// Validate the plan before creating any jobs when the original DTO inputs
// already identify a site. Values that will be produced by earlier steps are
// resolved under the same registration again by the worker.
func (s service) checkClusterPlanInputs(ctx context.Context, tx *sql.Tx, app string, plan *deploymentJob, future map[string]bool) error {
	for _, step := range plan.steps {
		point := step.point
		if point["disable"] == true {
			continue
		}
		if step.child != nil {
			if err := s.checkClusterPlanInputs(ctx, tx, app, step.child, future); err != nil {
				return err
			}
		}
		if point.string("stepType") == ecsStepType {
			if err := s.validateECSPlan(plan, point, app, future); err != nil {
				return err
			}
		}
		if point.string("stepType") == componentStepType {
			match := controlVariable.FindStringSubmatch(point.string("clusterId"))
			if len(match) > 1 && !future[match[1]] {
				if err := s.validateComponentPlan(ctx, tx, app, plan, point); err != nil {
					return err
				}
			}
		}
		if point.string("stepType") == eksStepType {
			known := EKSPlan{}
			for _, field := range eksTemplateFields {
				key := strings.TrimSuffix(strings.TrimPrefix(field.expression, "${"), "}")
				input := plan.inputs[key]
				if future[key] || plan.mapped[key] || input["value"] == nil {
					continue
				}
				value, err := controlText(input["value"])
				if err != nil {
					return err
				}
				if !controlVariable.MatchString(value) && !hasDeploymentFunction(value) {
					known[field.key] = value
				}
			}
			if err := s.provider.checkKnownEKSPlan(app, known); err != nil {
				return err
			}
			future[eksHeaderOutput] = true
		}
		for _, k := range []string{"outParam", "output", "outPut"} {
			if name := point.string(k); name != "" {
				future[name] = true
			}
		}
		for _, out := range point.objects("outPuts") {
			future[out.string("key")] = true
		}
		for _, dep := range point.objects("dependList") {
			future[dep.string("mappingKey")] = true
		}
	}
	return nil
}

func (p *Provider) checkKnownEKSPlan(app string, known EKSPlan) error {
	if p.EKSBinding(app) == "" {
		return errEKSSiteSelection
	}
	for _, site := range p.eks.sites {
		if !eksRoutesOverlap(site.match, known) {
			continue
		}
		if len(known) == len(eksTemplateFields) {
			if site.capi != nil && site.capi.validate(known) != nil {
				continue
			}
			if site.runtime != nil && (strings.TrimSpace(known["clusterName"]) == "" || !validECRText(known["clusterName"], 1024, false) || strings.TrimSpace(known["clusterName"]) != known["clusterName"]) {
				continue
			}
		}
		return nil
	}
	return errEKSSiteSelection
}
