package k8s

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/deploy/step"
	"hiops/internal/environment"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// ContainerDeployExecutor implements execution.StepExecutor for platform-controlled
// asynchronous Kubernetes container service deployment (Decision D1 / P5-20 #4 / B24).
type ContainerDeployExecutor struct {
	DB            *sql.DB
	CredentialKey string
	SiteService   *site.Service
}

func (e *ContainerDeployExecutor) Type() string       { return "containerDeploy" }
func (e *ContainerDeployExecutor) TargetsHosts() bool { return false }

func (e *ContainerDeployExecutor) Descriptor() execution.ExecutorDescriptor {
	return execution.ExecutorDescriptor{
		Type:         "containerDeploy",
		DisplayName:  "容器服务部署",
		Category:     "container",
		TargetsHosts: false,
		Description:  "平台服务端引用环境容器清单修订、代入参数快照渲染、服务端应用提交、异步跟踪滚动与整服务回滚",
		Available:    true,
		Implemented:  true,
		Requires:     []string{"k8s_cluster"},
	}
}

func (e *ContainerDeployExecutor) IdempotencyKey(req execution.DispatchRequest) string {
	if req.IdempotencyKey != "" {
		return req.IdempotencyKey
	}
	return execution.DefaultIdempotencyKey(req)
}

type containerDeployStepInput struct {
	step.ContainerDeploy
	VersionID            string `json:"versionId"`
	Version              string `json:"version"`
	ExpectedRenderDigest string `json:"expectedRenderDigest"`
	ParamSnapshotID      string `json:"paramSnapshotId"`
	ManagedByWorkflow    bool   `json:"managedByWorkflow"`
}

// k8sRolloutReceipt is persisted in exec_targets.receipt_json so asynchronous Query/Cancel
// survives platform restarts and allows M3 container services to roll out concurrently.
type k8sRolloutReceipt struct {
	EnvID             string            `json:"envId"`
	Product           string            `json:"product"`
	ServiceName       string            `json:"serviceName"`
	VersionID         string            `json:"versionId,omitempty"`
	Version           string            `json:"version,omitempty"`
	RevisionID        string            `json:"revisionId"`
	RenderDigest      string            `json:"renderDigest"`
	Namespace         string            `json:"namespace"`
	Submitted         []SubmittedObject `json:"submitted"`
	RewrittenImages   []string          `json:"rewrittenImages"`
	Workloads         []TrackedWorkload `json:"workloads"`
	RenderedDocs      []map[string]any  `json:"renderedDocs"`
	DeadlineUnixMilli int64             `json:"deadlineUnixMilli"`
	ManagedByWorkflow bool              `json:"managedByWorkflow"`
	RunID             string            `json:"runId"`
	TargetID          string            `json:"targetId"`
	AttemptNo         int               `json:"attemptNo"`
	SavePending       bool              `json:"savePending,omitempty"`
	Canceled          bool              `json:"canceled,omitempty"`
	RolledBack        bool              `json:"rolledBack,omitempty"`
	CancelMessage     string            `json:"cancelMessage,omitempty"`
}

func parseContainerStep(raw json.RawMessage) (containerDeployStepInput, error) {
	var in containerDeployStepInput
	if err := httpx.StrictJSON(bytes.NewReader(raw), &in); err != nil {
		return in, errors.New("containerDeploy 步骤参数无效，请使用已保存的容器清单修订和参数快照")
	}
	if strings.TrimSpace(in.Product) == "" || strings.TrimSpace(in.Product) != in.Product || strings.ContainsAny(in.Product+in.ServiceName, "/\r\n\x00") {
		return in, errors.New("containerDeploy 步骤必须指定有效的产品和服务")
	}
	in.ServiceName = strings.TrimSpace(in.ServiceName)
	in.ManifestRevisionID = strings.TrimSpace(in.ManifestRevisionID)
	if in.ServiceName == "" {
		return in, errors.New("containerDeploy 步骤必须指定 serviceName")
	}
	if in.ManifestRevisionID == "" {
		return in, errors.New("containerDeploy 步骤必须通过 manifestRevisionId 引用已保存的容器清单修订")
	}
	return in, nil
}

func (e *ContainerDeployExecutor) Validate(_ context.Context, raw json.RawMessage) error {
	_, err := parseContainerStep(raw)
	return err
}

func (e *ContainerDeployExecutor) ExpandTargets(_ context.Context, req execution.ExpandRequest) ([]execution.TargetSpec, error) {
	in, err := parseContainerStep(req.StepInput)
	if err != nil {
		return nil, err
	}
	return []execution.TargetSpec{{Kind: execution.TargetContainer, Key: step.ContainerTargetKey(in.Product, in.ServiceName), ServiceName: in.ServiceName}}, nil
}

// Dispatch renders the referenced container manifest revision from DB + frozen parameter
// snapshot, verifies the frozen renderDigest, submits all objects via Server-Side Apply,
// and returns immediately (Done: false) whenever workloads need asynchronous rollout tracking.
func (e *ContainerDeployExecutor) Dispatch(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	in, err := parseContainerStep(req.StepInput)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	envID := req.EnvID
	cluster, ok, err := environment.ResolveK8sCluster(ctx, e.DB, e.CredentialKey, envID)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	if !ok {
		return execution.DispatchResult{}, errors.New("当前环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）")
	}

	rev, err := GetRevisionByID(ctx, e.DB, envID, in.Product, in.ServiceName, in.ManifestRevisionID, e.CredentialKey)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return execution.DispatchResult{}, fmt.Errorf("容器清单修订 %s 不存在或不属于环境 %s / 产品 %s / 服务 %s", in.ManifestRevisionID, envID, in.Product, in.ServiceName)
		}
		return execution.DispatchResult{}, err
	}

	if rev.Status != RevisionStatusActive && rev.Status != RevisionStatusSuperseded {
		return execution.DispatchResult{}, errors.New("所选容器清单修订未被采用")
	}
	if in.VersionID != "" {
		var found bool
		if err := e.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 `+containerCatalog+` AND v.id=$4 AND v.version=$5)`, envID, in.ServiceName, in.Product, in.VersionID, in.Version).Scan(&found); err != nil {
			return execution.DispatchResult{}, err
		}
		if !found {
			return execution.DispatchResult{}, errors.New("容器服务与交付版本不一致")
		}
	}

	// 交付工程只从冻结的参数快照读取参数。
	params := map[string]string{}
	if in.ManagedByWorkflow || in.ParamSnapshotID != "" {
		if !in.ManagedByWorkflow || req.TargetKind != execution.TargetContainer || e.SiteService == nil {
			return execution.DispatchResult{}, errors.New("容器参数快照需要关联交付工程")
		}
		params, err = e.SiteService.StepParameters(ctx, req, site.ParameterSource{
			Product: in.Product, VersionID: in.VersionID, Version: in.Version, ServiceName: in.ServiceName, SnapshotID: in.ParamSnapshotID,
		})
		if err != nil {
			return execution.DispatchResult{}, fmt.Errorf("加载容器部署参数快照失败: %w", err)
		}
	}

	// Load target version's image artifacts (if versionId specified) for versioned image rewrite.
	var versionArts []version.ArtifactEntry
	if strings.TrimSpace(in.VersionID) != "" && e.DB != nil {
		arts, aerr := loadImageArtifacts(ctx, e.DB, strings.TrimSpace(in.VersionID), in.ServiceName)
		if aerr != nil {
			return execution.DispatchResult{}, fmt.Errorf("读取版本制品清单失败: %w", aerr)
		}
		versionArts = arts
	}

	ns := strings.TrimSpace(in.Namespace)
	if ns == "" {
		ns = cluster.Namespace
	}
	if ns == "" {
		ns = "default"
	}
	regHost := strings.TrimSpace(in.RegistryHost)
	if regHost == "" {
		regHost = cluster.ImageRegistryHost
	}

	bundle, err := RenderManifests([]byte(rev.Content), RenderOptions{
		EnvID:            envID,
		Product:          in.Product,
		ServiceName:      in.ServiceName,
		RevisionID:       rev.ID,
		Namespace:        ns,
		Replicas:         in.Replicas,
		Spec:             in.Spec,
		RegistryHost:     regHost,
		Params:           params,
		VersionArtifacts: versionArts,
	})
	if err != nil {
		return execution.DispatchResult{}, err
	}
	if exp := strings.TrimSpace(in.ExpectedRenderDigest); exp != "" && !strings.EqualFold(exp, bundle.RenderDigest) {
		return execution.DispatchResult{}, fmt.Errorf("服务 %s 容器清单重新渲染摘要（%s）与冻结计划摘要（%s）不一致，拒绝执行", in.ServiceName, bundle.RenderDigest, exp)
	}

	prevSnap, hasPrev, err := LoadAppliedSnapshot(ctx, e.DB, envID, in.Product, in.ServiceName)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	var prevDocs []map[string]any
	if hasPrev {
		prevDocs = prevSnap.RenderedDocs
	}

	submitted, workloads, rolledBack, applyErr := ApplyRenderedObjects(ctx, cluster, bundle.Docs, prevDocs, ns)
	receipt := k8sRolloutReceipt{
		EnvID:             envID,
		Product:           in.Product,
		ServiceName:       in.ServiceName,
		VersionID:         in.VersionID,
		Version:           in.Version,
		RevisionID:        rev.ID,
		RenderDigest:      bundle.RenderDigest,
		Namespace:         ns,
		Submitted:         submitted,
		RewrittenImages:   bundle.RewrittenImages,
		Workloads:         workloads,
		RenderedDocs:      bundle.Docs,
		ManagedByWorkflow: in.ManagedByWorkflow,
		RunID:             req.RunID,
		TargetID:          req.TargetID,
		AttemptNo:         req.AttemptNo,
		RolledBack:        rolledBack,
	}
	if applyErr != nil {
		msg := applyErr.Error()
		if rolledBack {
			msg += "，已自动回滚本次提交的对象"
		}
		return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Output: receipt.output(nil), Message: msg}, nil
	}
	// Non-workload manifests (ConfigMap/Service/Ingress only) settle immediately.
	if len(workloads) == 0 {
		if err := e.recordApplied(ctx, receipt, in.Replicas, in.Spec); err != nil {
			// PATCH already succeeded. Give the kernel a pollable receipt so
			// a storage failure cannot turn into another deployment attempt.
			receipt.SavePending = true
			raw, _ := json.Marshal(receipt)
			return execution.DispatchResult{Done: true, Status: execution.StatusUnconfirmed, ExternalRef: receipt.reference(), Receipt: raw}, err
		}
		return execution.DispatchResult{
			Done:    true,
			Status:  execution.StatusSucceeded,
			Output:  receipt.output(nil),
			Message: fmt.Sprintf("容器服务 %s 清单对象已通过服务端应用提交完成", in.ServiceName),
		}, nil
	}

	// Truly asynchronous return: persist rollout receipt so Query polls readiness across
	// parallel M3 services and platform restarts!
	// 服务或模板可以缩短等待时间，不能延长集群上限。派发后轮询使用同一截止时间。
	seconds := cluster.RolloutTimeoutSeconds
	if in.RolloutTimeoutSeconds > 0 {
		seconds = min(seconds, in.RolloutTimeoutSeconds)
	}
	receipt.DeadlineUnixMilli = time.Now().Add(time.Duration(seconds) * time.Second).UnixMilli()
	rawReceipt, _ := json.Marshal(receipt)
	return execution.DispatchResult{
		Done:        false,
		Status:      execution.StatusRunning,
		ExternalRef: receipt.reference(),
		Receipt:     rawReceipt,
		Message:     fmt.Sprintf("已通过服务端应用提交 %d 个 Kubernetes 对象，等待工作负载滚动就绪", len(submitted)),
	}, nil
}

func (r *k8sRolloutReceipt) reference() string {
	return fmt.Sprintf("k8s:%s:%s:%s", r.EnvID, r.ServiceName, r.RenderDigest[:min(len(r.RenderDigest), 12)])
}

func (r *k8sRolloutReceipt) output(live *LiveWorkloadSpec) json.RawMessage {
	keys := make([]string, len(r.Submitted))
	for i, obj := range r.Submitted {
		keys[i] = obj.Key
	}
	raw, _ := json.Marshal(ApplyResult{AppliedResources: keys, RewrittenImages: r.RewrittenImages, RenderDigest: r.RenderDigest, RevisionID: r.RevisionID, LiveWorkload: live, RolledBack: r.RolledBack})
	return raw
}

// 轮询、补记快照、取消和工程状态同步只认当前目标此次下发的回执。
func readRollout(req execution.QueryRequest) (k8sRolloutReceipt, containerDeployStepInput, bool) {
	var r k8sRolloutReceipt
	in, err := parseContainerStep(req.StepInput)
	if err != nil || decodeObjects(req.Receipt, &r) != nil ||
		r.EnvID == "" || r.EnvID != req.EnvID || r.RunID == "" || r.RunID != req.RunID ||
		r.TargetID == "" || r.TargetID != req.TargetID || r.AttemptNo <= 0 || r.AttemptNo != req.AttemptNo ||
		req.TargetKind != execution.TargetContainer || req.TargetKey != step.ContainerTargetKey(r.Product, r.ServiceName) ||
		r.ServiceName != in.ServiceName || r.RevisionID != in.ManifestRevisionID ||
		r.ManagedByWorkflow != in.ManagedByWorkflow || r.Product != in.Product || r.VersionID != in.VersionID || r.Version != in.Version ||
		r.RenderDigest == "" || r.reference() != req.ExternalRef || len(r.RenderedDocs) == 0 || len(r.Submitted) != len(r.RenderedDocs) ||
		(r.RolledBack && !r.Canceled) {
		return r, in, false
	}
	if expected := strings.TrimSpace(in.ExpectedRenderDigest); expected != "" && !strings.EqualFold(expected, r.RenderDigest) {
		return r, in, false
	}
	if r.SavePending {
		return r, in, r.DeadlineUnixMilli == 0 && len(r.Workloads) == 0
	}
	return r, in, r.DeadlineUnixMilli > 0 && len(r.Workloads) > 0
}

// For a standalone deployment the rollback snapshot and live inventory
// must describe the same successful apply. Workflow deployments publish
// their inventory with the plan item in the kernel callback instead.
func (e *ContainerDeployExecutor) recordApplied(ctx context.Context, r k8sRolloutReceipt, replicas int, spec map[string]string) error {
	snap := AppliedSnapshot{
		EnvID: r.EnvID, Product: r.Product, ServiceName: r.ServiceName, RevisionID: r.RevisionID, RenderDigest: r.RenderDigest,
		Namespace: r.Namespace, RenderedDocs: r.RenderedDocs, AppliedRunID: r.RunID,
	}
	if r.ManagedByWorkflow || e.SiteService == nil {
		if err := SaveAppliedSnapshot(ctx, e.DB, snap); err != nil {
			return fmt.Errorf("保存容器应用快照失败: %w", err)
		}
		return nil
	}
	tx, err := e.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := SaveAppliedSnapshot(ctx, tx, snap); err != nil {
		return fmt.Errorf("保存容器应用快照失败: %w", err)
	}
	if err := e.SiteService.RecordExecutionSuccessTx(ctx, tx, site.LiveInventoryEntry{
		EnvID: r.EnvID, ServiceName: r.ServiceName, TargetKey: step.ContainerTargetKey(r.Product, r.ServiceName), TargetKind: "container",
		Product: r.Product, Version: r.Version, VersionID: r.VersionID, ArtifactDigest: r.RenderDigest,
		RunningReplicas: max(1, replicas), RunningSpec: spec, LastExecutionID: r.RunID,
	}); err != nil {
		return fmt.Errorf("保存容器现网台账失败: %w", err)
	}
	return tx.Commit()
}

// HasPendingRollout distinguishes a pollable rollout from a lost or finished
// attempt. Even after the receipt deadline, Query still has to finish rollback.
func HasPendingRollout(run execution.Run) bool {
	if run.Status != execution.StatusUnconfirmed || run.FinishedAt != nil {
		return false
	}
	for _, step := range run.Steps {
		if step.ExecutorType != "containerDeploy" || step.Status != execution.StatusUnconfirmed || step.FinishedAt != nil {
			continue
		}
		for _, target := range step.Targets {
			if target.TargetKind != execution.TargetContainer || target.Status != execution.StatusUnconfirmed || target.FinishedAt != nil || target.ExternalRef == "" || len(target.Attempts) == 0 {
				continue
			}
			last := target.Attempts[len(target.Attempts)-1]
			if last.Status != execution.StatusRunning && last.Status != execution.StatusUnconfirmed ||
				last.AttemptNo != target.AttemptCount || last.FinishedAt != nil || last.ExternalRef != target.ExternalRef {
				continue
			}
			r, _, ok := readRollout(run.QueryRequest(&step, &target))
			if ok && !r.Canceled && r.ManagedByWorkflow && r.ServiceName == target.ServiceName {
				return true
			}
		}
	}
	return false
}

// Query checks live rollout status in Kubernetes using the persisted receipt (restart-safe).
// When rollout fails or exceeds deadline, rolls back the ENTIRE service to the last-known-good snapshot.
func (e *ContainerDeployExecutor) Query(ctx context.Context, req execution.QueryRequest) (execution.QueryResult, error) {
	receipt, in, valid := readRollout(req)
	if !valid {
		return execution.QueryResult{Status: execution.StatusUnconfirmed, Message: "容器回执与本次执行不一致，保持待核对"}, nil
	}
	if receipt.Canceled {
		msg := receipt.CancelMessage
		if strings.TrimSpace(msg) == "" {
			msg = "容器部署已停止"
		}
		return execution.QueryResult{
			Done:    true,
			Status:  execution.StatusCancelled,
			Output:  receipt.output(nil),
			Message: msg,
		}, nil
	}

	if receipt.SavePending {
		if err := e.recordApplied(ctx, receipt, in.Replicas, in.Spec); err != nil {
			return execution.QueryResult{}, err
		}
		return execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Output: receipt.output(nil), Message: "容器对象已提交，已补记应用结果"}, nil
	}
	cluster, ok, err := environment.ResolveK8sCluster(ctx, e.DB, e.CredentialKey, req.EnvID)
	if err != nil {
		return execution.QueryResult{}, err
	}
	if !ok {
		return execution.QueryResult{}, errors.New("当前环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）")
	}

	ready, failedErr, live := receipt.readiness(ctx, cluster)
	if ready {
		if live == nil {
			return execution.QueryResult{}, errors.New("容器部署没有可核对的工作负载")
		}
		if err := e.recordApplied(ctx, receipt, live.ReadyReplicas, live.RunningSpec); err != nil {
			return execution.QueryResult{}, err
		}
		return execution.QueryResult{
			Done:    true,
			Status:  execution.StatusSucceeded,
			Output:  receipt.output(live),
			Message: fmt.Sprintf("容器服务 %s 已滚动就绪（%d/%d）", receipt.ServiceName, safeReady(live), safeDesired(live)),
		}, nil
	}

	if failedErr != nil || time.Now().UnixMilli() >= receipt.DeadlineUnixMilli {
		msg := fmt.Sprintf("容器服务 %s 滚动发布超时未就绪", receipt.ServiceName)
		if failedErr != nil {
			msg = failedErr.Error()
		}
		if !errors.Is(failedErr, changedWorkload) {
			msg += e.rollbackRollout(ctx, cluster, &receipt)
		}
		return execution.QueryResult{Done: true, Status: execution.StatusFailed, Output: receipt.output(live), Message: msg}, nil
	}

	return execution.QueryResult{
		Done:    false,
		Status:  execution.StatusRunning,
		Message: fmt.Sprintf("等待容器服务 %s 滚动就绪（当前 %d/%d）", receipt.ServiceName, safeReady(live), safeDesired(live)),
	}, nil
}

func (e *ContainerDeployExecutor) rollbackRollout(ctx context.Context, cluster environment.ResolvedK8sCluster, r *k8sRolloutReceipt) string {
	prev, found, err := LoadAppliedSnapshot(ctx, e.DB, r.EnvID, r.Product, r.ServiceName)
	if err != nil {
		return "，自动回滚失败：读取上一次成功快照失败: " + err.Error()
	}
	if !found {
		return "（首次安装无上一成功快照，保留对象以便排查后重试）"
	}
	r.RolledBack, err = RollbackServiceObjects(ctx, cluster, prev.RenderedDocs, r.RenderedDocs, r.Submitted, r.Namespace)
	if err != nil {
		return "，自动回滚失败：" + err.Error()
	}
	if !r.RolledBack {
		return "，未执行回滚"
	}
	return "，已自动回滚本次提交的对象"
}

// 取消可能迟于下一次下发。回滚前核对已提交的目标，写回时再核对一次。
func (e *ContainerDeployExecutor) Cancel(ctx context.Context, req execution.CancelRequest) error {
	r, _, valid := readRollout(execution.QueryRequest(req))
	if !valid || r.Canceled {
		return nil
	}
	const current = ` WHERE id=$1 AND run_id=$2 AND step_id=$3 AND attempt_count=$4
 AND external_ref=$5 AND receipt_json=$6 AND status='unconfirmed' AND finished_at IS NULL`
	args := []any{req.TargetID, req.RunID, req.StepID, req.AttemptNo, req.ExternalRef, string(req.Receipt)}
	var active bool
	if err := e.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM exec_targets"+current+")", args...).Scan(&active); err != nil || !active {
		return err
	}
	cluster, ok, err := environment.ResolveK8sCluster(ctx, e.DB, e.CredentialKey, req.EnvID)
	if err != nil {
		return err
	}
	r.Canceled = true
	r.CancelMessage = "已终止容器服务部署"
	if ok {
		r.CancelMessage += e.rollbackRollout(ctx, cluster, &r)
	} else {
		r.CancelMessage += "，但自动回滚失败：当前环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）"
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = e.DB.ExecContext(ctx, "UPDATE exec_targets SET receipt_json=$7,updated_at=now()"+current, append(args, string(raw))...)
	return err
}

func loadImageArtifacts(ctx context.Context, db store.Queryer, versionID, service string) ([]version.ArtifactEntry, error) {
	return store.Rows(ctx, db, func(r *sql.Rows, a *version.ArtifactEntry) error {
		return r.Scan(&a.Type, &a.Name, &a.ServiceName, &a.Version, &a.Path, &a.ChecksumSHA256)
	}, `SELECT artifact_type,name,service_name,artifact_version,rel_path,sha256
 FROM delivery_version_artifacts a JOIN artifact_files f ON f.id=a.file_id WHERE version_id=$1 AND artifact_type='image'
 AND service_name IN ('',$2)`, versionID, service)
}

func safeReady(l *LiveWorkloadSpec) int {
	if l == nil {
		return 0
	}
	return l.ReadyReplicas
}

func safeDesired(l *LiveWorkloadSpec) int {
	if l == nil {
		return 0
	}
	return l.DesiredReplicas
}
