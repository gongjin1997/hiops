package k8s

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	"hiops/internal/deploy/step"
	"hiops/internal/environment"
	"hiops/internal/httpx"
)

type resourceOwner struct{ env, product, service string }

func (o resourceOwner) valid() bool { return o.env != "" && o.product != "" && o.service != "" }

func ownerOf(doc map[string]any) resourceOwner {
	meta, _ := doc["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	if labels[LabelManagedBy] != "hiops" {
		return resourceOwner{}
	}
	env, _ := labels[LabelEnv].(string)
	service, _ := labels[LabelService].(string)
	product, _ := annotations[AnnotationProduct].(string)
	return resourceOwner{env, product, service}
}

type workloadReader struct {
	client   *http.Client
	cluster  environment.ResolvedK8sCluster
	owner    resourceOwner
	revision string
}

// 读集群规格、部署轮询和调测共用一次读取和同一组就绪条件。
type WorkloadStatus struct {
	Applied LiveWorkloadSpec  `json:"applied" label:"已下发的规格"`
	Current *LiveWorkloadSpec `json:"current,omitempty" label:"当前状态，找不到对象时为空"`
	Ready   bool              `json:"ready" label:"已就绪"`
	Failed  bool              `json:"failed" label:"任务已确认失败"`
}

type ServiceWorkloads struct {
	AppliedRunID string           `json:"appliedRunId" label:"最近一次成功的部署执行编号"`
	Items        []WorkloadStatus `json:"items" label:"工作负载"`
}

const changedWorkload = httpx.Rejection("集群对象归属或修订已变化，请核对当前部署记录")

func (r workloadReader) read(ctx context.Context, w TrackedWorkload) (WorkloadStatus, error) {
	var state WorkloadStatus
	doc, ok, err := getResource(ctx, r.client, r.cluster, w.Kind, w.Namespace, w.Name)
	if err != nil || !ok {
		return state, err
	}
	meta, _ := doc["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	if !r.owner.valid() || ownerOf(doc) != r.owner || r.revision == "" || labels[LabelRevision] != r.revision ||
		w.UID != "" && meta["uid"] != w.UID {
		return state, changedWorkload
	}
	live := extractLiveWorkloadSpec(w.Kind, w.Namespace, w.Name, doc)
	state.Current = &live
	status, _ := doc["status"].(map[string]any)
	observed := asInt64(status["observedGeneration"]) >= max(w.ExpectedGeneration, live.Generation)
	switch w.Kind {
	case "Deployment", "StatefulSet":
		// 旧副本仍在运行时，只看 readyReplicas 会把尚未更新的服务当作就绪。
		desired := w.DesiredReplicas
		state.Ready = observed && desired > 0 && live.DesiredReplicas == desired &&
			asInt(status["replicas"]) == desired && asInt(status["updatedReplicas"]) == desired && live.ReadyReplicas == desired
		if w.Kind == "StatefulSet" && status["currentRevision"] != nil && status["updateRevision"] != nil {
			current, _ := status["currentRevision"].(string)
			state.Ready = state.Ready && current != "" && status["updateRevision"] == current
		}
	case "DaemonSet":
		live.DesiredReplicas = asInt(status["desiredNumberScheduled"])
		live.ReadyReplicas = asInt(status["numberReady"])
		state.Ready = observed && live.DesiredReplicas > 0 && asInt(status["updatedNumberScheduled"]) >= live.DesiredReplicas && live.ReadyReplicas >= live.DesiredReplicas
	case "Job":
		live.ReadyReplicas = asInt(status["succeeded"])
		// 单个 Pod 的失败不代表 Job 已用完重试次数。
		conditions, _ := status["conditions"].([]any)
		for _, raw := range conditions {
			cond, _ := raw.(map[string]any)
			if cond["status"] == "True" && (cond["type"] == "Failed" || cond["type"] == "FailureTarget") {
				state.Failed = true
			}
		}
		state.Ready = !state.Failed && live.DesiredReplicas == w.DesiredReplicas && live.ReadyReplicas >= live.DesiredReplicas && asInt(status["active"]) == 0
	}
	return state, nil
}

// 集群读取失败时保留轮询，直至恢复或达到工程设置的超时。多对象服务优先用可扩容的工作负载登记台账。
func (r *k8sRolloutReceipt) readiness(ctx context.Context, cluster environment.ResolvedK8sCluster) (bool, error, *LiveWorkloadSpec) {
	client, err := environment.BuildK8sHTTPClient(cluster, 15*time.Second)
	if err != nil {
		return false, nil, nil
	}
	reader := workloadReader{client, cluster, resourceOwner{r.EnvID, r.Product, r.ServiceName}, r.RevisionID}
	var primary *LiveWorkloadSpec
	ready := len(r.Workloads) > 0
	for _, w := range r.Workloads {
		state, err := reader.read(ctx, w)
		if errors.Is(err, changedWorkload) {
			return false, err, nil
		}
		if err != nil {
			return false, nil, nil
		}
		if state.Failed {
			return false, fmt.Errorf("容器任务 %s 执行失败", docKey(w.Kind, w.Namespace, w.Name)), state.Current
		}
		ready = ready && state.Ready
		if state.Current != nil && (primary == nil || w.Kind == "Deployment" || w.Kind == "StatefulSet") {
			primary = state.Current
		}
	}
	return ready, nil, primary
}

// 调测还需核对工程冻结的版本和部署结果，现网实例页直接读取当前记录。
type WorkloadSource struct {
	EnvID, Product, Service              string
	VersionID, ExecutionID, RenderDigest string
	Replicas                             int
}

func (s WorkloadSource) current(ctx context.Context, db *sql.DB, snap AppliedSnapshot) error {
	var current bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM delivery_live_inventory i
 JOIN delivery_k8s_applied_snapshots a USING(environment_id,product,service_name)
 WHERE i.environment_id=$1 AND i.product=$2 AND i.service_name=$3 AND i.target_kind='container' AND i.target_key=$4
   AND i.last_execution_id=a.applied_run_id AND a.applied_run_id=$5
   AND i.artifact_digest=a.render_digest AND a.render_digest=$6 AND a.revision_id=$7
   AND ($8='' OR i.version_id=$8))`, s.EnvID, s.Product, s.Service, step.ContainerTargetKey(s.Product, s.Service), snap.AppliedRunID, snap.RenderDigest, snap.RevisionID, s.VersionID).Scan(&current)
	if err != nil {
		return err
	}
	if !current {
		return httpx.Rejection("现网实例与清单的部署记录不一致，请刷新后核对")
	}
	return nil
}

func (s WorkloadSource) Read(ctx context.Context, db *sql.DB, credentialKey, target string) (ServiceWorkloads, error) {
	var out ServiceWorkloads
	snap, found, err := LoadAppliedSnapshot(ctx, db, s.EnvID, s.Product, s.Service)
	if err != nil {
		return out, err
	}
	if !found {
		return out, httpx.Rejection("该服务没有已下发的容器清单")
	}
	digest, err := renderedDigest(snap.RenderedDocs)
	if err != nil || snap.AppliedRunID == "" || digest != snap.RenderDigest ||
		s.RenderDigest != "" && s.RenderDigest != digest || s.ExecutionID != "" && s.ExecutionID != snap.AppliedRunID {
		return out, httpx.Rejection("工作负载清单与本次部署结果不一致，请核对部署记录")
	}
	out.AppliedRunID = snap.AppliedRunID
	for _, doc := range snap.RenderedDocs {
		kind, ns, name := docIdentity(doc, snap.Namespace)
		if !isRolloutTrackedKind(kind) || target != "" && target != name && target != docKey(kind, ns, name) {
			continue
		}
		spec := extractLiveWorkloadSpec(kind, ns, name, doc)
		if s.Replicas > 0 && (kind == "Deployment" || kind == "StatefulSet") && spec.DesiredReplicas != s.Replicas {
			return out, httpx.Rejection("工作负载的副本数与计划不符，请核对部署记录")
		}
		out.Items = append(out.Items, WorkloadStatus{Applied: spec})
	}
	if len(out.Items) == 0 {
		return out, httpx.Rejection("已下发的清单中未找到可检查的工作负载")
	}
	if target != "" && len(out.Items) != 1 {
		return out, httpx.Rejection("工作负载名称不唯一，请使用 类型/命名空间/名称")
	}
	cluster, ok, err := environment.ResolveK8sCluster(ctx, db, credentialKey, s.EnvID)
	if err != nil {
		return out, err
	}
	if !ok {
		return out, httpx.Rejection("当前环境尚未配置已启用的 Kubernetes 集群集成")
	}
	client, err := environment.BuildK8sHTTPClient(cluster, 15*time.Second)
	if err != nil {
		return out, err
	}
	reader := workloadReader{client, cluster, resourceOwner{s.EnvID, s.Product, s.Service}, snap.RevisionID}
	for i, item := range out.Items {
		a := item.Applied
		state, err := reader.read(ctx, TrackedWorkload{Kind: a.Kind, Namespace: a.Namespace, Name: a.Name, DesiredReplicas: a.DesiredReplicas})
		if err != nil {
			return ServiceWorkloads{}, err
		}
		state.Applied = a
		out.Items[i] = state
	}
	if err := s.current(ctx, db, snap); err != nil {
		return ServiceWorkloads{}, err
	}
	return out, nil
}
