package workflow

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/environment"
)

type containerPlanInputs struct {
	revisions           map[string]site.PlanRevision
	configured          bool
	namespace, registry string
	params              map[string]string
}

// Read all container inputs from one snapshot. Release the database
// connection before rendering YAML, including on single-connection sites.
func (s *Service) containerInputs(ctx context.Context, p Project, c containerPlan) (containerPlanInputs, error) {
	var in containerPlanInputs
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return in, planWriteError()
	}
	defer tx.Rollback()
	in, err = s.containerInputsTx(ctx, tx, p, c, false)
	if err != nil {
		return in, err
	}
	if err := tx.Commit(); err != nil {
		return in, planWriteError()
	}
	return in, nil
}

func (s *Service) containerInputsTx(ctx context.Context, tx *sql.Tx, p Project, c containerPlan, lock bool) (containerPlanInputs, error) {
	var in containerPlanInputs
	var err error
	in.revisions, err = p.containerRevisions(ctx, tx, c.items, lock)
	if err != nil {
		return in, err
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
			in.params, err = s.SiteService.LoadPlainParamValuesTx(ctx, tx, p.EnvID, p.Product, c.names)
			if err != nil {
				return in, paramsUnavailableError(err)
			}
		}
		break
	}
	return in, nil
}

// 计划、跳过判断和提交使用同一组输入。冻结参数按版本读取，实时参数使用现场值加声明默认值。
func (in containerPlanInputs) render(p Project, it *PlanItem, pv version.ProductVersion, values map[string]string) (string, error) {
	rev := in.revisions[it.ServiceName]
	bundle, err := k8s.RenderManifests([]byte(rev.Content), k8s.RenderOptions{
		EnvID: p.EnvID, Product: p.Product, ServiceName: it.ServiceName, RevisionID: rev.ID,
		Namespace: in.namespace, RegistryHost: in.registry, Replicas: it.Replicas, Spec: it.Spec,
		Params: site.ParamsForService(values, it.ToVersionID, it.ServiceName, "container"), VersionArtifacts: pv.Artifacts,
	})
	return bundle.RenderDigest, err
}

// 预览从一个快照绑定执行输入，写计划时只补充待确认数量。提议不参与渲染和执行摘要。
type containerPlan struct {
	names   []string
	items   []*PlanItem
	pending map[string]int
}

func (s *Service) planContainers(ctx context.Context, p Project, fresh []PlanItem, versions map[string]version.ProductVersion) (containerPlan, error) {
	var c containerPlan
	for i := range fresh {
		it := &fresh[i]
		if it.TargetKind == "container" && it.PlanIssue == "" && it.Action != ActionRemove && needsExecution(*it) {
			c.items = append(c.items, it)
			c.names = append(c.names, it.ServiceName)
		}
	}
	if len(c.items) == 0 {
		return c, nil
	}
	in, err := s.containerInputs(ctx, p, c)
	if err != nil {
		return c, err
	}
	c.pending = make(map[string]int, len(c.items))
	byVersion := make(map[string]map[string]string)
	for _, it := range c.items {
		name := it.ServiceName
		rev := in.revisions[name]
		c.pending[name] = rev.Pending
		if rev.ID == "" {
			it.PlanIssue = fmt.Sprintf("容器服务 %s 尚未在当前环境建立已采用的容器清单修订", name)
			continue
		}
		it.ManifestRevisionID = rev.ID
		if it.Action == ActionRollback {
			switch {
			case rev.Historical:
				it.Reason += fmt.Sprintf("。沿用该实例上次成功交付目标版本的清单 R%d", rev.Revision)
			case rev.SourceVersionID != it.ToVersionID:
				it.PlanIssue = fmt.Sprintf("容器服务 %s 没有目标版本的清单回执，请先采用适用于回滚版本的清单", name)
				continue
			default:
				it.Warning = true
				it.Reason += fmt.Sprintf("。未找到该实例上次交付的清单回执，请核对当前采用的清单 R%d", rev.Revision)
			}
		}
		if !in.configured {
			it.PlanIssue = fmt.Sprintf("容器服务 %s 所在环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）", name)
			continue
		}
		pv, ok := versions[it.ToVersionID]
		if !ok {
			return c, planChanged()
		}
		values, ok := byVersion[pv.ID]
		if !ok {
			values = site.ResolveParamDefaults(in.params, pv.Parameters, "container")
			byVersion[pv.ID] = values
		}
		digest, err := in.render(p, it, pv, values)
		if err != nil {
			it.PlanIssue = fmt.Sprintf("容器服务 %s 渲染容器清单失败：%v", name, err)
			continue
		}
		it.RenderDigest, it.ArtifactDigest = digest, digest
		if it.priorRenderDigest != "" {
			if it.priorRenderDigest == it.RenderDigest {
				it.skip("当前部署方式使用的内容和容器渲染结果均无变化，跳过升级")
			} else {
				it.DiffCategories = []string{"容器渲染结果"}
				it.Reason = "即将下发的容器清单与现网不同，按当前修订和现场参数升级"
			}
		}
	}
	return c, nil
}

// 未启动的升级工程可能只因渲染结果与现网相同而跳过某个容器。该项不会进入待执行列表，
// 在详情和受理时仍要复核。保留旧部署方式、已成功或人工豁免的项目不重新判断。
func (s *Service) changedSkippedContainers(ctx context.Context, tx *sql.Tx, p Project, items []PlanItem, lock bool) (bool, error) {
	var c containerPlan
	for i := range items {
		it := &items[i]
		if it.Action == ActionSkip && it.TargetKind == "container" && it.ManifestRevisionID != "" && !it.Waived {
			c.items = append(c.items, it)
			c.names = append(c.names, it.ServiceName)
		}
	}
	if len(c.items) == 0 {
		return false, nil
	}
	in, err := s.containerInputsTx(ctx, tx, p, c, lock)
	if err != nil {
		return false, err
	}
	if !in.configured {
		return true, nil
	}
	pv, err := version.RenderInputsTx(ctx, tx, p.TargetVersionID)
	if err != nil {
		return false, err
	}
	values := site.ResolveParamDefaults(in.params, pv.Parameters, "container")
	for _, it := range c.items {
		if it.ToVersionID != p.TargetVersionID || in.revisions[it.ServiceName].ID != it.ManifestRevisionID {
			return true, nil
		}
		if digest, err := in.render(p, it, pv, values); err != nil || digest != it.RenderDigest {
			return true, nil
		}
	}
	return false, nil
}

func (c containerPlan) proposeTx(ctx context.Context, tx *sql.Tx, p Project, actor string) error {
	if len(c.items) == 0 {
		return nil
	}
	if p.plansTargets() {
		pending, err := k8s.ProposeBaselinesTx(ctx, tx, p.EnvID, p.Product, p.TargetVersionID, c.names, actor)
		if err != nil {
			return &GateError{Status: http.StatusConflict, Message: "未能准备所选服务的容器清单，请核对产品版本后重新生成计划"}
		}
		maps.Copy(c.pending, pending)
	}
	for _, it := range c.items {
		n := c.pending[it.ServiceName]
		if n == 0 {
			continue
		}
		if it.ManifestRevisionID == "" {
			it.PlanIssue += fmt.Sprintf("，请先采用 %d 条待确认提议中的一条", n)
		} else if it.PlanIssue == "" {
			if strings.TrimSpace(it.Reason) != "" {
				it.Reason += "；"
			}
			it.Reason += fmt.Sprintf("另有 %d 条待确认的容器清单修订提议，本计划按已采用的修订执行", n)
		}
	}
	return nil
}
