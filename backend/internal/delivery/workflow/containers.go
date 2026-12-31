package workflow

import (
	"context"
	"database/sql"
	"fmt"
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
func (p Project) containerRevisions(ctx context.Context, tx *sql.Tx, items []*PlanItem, lock bool) (map[string]site.PlanRevision, error) {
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
	read, err := sel.Read(ctx, tx, p.EnvID)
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
	chosen, err := p.containerRevisions(ctx, tx, selected, true)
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
		bundle, err := k8s.RenderManifests([]byte(rev.Content), k8s.RenderOptions{
			EnvID: p.EnvID, Product: p.Product, ServiceName: it.ServiceName, RevisionID: rev.ID,
			Namespace: cluster.Namespace, RegistryHost: cluster.ImageRegistryHost,
			Replicas: it.Replicas, Spec: it.Spec,
			Params: site.ParamsForService(plain, it.ToVersionID, it.ServiceName, "container"), VersionArtifacts: pv.Artifacts,
		})
		if err != nil || !strings.EqualFold(bundle.RenderDigest, it.RenderDigest) {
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
