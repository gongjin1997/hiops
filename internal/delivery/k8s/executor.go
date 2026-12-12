package k8s

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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
// Kubernetes container service deployment (User Decision D1 / P5-19 / Issue 34).
type ContainerDeployExecutor struct {
	DB            *sql.DB
	CredentialKey string
	KitRoot       string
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
		Description:  "平台服务端直接调用 Kubernetes API 应用清单、改写镜像仓库地址、等待滚动并回写现网台账",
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

func (e *ContainerDeployExecutor) Validate(_ context.Context, raw json.RawMessage) error {
	var in struct {
		ServiceName       string `json:"serviceName"`
		ContainerManifest string `json:"containerManifest"`
		ManifestYAML      string `json:"manifestYaml"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return fmt.Errorf("containerDeploy 步骤参数 JSON 无效: %w", err)
	}
	if strings.TrimSpace(in.ContainerManifest) == "" && strings.TrimSpace(in.ManifestYAML) == "" {
		return errors.New("containerDeploy 步骤必须提供 containerManifest 或 manifestYaml")
	}
	return nil
}

func (e *ContainerDeployExecutor) ExpandTargets(_ context.Context, req execution.ExpandRequest) ([]execution.TargetSpec, error) {
	var in struct {
		ServiceName string `json:"serviceName"`
	}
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

func (e *ContainerDeployExecutor) Dispatch(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
		EnvID                 string            `json:"envId"`
		Product               string            `json:"product"`
		ServiceName           string            `json:"serviceName"`
		VersionID             string            `json:"versionId"`
		Version               string            `json:"version"`
		SourceDir             string            `json:"sourceDir"`
		ContainerManifest     string            `json:"containerManifest"`
		ManifestYAML          string            `json:"manifestYaml"`
		Namespace             string            `json:"namespace"`
		Replicas              int               `json:"replicas"`
		Spec                  map[string]string `json:"spec"`
		RegistryHost          string            `json:"registryHost"`
		RolloutTimeoutSeconds int               `json:"rolloutTimeoutSeconds"`
		ManagedByWorkflow     bool              `json:"managedByWorkflow"`
	}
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
		return execution.DispatchResult{}, errors.New("当前环境与平台尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）")
	}

	var manifestBytes []byte
	if strings.TrimSpace(in.ManifestYAML) != "" {
		manifestBytes = []byte(in.ManifestYAML)
	} else if strings.Contains(in.ContainerManifest, "\n") || strings.Contains(in.ContainerManifest, "apiVersion:") {
		manifestBytes = []byte(in.ContainerManifest)
	} else {
		// B16 #5: Read container manifest exclusively from immutable delivery_version_files and verify SHA-256 (never kit dir!).
		if strings.TrimSpace(in.VersionID) == "" || strings.TrimSpace(in.ServiceName) == "" {
			return execution.DispatchResult{}, errors.New("containerDeploy 缺少 versionId 或 serviceName，无法从版本库读取容器清单")
		}
		_, content, _, ferr := version.LoadVersionFileContent(ctx, e.DB, in.VersionID, in.ServiceName, "container_manifest")
		if ferr != nil {
			return execution.DispatchResult{}, ferr
		}
		manifestBytes = []byte(content)
	}

	opts := ApplyOptions{
		Namespace:    in.Namespace,
		Replicas:     in.Replicas,
		Spec:         in.Spec,
		RegistryHost: in.RegistryHost,
	}
	if in.RolloutTimeoutSeconds > 0 {
		opts.RolloutTimeout = time.Duration(in.RolloutTimeoutSeconds) * time.Second
	}

	res, err := DeployManifests(ctx, cluster, manifestBytes, opts)
	rawOut, _ := json.Marshal(res)
	if err != nil {
		return execution.DispatchResult{
			Done:    true,
			Status:  execution.StatusFailed,
			Output:  rawOut,
			Message: err.Error(),
		}, nil
	}

	// Sync live running replicas & resource specs directly from Kubernetes API into delivery_live_inventory
	// when invoked standalone (for Track-2 delivery workflows, SyncExecution consumes LiveWorkload once so
	// PreviousVersion & ParamSnapshotDigest stay single-source!).
	if !in.ManagedByWorkflow && e.SiteService != nil && res.LiveWorkload != nil && strings.TrimSpace(in.ServiceName) != "" {
		sum := sha256.Sum256(manifestBytes)
		_ = e.SiteService.RecordExecutionSuccess(ctx, site.LiveInventoryEntry{
			EnvID:           envID,
			ServiceName:     in.ServiceName,
			TargetKey:       "container:" + in.ServiceName,
			TargetKind:      "container",
			Product:         in.Product,
			Version:         in.Version,
			VersionID:       in.VersionID,
			ArtifactDigest:  hex.EncodeToString(sum[:]),
			RunningReplicas: res.LiveWorkload.ReadyReplicas,
			RunningSpec:     res.LiveWorkload.RunningSpec,
			LastExecutionID: req.RunID,
		})
	}
	return execution.DispatchResult{
		Done:    true,
		Status:  execution.StatusSucceeded,
		Output:  rawOut,
		Message: fmt.Sprintf("容器服务 %s 已直接经 K8s API 滚动就绪", in.ServiceName),
	}, nil
}

func (e *ContainerDeployExecutor) Query(_ context.Context, _ execution.QueryRequest) (execution.QueryResult, error) {
	return execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Message: "容器部署已完成"}, nil
}

func (e *ContainerDeployExecutor) Cancel(_ context.Context, _ execution.CancelRequest) error {
	return nil
}

func (e *ContainerDeployExecutor) RevokeCleanup(_ context.Context, _ execution.CancelRequest) error {
	return nil
}
