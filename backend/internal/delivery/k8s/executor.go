package k8s

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/environment"
	"hiops/internal/execution"
)

// ContainerDeployExecutor implements execution.StepExecutor for platform-controlled
// asynchronous Kubernetes container service deployment (Decision D1 / P5-20 #4 / B24).
type ContainerDeployExecutor struct {
	DB                *sql.DB
	CredentialKey     string
	SiteService       *site.Service
	LoadParamSnapshot func(ctx context.Context, snapshotID, versionID, serviceName string) (map[string]string, error)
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
	EnvID                 string            `json:"envId"`
	Product               string            `json:"product"`
	ServiceName           string            `json:"serviceName"`
	VersionID             string            `json:"versionId"`
	Version               string            `json:"version"`
	ManifestRevisionID    string            `json:"manifestRevisionId"`
	ExpectedRenderDigest  string            `json:"expectedRenderDigest"`
	ParamSnapshotID       string            `json:"paramSnapshotId"`
	Namespace             string            `json:"namespace"`
	Replicas              int               `json:"replicas"`
	Spec                  map[string]string `json:"spec"`
	RegistryHost          string            `json:"registryHost"`
	RolloutTimeoutSeconds int               `json:"rolloutTimeoutSeconds"`
	ManagedByWorkflow     bool              `json:"managedByWorkflow"`
	// Disallowed legacy fields — explicitly rejected in Validate & Dispatch (P5-20 #4):
	ManifestYAML      string         `json:"manifestYaml,omitempty"`
	ContainerManifest string         `json:"containerManifest,omitempty"`
	Params            map[string]any `json:"params,omitempty"`
}

// k8sRolloutReceipt is persisted in exec_targets.receipt_json so asynchronous Query/Cancel
// survives platform restarts and allows M3 container services to roll out concurrently.
type k8sRolloutReceipt struct {
	EnvID             string            `json:"envId"`
	Product           string            `json:"product,omitempty"`
	ServiceName       string            `json:"serviceName"`
	VersionID         string            `json:"versionId,omitempty"`
	Version           string            `json:"version,omitempty"`
	RevisionID        string            `json:"revisionId"`
	RenderDigest      string            `json:"renderDigest"`
	Namespace         string            `json:"namespace"`
	AppliedResources  []string          `json:"appliedResources"`
	RewrittenImages   []string          `json:"rewrittenImages"`
	Workloads         []TrackedWorkload `json:"workloads"`
	RenderedDocs      []map[string]any  `json:"renderedDocs"`
	DeadlineUnixMilli int64             `json:"deadlineUnixMilli"`
	ManagedByWorkflow bool              `json:"managedByWorkflow"`
	RunID             string            `json:"runId"`
	SavePending       bool              `json:"savePending,omitempty"`
	Canceled          bool              `json:"canceled,omitempty"`
	RolledBack        bool              `json:"rolledBack,omitempty"`
	CancelMessage     string            `json:"cancelMessage,omitempty"`
}

func (e *ContainerDeployExecutor) Validate(_ context.Context, raw json.RawMessage) error {
	var in containerDeployStepInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return fmt.Errorf("containerDeploy 步骤参数 JSON 无效: %w", err)
	}
	if strings.TrimSpace(in.ManifestYAML) != "" || strings.TrimSpace(in.ContainerManifest) != "" {
		return errors.New("containerDeploy 不再接受内联 YAML（manifestYaml / containerManifest），请先保存容器清单修订并通过 manifestRevisionId 引用")
	}
	if len(in.Params) > 0 {
		return errors.New("containerDeploy 不允许在步骤输入中传递明文 params，请使用参数快照（paramSnapshotId）")
	}
	if strings.TrimSpace(in.ServiceName) == "" {
		return errors.New("containerDeploy 步骤必须指定 serviceName")
	}
	if strings.TrimSpace(in.ManifestRevisionID) == "" {
		return errors.New("containerDeploy 步骤必须通过 manifestRevisionId 引用已保存的容器清单修订")
	}
	return nil
}

func (e *ContainerDeployExecutor) ExpandTargets(_ context.Context, req execution.ExpandRequest) ([]execution.TargetSpec, error) {
	var in containerDeployStepInput
	_ = json.Unmarshal(req.StepInput, &in)
	svc := strings.TrimSpace(in.ServiceName)
	if svc == "" {
		svc = req.ServiceName
	}
	if svc == "" {
		svc = req.StepKey
	}
	return []execution.TargetSpec{{
		Kind:        execution.TargetContainer,
		Key:         "container:" + svc,
		ServiceName: svc,
	}}, nil
}

// Dispatch renders the referenced container manifest revision from DB + frozen parameter
// snapshot, verifies the frozen renderDigest, submits all objects via Server-Side Apply,
// and returns immediately (Done: false) whenever workloads need asynchronous rollout tracking.
func (e *ContainerDeployExecutor) Dispatch(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	if err := e.Validate(ctx, req.StepInput); err != nil {
		return execution.DispatchResult{}, err
	}
	var in containerDeployStepInput
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("解析 containerDeploy 输入失败: %w", err)
	}
	envID := strings.TrimSpace(in.EnvID)
	if envID == "" {
		envID = req.EnvID
	}
	cluster, ok, err := environment.ResolveK8sCluster(ctx, e.DB, e.CredentialKey, envID)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	if !ok {
		return execution.DispatchResult{}, errors.New("当前环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）")
	}

	rev, err := GetRevisionByID(ctx, e.DB, envID, in.ServiceName, strings.TrimSpace(in.ManifestRevisionID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return execution.DispatchResult{}, fmt.Errorf("容器清单修订 %s 不存在或不属于环境 %s / 服务 %s", in.ManifestRevisionID, envID, in.ServiceName)
		}
		return execution.DispatchResult{}, err
	}

	// B05 / B24: Resolve parameters strictly from frozen parameter snapshot (never plaintext step params).
	params := map[string]string{}
	if strings.TrimSpace(in.ParamSnapshotID) != "" {
		if e.LoadParamSnapshot == nil {
			return execution.DispatchResult{}, errors.New("未挂载参数快照加载器，无法解密容器部署参数")
		}
		loaded, perr := e.LoadParamSnapshot(ctx, strings.TrimSpace(in.ParamSnapshotID), in.VersionID, in.ServiceName)
		if perr != nil {
			return execution.DispatchResult{}, fmt.Errorf("加载容器部署参数快照失败: %w", perr)
		}
		params = loaded
	}

	// Load target version's image artifacts (if versionId specified) for versioned image rewrite.
	var versionArts []version.ArtifactEntry
	if strings.TrimSpace(in.VersionID) != "" && e.DB != nil {
		arts, aerr := loadVersionArtifacts(ctx, e.DB, strings.TrimSpace(in.VersionID))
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

	prevSnap, hasPrev, err := LoadAppliedSnapshot(ctx, e.DB, envID, in.ServiceName)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	var prevDocs []map[string]any
	if hasPrev {
		prevDocs = prevSnap.RenderedDocs
	}

	appliedRes, workloads, rolledBack, applyErr := ApplyRenderedObjects(ctx, cluster, bundle.Docs, prevDocs, ns)
	if applyErr != nil {
		rawOut, _ := json.Marshal(ApplyResult{
			AppliedResources: appliedRes,
			RewrittenImages:  bundle.RewrittenImages,
			RenderDigest:     bundle.RenderDigest,
			RevisionID:       rev.ID,
			RolledBack:       rolledBack,
		})
		msg := applyErr.Error()
		if rolledBack {
			msg = msg + "；已自动将整个服务回滚至上一次成功的渲染结果"
		}
		return execution.DispatchResult{
			Done:    true,
			Status:  execution.StatusFailed,
			Output:  rawOut,
			Message: msg,
		}, nil
	}

	receipt := k8sRolloutReceipt{
		EnvID:             envID,
		Product:           in.Product,
		ServiceName:       in.ServiceName,
		VersionID:         in.VersionID,
		Version:           in.Version,
		RevisionID:        rev.ID,
		RenderDigest:      bundle.RenderDigest,
		Namespace:         ns,
		AppliedResources:  appliedRes,
		RewrittenImages:   bundle.RewrittenImages,
		Workloads:         workloads,
		RenderedDocs:      bundle.Docs,
		ManagedByWorkflow: in.ManagedByWorkflow,
		RunID:             req.RunID,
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
	rolloutTimeout := time.Duration(in.RolloutTimeoutSeconds) * time.Second
	if rolloutTimeout <= 0 {
		rolloutTimeout = time.Duration(cluster.RolloutTimeoutSeconds) * time.Second
	}
	if rolloutTimeout <= 0 {
		rolloutTimeout = 180 * time.Second
	}
	receipt.DeadlineUnixMilli = time.Now().Add(rolloutTimeout).UnixMilli()
	rawReceipt, _ := json.Marshal(receipt)
	return execution.DispatchResult{
		Done:        false,
		Status:      execution.StatusRunning,
		ExternalRef: receipt.reference(),
		Receipt:     rawReceipt,
		Message:     fmt.Sprintf("已通过服务端应用提交 %d 个 Kubernetes 对象，等待工作负载滚动就绪", len(appliedRes)),
	}, nil
}

func (r *k8sRolloutReceipt) reference() string {
	return fmt.Sprintf("k8s:%s:%s:%s", r.EnvID, r.ServiceName, r.RenderDigest[:min(len(r.RenderDigest), 12)])
}

func (r *k8sRolloutReceipt) output(live *LiveWorkloadSpec) json.RawMessage {
	raw, _ := json.Marshal(ApplyResult{AppliedResources: r.AppliedResources, RewrittenImages: r.RewrittenImages, RenderDigest: r.RenderDigest, RevisionID: r.RevisionID, LiveWorkload: live, RolledBack: r.RolledBack})
	return raw
}

func (r *k8sRolloutReceipt) canResumeSave() bool {
	return r.SavePending && r.DeadlineUnixMilli == 0 && len(r.Workloads) == 0 && len(r.RenderedDocs) > 0 && len(r.AppliedResources) > 0 &&
		r.EnvID != "" && r.ServiceName != "" && r.RunID != "" && r.RevisionID != "" && r.RenderDigest != "" && !r.RolledBack && !r.Canceled
}

// For a standalone deployment the rollback snapshot and live inventory
// must describe the same successful apply. Workflow deployments publish
// their inventory with the plan item in the kernel callback instead.
func (e *ContainerDeployExecutor) recordApplied(ctx context.Context, r k8sRolloutReceipt, replicas int, spec map[string]string) error {
	snap := AppliedSnapshot{
		EnvID: r.EnvID, ServiceName: r.ServiceName, RevisionID: r.RevisionID, RenderDigest: r.RenderDigest,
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
		EnvID: r.EnvID, ServiceName: r.ServiceName, TargetKey: "container:" + r.ServiceName, TargetKind: "container",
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
			// Older kernels could also mark the open attempt unconfirmed
			// when the target deadline elapsed before the rollout deadline.
			open := last.Status == execution.StatusRunning || last.Status == execution.StatusUnconfirmed
			if !open || last.AttemptNo != target.AttemptCount || last.FinishedAt != nil || last.ExternalRef != target.ExternalRef {
				continue
			}
			var r k8sRolloutReceipt
			if json.Unmarshal(target.Receipt, &r) != nil || r.Canceled || r.RolledBack || !r.ManagedByWorkflow ||
				r.EnvID != run.EnvID || r.RunID != run.ID || r.ServiceName != target.ServiceName {
				continue
			}
			if r.SavePending {
				if r.canResumeSave() && r.reference() == target.ExternalRef {
					return true
				}
				continue
			}
			if r.DeadlineUnixMilli > 0 && len(r.Workloads) != 0 && len(r.RenderedDocs) != 0 {
				return true
			}
		}
	}
	return false
}

// Query checks live rollout status in Kubernetes using the persisted receipt (restart-safe).
// When rollout fails or exceeds deadline, rolls back the ENTIRE service to the last-known-good snapshot.
func (e *ContainerDeployExecutor) Query(ctx context.Context, req execution.QueryRequest) (execution.QueryResult, error) {
	var receipt k8sRolloutReceipt
	if len(req.Receipt) == 0 || json.Unmarshal(req.Receipt, &receipt) != nil || receipt.ServiceName == "" {
		return execution.QueryResult{
			Done:    false,
			Status:  execution.StatusUnconfirmed,
			Message: "容器部署缺少有效滚动回执，保持待核对",
		}, nil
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
		var in containerDeployStepInput
		if !receipt.canResumeSave() || receipt.EnvID != req.EnvID || receipt.RunID != req.RunID ||
			receipt.reference() != req.ExternalRef || req.TargetKind != execution.TargetContainer || req.TargetKey != "container:"+receipt.ServiceName ||
			json.Unmarshal(req.StepInput, &in) != nil || in.ServiceName != receipt.ServiceName ||
			strings.TrimSpace(in.ManifestRevisionID) != receipt.RevisionID || in.ManagedByWorkflow != receipt.ManagedByWorkflow ||
			in.Product != receipt.Product || in.VersionID != receipt.VersionID || in.Version != receipt.Version {
			return execution.QueryResult{Status: execution.StatusUnconfirmed, Message: "容器应用记录与本次执行不一致，保持待核对"}, nil
		}
		if err := e.recordApplied(ctx, receipt, in.Replicas, in.Spec); err != nil {
			return execution.QueryResult{}, err
		}
		return execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Output: receipt.output(nil), Message: "容器对象已提交，已补记应用结果"}, nil
	}
	envID := strings.TrimSpace(receipt.EnvID)
	if envID == "" {
		envID = req.EnvID
	}
	cluster, ok, err := environment.ResolveK8sCluster(ctx, e.DB, e.CredentialKey, envID)
	if err != nil {
		return execution.QueryResult{}, err
	}
	if !ok {
		return execution.QueryResult{}, errors.New("当前环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）")
	}

	ready, failedErr, live := CheckWorkloadsReadiness(ctx, cluster, receipt.Workloads)
	if ready {
		if live == nil {
			return execution.QueryResult{}, errors.New("容器部署没有可核对的工作负载")
		}
		receipt.EnvID = envID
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

	timedOut := receipt.DeadlineUnixMilli > 0 && time.Now().UnixMilli() >= receipt.DeadlineUnixMilli
	if failedErr != nil || timedOut {
		rolledBack, rbErr := e.rollbackRollout(ctx, cluster, envID, receipt)
		res := ApplyResult{
			AppliedResources: receipt.AppliedResources,
			RewrittenImages:  receipt.RewrittenImages,
			RenderDigest:     receipt.RenderDigest,
			RevisionID:       receipt.RevisionID,
			LiveWorkload:     live,
			RolledBack:       rolledBack,
		}
		rawOut, _ := json.Marshal(res)
		var msg string
		if failedErr != nil {
			msg = failedErr.Error()
		} else {
			msg = fmt.Sprintf("容器服务 %s 滚动发布超时未就绪", receipt.ServiceName)
		}
		if rbErr != nil {
			msg += "，整服务自动回滚失败：" + rbErr.Error()
		} else if rolledBack {
			msg += "，已自动将整个服务回滚至上一次成功的渲染结果"
		} else {
			msg += "（首次安装无上一成功快照，保留对象以便排查后重试）"
		}
		return execution.QueryResult{
			Done:    true,
			Status:  execution.StatusFailed,
			Output:  rawOut,
			Message: msg,
		}, nil
	}

	return execution.QueryResult{
		Done:    false,
		Status:  execution.StatusRunning,
		Message: fmt.Sprintf("等待容器服务 %s 滚动就绪（当前 %d/%d）", receipt.ServiceName, safeReady(live), safeDesired(live)),
	}, nil
}

func (e *ContainerDeployExecutor) rollbackRollout(ctx context.Context, cluster environment.ResolvedK8sCluster, envID string, receipt k8sRolloutReceipt) (bool, error) {
	prev, found, err := LoadAppliedSnapshot(ctx, e.DB, envID, receipt.ServiceName)
	if err != nil {
		return false, fmt.Errorf("读取上一次成功快照失败: %w", err)
	}
	if !found {
		return false, nil
	}
	return RollbackServiceObjects(ctx, cluster, prev.RenderedDocs, receipt.RenderedDocs, receipt.Namespace)
}

// Cancel stops an in-flight container rollout, rolls back the ENTIRE service to the
// last-known-good snapshot (if any), and marks the persisted receipt canceled so the
// next Query transitions the kernel target to StatusCancelled (P5-20 #4 / B20).
func (e *ContainerDeployExecutor) Cancel(ctx context.Context, req execution.CancelRequest) error {
	if e == nil {
		return nil
	}
	return e.cancelRollout(ctx, req, "已终止容器服务部署")
}

func (e *ContainerDeployExecutor) cancelRollout(ctx context.Context, req execution.CancelRequest, baseMsg string) error {
	var receipt k8sRolloutReceipt
	if len(req.Receipt) == 0 || json.Unmarshal(req.Receipt, &receipt) != nil || receipt.ServiceName == "" {
		return nil
	}
	envID := strings.TrimSpace(receipt.EnvID)
	if envID == "" {
		envID = req.EnvID
	}
	cluster, ok, err := environment.ResolveK8sCluster(ctx, e.DB, e.CredentialKey, envID)
	if err != nil {
		return err
	}
	var rolledBack bool
	msg := baseMsg
	if ok {
		var rbErr error
		rolledBack, rbErr = e.rollbackRollout(ctx, cluster, envID, receipt)
		if rbErr != nil {
			msg += "，但自动回滚失败：" + rbErr.Error()
		} else if rolledBack {
			msg += "并将整个服务回滚至上一次成功的渲染结果"
		} else {
			msg += "（首次部署无上一成功快照，保留当前对象）"
		}
	} else {
		msg += "，但自动回滚失败：当前环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）"
	}
	receipt.Canceled = true
	receipt.RolledBack = rolledBack
	receipt.CancelMessage = msg
	updatedReceipt, _ := json.Marshal(receipt)
	if e.DB != nil && strings.TrimSpace(req.TargetID) != "" {
		_, err = e.DB.ExecContext(ctx, `UPDATE exec_targets SET receipt_json=$2, updated_at=now() WHERE id=$1`, req.TargetID, string(updatedReceipt))
		return err
	}
	return nil
}

func loadVersionArtifacts(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, versionID string) ([]version.ArtifactEntry, error) {
	rows, err := db.QueryContext(ctx, `SELECT artifact_id, artifact_type, name, service_name, artifact_version, rel_path, sha256, size_bytes
FROM delivery_version_artifacts WHERE version_id=$1 ORDER BY artifact_id ASC`, versionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []version.ArtifactEntry
	for rows.Next() {
		var a version.ArtifactEntry
		if err := rows.Scan(&a.ID, &a.Type, &a.Name, &a.ServiceName, &a.Version, &a.Path, &a.ChecksumSHA256, &a.Size); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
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
