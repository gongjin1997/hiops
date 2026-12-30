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
	"hiops/internal/httpx"
)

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
 LEFT JOIN delivery_k8s_manifest_revisions r ON r.service_name=p.name AND r.environment_id=$1 AND r.status='active'
 WHERE p.revision<>coalesce(r.id,''))`, p.EnvID, pq.Array(services), pq.Array(planned)).Scan(&changed)
	return changed, err
}

// Both a first dispatch and a retry must still use the adopted revision
// and reproduce the planned rendering with the exact snapshot they submit.
// A pending proposal is advisory while a valid adopted revision exists.
func (s *Service) validateContainersTx(ctx context.Context, tx *sql.Tx, p Project, items []PlanItem, versions map[string]version.ProductVersion, plain map[string]string) error {
	var services []string
	for _, it := range items {
		if it.TargetKind != "container" || it.Action == ActionRemove {
			continue
		}
		if strings.TrimSpace(it.ManifestRevisionID) == "" || strings.TrimSpace(it.RenderDigest) == "" {
			return manifestConflict(it.ServiceName, "K8S_MANIFEST_UNBOUND",
				fmt.Sprintf("容器服务 %s 的计划项缺少清单修订绑定，请重新生成计划", it.ServiceName),
				fmt.Sprintf("服务 %s 未绑定容器清单修订摘要", it.ServiceName))
		}
		services = append(services, it.ServiceName)
	}
	if len(services) == 0 {
		return nil
	}
	active, err := k8s.LockActiveRevisionsTx(ctx, tx, p.EnvID, services)
	if err != nil {
		return planWriteError()
	}
	cluster, ok, err := environment.ResolveK8sCluster(ctx, tx, s.CredentialKey, p.EnvID)
	if err != nil || !ok {
		return &GateError{
			Status:  http.StatusUnprocessableEntity,
			Message: "当前环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）",
			Violations: []httpx.GateViolation{{
				Gate: "k8s_cluster", Code: "K8S_CLUSTER_UNCONFIGURED", Message: "当前环境尚未配置容器集群", Target: services[0],
			}},
		}
	}
	for _, it := range items {
		if it.TargetKind != "container" || it.Action == ActionRemove {
			continue
		}
		rev := active[it.ServiceName]
		if rev.ID != it.ManifestRevisionID {
			return manifestConflict(it.ServiceName, "K8S_MANIFEST_REVISION_CHANGED",
				fmt.Sprintf("容器服务 %s 的生效清单修订在计划生成后已变更，请重新规划后再执行", it.ServiceName),
				"计划绑定的容器清单修订已不是当前生效修订")
		}
		pv, ok := versions[it.ToVersionID]
		if !ok {
			return planChanged()
		}
		bundle, err := k8s.RenderManifests([]byte(rev.Content), k8s.RenderOptions{
			EnvID: p.EnvID, ServiceName: it.ServiceName, RevisionID: rev.ID,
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
