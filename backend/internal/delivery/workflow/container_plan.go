package workflow

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/environment"
)

type containerPlanInputs struct {
	revisions           map[string]k8s.PlanRevision
	configured          bool
	namespace, registry string
	params              map[string]string
}

// Read all container inputs from one snapshot. Release the database
// connection before rendering YAML, including on single-connection sites.
func (s *Service) containerInputs(ctx context.Context, p Project, names []string) (containerPlanInputs, error) {
	var in containerPlanInputs
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return in, planWriteError()
	}
	defer tx.Rollback()
	in.revisions, err = k8s.PlanRevisionsTx(ctx, tx, p.EnvID, names)
	if err != nil {
		return in, planWriteError()
	}
	for _, rev := range in.revisions {
		if rev.ID == "" {
			continue
		}
		cluster, ok, err := environment.ResolveK8sCluster(ctx, tx, s.CredentialKey, p.EnvID)
		if err != nil {
			return in, planWriteError()
		}
		if ok {
			in.configured = true
			in.namespace, in.registry = cluster.Namespace, cluster.ImageRegistryHost
			in.params, err = s.SiteService.LoadPlainParamValuesTx(ctx, tx, p.EnvID, p.Product)
			if err != nil {
				return in, paramsUnavailableError(err)
			}
		}
		break
	}
	if err := tx.Commit(); err != nil {
		return in, planWriteError()
	}
	return in, nil
}

// D-11/D-12: invalid services keep a local plan issue. A newer proposal
// is advisory whenever the service has an adopted revision.
func (s *Service) planContainers(ctx context.Context, p Project, items []*PlanItem, versions map[string]version.ProductVersion, issues map[string]string) error {
	if len(items) == 0 {
		return nil
	}
	names := make([]string, len(items))
	for i, it := range items {
		names[i] = it.ServiceName
	}
	in, err := s.containerInputs(ctx, p, names)
	if err != nil {
		return err
	}
	byVersion := make(map[string]map[string]string)
	for _, it := range items {
		name := it.ServiceName
		rev := in.revisions[name]
		if rev.ID == "" {
			missing := fmt.Sprintf("容器服务 %s 尚未在当前环境建立已采用的容器清单修订", name)
			if rev.Pending > 0 {
				missing += fmt.Sprintf("，请先采用 %d 条待确认提议中的一条", rev.Pending)
			}
			issues[name] = missing
			continue
		}
		if !in.configured {
			issues[name] = fmt.Sprintf("容器服务 %s 所在环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）", name)
			continue
		}
		pv, ok := versions[it.ToVersionID]
		if !ok {
			return planChanged()
		}
		values, ok := byVersion[pv.ID]
		if !ok {
			values = site.ResolveParamDefaults(in.params, pv.Parameters, "container")
			byVersion[pv.ID] = values
		}
		bundle, err := k8s.RenderManifests([]byte(rev.Content), k8s.RenderOptions{
			EnvID: p.EnvID, ServiceName: name, RevisionID: rev.ID,
			Namespace: in.namespace, RegistryHost: in.registry,
			Replicas: it.Replicas, Spec: it.Spec,
			Params: site.ParamsForService(values, "", name, "container"), VersionArtifacts: pv.Artifacts,
		})
		if err != nil {
			issues[name] = fmt.Sprintf("容器服务 %s 渲染容器清单失败：%v", name, err)
			continue
		}
		it.ManifestRevisionID = rev.ID
		it.RenderDigest = bundle.RenderDigest
		it.ArtifactDigest = bundle.RenderDigest
		if rev.Pending > 0 {
			if strings.TrimSpace(it.Reason) != "" {
				it.Reason += "；"
			}
			it.Reason += fmt.Sprintf("另有 %d 条待确认的容器清单修订提议，本计划按已采用的修订执行", rev.Pending)
		}
	}
	return nil
}
