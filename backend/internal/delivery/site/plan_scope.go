package site

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
)

// 未指定工程时，用户可在交付之前按产品和版本准备。工程内的范围以已保存的服务选择为准。
type PlanSelection struct {
	Product, VersionID, ProjectID string
	names                         serviceScope
	snapshot                      *ParameterSnapshotView
}

type ProjectScope struct {
	Product  string
	Services []string
	Snapshot *ParameterSnapshotView
}

func (s *Service) loadPlanScope(ctx context.Context, tx *sql.Tx, env string, p *PlanSelection, write bool) error {
	if p.ProjectID == "" {
		return nil
	}
	if s.ProjectScope == nil || p.VersionID == "" || write && p.Product == "" {
		return errPlanVersionMissing
	}
	scope, err := s.ProjectScope(ctx, tx, env, *p, write)
	if errors.Is(err, sql.ErrNoRows) {
		if write {
			return errBindingChanged
		}
		return errPlanVersionMissing
	}
	p.Product, p.names, p.snapshot = scope.Product, servicesIn(scope.Services), scope.Snapshot
	return err
}

// nil 包含整个产品。显式的空集合只包含环境参数。
type serviceScope map[string]bool

func servicesIn(names []string) serviceScope {
	if len(names) == 0 {
		return nil
	}
	set := make(serviceScope, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

func (s serviceScope) includes(name string) bool { return name == "" || s == nil || s[name] }

func (p PlanSelection) servicesFor(pv *version.SitePlanVersion, bindings []ServiceBinding) []version.PlanningService {
	choices := map[string]string{}
	for _, b := range bindings {
		choices[b.ServiceName] = b.TargetKind
	}
	out := make([]version.PlanningService, 0, len(pv.Services))
	for _, svc := range pv.Services {
		if !p.names.includes(svc.Name) {
			continue
		}
		out = append(out, version.PlanningService{
			Name: svc.Name, Tier: svc.Tier, Selectable: svc.DeployMode == "dual", TargetKind: svc.TargetKind(choices[svc.Name]),
			DefaultReplicas: svc.DefaultReplicas, DefaultSpec: svc.DefaultSpec, Connection: svc.Connection,
			SQLFile: svc.SQLFile, ContainerManifest: svc.ContainerManifest,
		})
	}
	return out
}

func (p PlanSelection) checkWrite(req SavePlanRequest, pv *version.SitePlanVersion, fe *httpx.FieldErrors) {
	if p.ProjectID == "" {
		return
	}
	for i, b := range req.Bindings {
		if !p.names.includes(b.ServiceName) || pv.Modes[b.ServiceName] == "" {
			fe.Add(fmt.Sprintf("bindings[%d].serviceName", i), "该服务不在工程范围内，请刷新后再试")
		}
	}
	declared := map[string]bool{}
	for _, d := range pv.Parameters {
		declared[paramLookupKey(d.Scope, d.Service, d.Key)] = true
	}
	for i, v := range req.Parameters {
		if !p.names.includes(v.Service) || !declared[paramLookupKey(v.Scope, v.Service, v.Key)] {
			fe.Add(fmt.Sprintf("parameters[%d].key", i), "该参数不在工程范围内，请刷新后再试")
		}
	}
}
