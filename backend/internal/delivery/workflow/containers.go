package workflow

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/environment"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// 回滚取历史清单和验收封存共用回执核对条件。i、r、s、t 分别是计划、执行、步骤和目标。
const containerReceiptSQL = `t.target_kind=i.target_kind AND s.executor_type='containerDeploy'
     AND s.input_json->'managedByWorkflow'='true'::jsonb AND s.input_json->>'product'=r.service_name
     AND s.input_json->>'versionId'=i.to_version_id AND s.input_json->>'version'=i.to_version
     AND i.manifest_revision_id<>'' AND s.input_json->>'manifestRevisionId'=i.manifest_revision_id
     AND i.render_digest<>'' AND s.input_json->>'expectedRenderDigest'=i.render_digest
     AND t.output_json->>'revisionId'=i.manifest_revision_id AND t.output_json->>'renderDigest'=i.render_digest
     AND coalesce(t.output_json->'rolledBack','false'::jsonb)='false'::jsonb`

// 只认同一环境、产品、实例和目标版本的成功回执。预览和受理各核对一次。
// 上次成功记录缺少执行证据时不得改用另一份清单。
func (p Project) containerRevisions(ctx context.Context, tx *sql.Tx, items []*PlanItem, lock bool, key string) (map[string]site.PlanRevision, error) {
	sel := site.RevisionSelection{Product: p.Product, ForShare: lock}
	var targets, versions pq.StringArray
	for _, it := range items {
		sel.Services = append(sel.Services, it.ServiceName)
		if it.Action == ActionRollback {
			targets = append(targets, it.TargetKey)
			versions = append(versions, it.ToVersionID)
		}
	}
	if p.Scenario == ScenarioRollback {
		if len(targets) != len(items) {
			return nil, planChanged()
		}
		sel.Pinned = map[string]string{}
		err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
			var name, id string
			var verified bool
			if err := rows.Scan(&name, &id, &verified); err != nil {
				return err
			}
			if !verified {
				return manifestConflict(name, "K8S_HISTORY_UNAVAILABLE", "无法核对目标版本上次成功使用的清单，请检查已有的交付记录", "容器部署回执与历史计划不一致")
			}
			sel.Pinned[name] = id
			return nil
		}, `SELECT i.service_name,i.manifest_revision_id,coalesce(
    r.kind=$6 AND r.service_name=$2 AND t.status IN ('succeeded','succeeded_with_warnings')
    AND s.input_json->>'serviceName'=i.service_name AND `+containerReceiptSQL+`,false)
  FROM unnest($3::text[],$4::text[],$5::text[]) w(service,target,version)
  JOIN LATERAL (
   SELECT h.* FROM delivery_v2_plan_items h
   JOIN delivery_v2_projects p ON p.id=h.project_id AND p.environment_id=h.environment_id
   WHERE h.environment_id=$1 AND p.product=$2 AND h.service_name=w.service AND h.target_key=w.target
     AND h.to_version_id=w.version AND h.target_kind='container'
     AND h.action IN ('install','upgrade','rollback','scale_out') AND h.execution_status IN ('succeeded','succeeded_with_warnings')
     AND (NOT h.waived OR h.check_status='waived')
   ORDER BY h.finished_at DESC NULLS LAST,h.id DESC LIMIT 1
  ) i ON true
  LEFT JOIN exec_runs r ON r.id=i.execution_id AND r.environment_id=i.environment_id AND r.source_ref=i.project_id
  LEFT JOIN exec_steps s ON s.id=i.execution_step_id AND s.run_id=r.id
  LEFT JOIN exec_targets t ON t.run_id=r.id AND t.step_id=s.id AND t.target_key=i.target_key`,
			p.EnvID, p.Product, pq.Array(sel.Services), targets, versions, execution.KindDeliveryPlan)
		if err != nil {
			if _, ok := err.(*GateError); ok {
				return nil, err
			}
			return nil, planWriteError()
		}
	}
	read, err := sel.Read(ctx, tx, p.EnvID, key)
	if err != nil {
		return nil, planWriteError()
	}
	return read, nil
}

// 详情也要指出必须重新规划。仅有待确认提议不改变生效修订，
// 重新规划保留的成功项不再部署，不和后来采用的清单比较。
func changedManifest(ctx context.Context, tx *sql.Tx, p Project) (bool, error) {
	var services, planned []string
	for _, it := range p.PlanItems {
		if it.TargetKind == "container" && it.Action != ActionRemove && needsExecution(it) {
			services = append(services, it.ServiceName)
			planned = append(planned, it.ManifestRevisionID)
		}
	}
	if len(services) == 0 {
		return false, nil
	}
	var changed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT FROM unnest($2::text[],$3::text[]) p(name,revision)
 LEFT JOIN delivery_k8s_manifest_revisions r ON r.service_name=p.name AND r.environment_id=$1 AND r.product=$4 AND r.status='active'
 WHERE p.revision<>coalesce(r.id,''))`, p.EnvID, pq.Array(services), pq.Array(planned), p.Product).Scan(&changed)
	return changed, err
}

// Both a first dispatch and a retry must still use the adopted revision
// and reproduce the planned rendering with the exact snapshot they submit.
// A pending proposal is advisory while a valid adopted revision exists.
func (s *Service) validateContainersTx(ctx context.Context, tx *sql.Tx, p Project, items []PlanItem, versions map[string]version.ProductVersion, plain map[string]string) error {
	var selected []*PlanItem
	for i := range items {
		it := &items[i]
		if it.TargetKind != "container" || it.Action == ActionRemove {
			continue
		}
		if strings.TrimSpace(it.ManifestRevisionID) == "" || strings.TrimSpace(it.RenderDigest) == "" {
			return manifestConflict(it.ServiceName, "K8S_MANIFEST_UNBOUND",
				fmt.Sprintf("容器服务 %s 的计划项缺少清单修订绑定，请重新生成计划", it.ServiceName),
				fmt.Sprintf("服务 %s 未绑定容器清单修订摘要", it.ServiceName))
		}
		selected = append(selected, it)
	}
	if len(selected) == 0 {
		return nil
	}
	chosen, err := p.containerRevisions(ctx, tx, selected, true, s.CredentialKey)
	if err != nil {
		return err
	}
	cluster, ok, err := environment.ResolveK8sCluster(ctx, tx, s.CredentialKey, p.EnvID)
	if err != nil || !ok {
		return &GateError{
			Status:  http.StatusUnprocessableEntity,
			Message: "当前环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）",
			Violations: []httpx.GateViolation{{
				Gate: "k8s_cluster", Code: "K8S_CLUSTER_UNCONFIGURED", Message: "当前环境尚未配置容器集群", Target: selected[0].ServiceName,
			}},
		}
	}
	in := containerPlanInputs{revisions: chosen, namespace: cluster.Namespace, registry: cluster.ImageRegistryHost}
	for _, it := range selected {
		rev := chosen[it.ServiceName]
		if rev.ID != it.ManifestRevisionID {
			return manifestConflict(it.ServiceName, "K8S_MANIFEST_REVISION_CHANGED",
				fmt.Sprintf("容器服务 %s 使用的清单修订已变化，请重新规划后再执行", it.ServiceName),
				"计划绑定的修订与本次要用的清单不一致")
		}
		pv, ok := versions[it.ToVersionID]
		if !ok {
			return planChanged()
		}
		digest, err := in.render(p, it, pv, plain)
		if err != nil || !strings.EqualFold(digest, it.RenderDigest) {
			return manifestConflict(it.ServiceName, "K8S_RENDER_DIGEST_MISMATCH",
				fmt.Sprintf("容器服务 %s 的容器清单重新渲染摘要与冻结计划不一致，请重新规划后再执行", it.ServiceName),
				"容器清单或参数在计划生成后已变更，拒绝执行")
		}
	}
	return nil
}

func manifestConflict(service, code, message, detail string) error {
	return &GateError{
		Status: http.StatusConflict, Message: message,
		Violations: []httpx.GateViolation{{Gate: "k8s_manifest", Code: code, Message: detail, Target: service}},
	}
}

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
	in.revisions, err = p.containerRevisions(ctx, tx, c.items, lock, s.CredentialKey)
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

// 创建工程和改变范围时就能核对清单。只加载选中服务的部署方式，
// 沿用版本的目标判定和环境绑定，不写入默认绑定，不替用户采用修订。
func (s *Service) prepareProjectManifestsTx(ctx context.Context, tx *sql.Tx, env, product, scenario, versionID string, selected []string, actor string) error {
	if scenario != ScenarioDeploy && scenario != ScenarioUpgrade {
		return nil
	}
	if err := site.LockPlanning(ctx, tx, env, product); err != nil {
		return planWriteError()
	}
	var containers []string
	err := store.EachRow(ctx, tx, func(row *sql.Rows) error {
		var svc version.ServiceSpec
		var choice string
		if err := row.Scan(&svc.Name, &svc.DeployMode, &choice); err != nil {
			return err
		}
		if svc.TargetKind(choice) == "container" {
			containers = append(containers, svc.Name)
		}
		return nil
	}, `SELECT v.service_name,v.deploy_mode,coalesce(b.target_kind,'')
 FROM delivery_version_services v
 LEFT JOIN delivery_site_service_bindings b ON b.environment_id=$1 AND b.product=$2 AND b.service_name=v.service_name
 WHERE v.version_id=$3 AND v.deploy_mode IN ('container','dual')
 AND (cardinality($4::text[])=0 OR v.service_name=ANY($4::text[]))`, env, product, versionID, store.TextList(selected))
	if err != nil {
		return planWriteError()
	}
	if len(containers) > 0 {
		if _, err := k8s.ProposeBaselinesTx(ctx, tx, s.VersionService, env, product, versionID, containers, actor); err != nil {
			return planWriteError()
		}
	}
	return nil
}

func (c containerPlan) proposeTx(ctx context.Context, tx *sql.Tx, versions *version.Service, p Project, actor string) error {
	if len(c.items) == 0 {
		return nil
	}
	if p.plansTargets() {
		pending, err := k8s.ProposeBaselinesTx(ctx, tx, versions, p.EnvID, p.Product, p.TargetVersionID, c.names, actor)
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
