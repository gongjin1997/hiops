package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"hiops/internal/environment"

	"gopkg.in/yaml.v3"
)

// ApplyOptions carries environment registry rewrite and Site Planning replicas/resource specs.
type ApplyOptions struct {
	Namespace      string
	Replicas       int
	Spec           map[string]string // e.g. {"cpu":"2","memory":"2Gi","cpuLimit":"4","memoryLimit":"4Gi"}
	RegistryHost   string
	RolloutTimeout time.Duration
	PollInterval   time.Duration
}

// LiveWorkloadSpec represents the actual running replicas, image, and resource specs read
// directly from the Kubernetes API Server for delivery_live_inventory (Decision D1).
type LiveWorkloadSpec struct {
	Kind            string            `json:"kind"`
	Namespace       string            `json:"namespace"`
	Name            string            `json:"name"`
	Generation      int64             `json:"generation"`
	ReadyReplicas   int               `json:"readyReplicas"`
	DesiredReplicas int               `json:"desiredReplicas"`
	Images          []string          `json:"images"`
	RunningSpec     map[string]string `json:"runningSpec"`
}

// TrackedWorkload identifies one Kubernetes workload whose rollout is monitored asynchronously.
type TrackedWorkload struct {
	Kind               string `json:"kind"`
	Namespace          string `json:"namespace"`
	Name               string `json:"name"`
	DesiredReplicas    int    `json:"desiredReplicas"`
	ExpectedGeneration int64  `json:"expectedGeneration"`
}

// ApplyResult summarizes a direct platform-to-Kubernetes deployment run.
type ApplyResult struct {
	AppliedResources []string          `json:"appliedResources"`
	RewrittenImages  []string          `json:"rewrittenImages"`
	RenderDigest     string            `json:"renderDigest,omitempty"`
	RevisionID       string            `json:"revisionId,omitempty"`
	LiveWorkload     *LiveWorkloadSpec `json:"liveWorkload,omitempty"`
	RolledBack       bool              `json:"rolledBack,omitempty"`
}

// RewriteImageRegistry rewrites a container image reference to point at targetRegistryHost
// (e.g., "registry.internal/library/gateway-k8s:1.0.0" -> "harbor.site.local/prod/gateway-k8s:1.0.0").
func RewriteImageRegistry(image, targetRegistryHost string) string {
	image = strings.TrimSpace(image)
	target := strings.TrimRight(strings.TrimSpace(targetRegistryHost), "/")
	if image == "" || target == "" {
		return image
	}
	if strings.HasPrefix(image, target+"/") {
		return image
	}
	parts := strings.Split(image, "/")
	// Strip existing registry host if first segment looks like a host (contains '.' or ':' or is 'localhost').
	var repoPath string
	if len(parts) > 1 && (strings.Contains(parts[0], ".") || strings.Contains(parts[0], ":") || parts[0] == "localhost") {
		repoPath = strings.Join(parts[1:], "/")
	} else {
		repoPath = image
	}
	// If target already includes a namespace path (e.g. "harbor.local/prod"), keep only the image basename when repoPath had a single prefix.
	if strings.Contains(target, "/") {
		segs := strings.Split(repoPath, "/")
		repoPath = segs[len(segs)-1]
	}
	return target + "/" + strings.TrimPrefix(repoPath, "/")
}

// ParseMultiYAMLManifest decodes one or more YAML documents from a container manifest.
func ParseMultiYAMLManifest(raw []byte) ([]map[string]any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var docs []map[string]any
	for {
		var obj map[string]any
		err := dec.Decode(&obj)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析容器清单 YAML 失败: %w", err)
		}
		if len(obj) == 0 {
			continue
		}
		// Normalize via JSON round-trip so all maps are map[string]any and numbers are JSON-compatible.
		jb, err := json.Marshal(obj)
		if err != nil {
			return nil, err
		}
		var norm map[string]any
		if err := json.Unmarshal(jb, &norm); err != nil {
			return nil, err
		}
		docs = append(docs, norm)
	}
	if len(docs) == 0 {
		return nil, errors.New("容器清单为空")
	}
	return docs, nil
}

func docIdentity(doc map[string]any, defaultNS string) (string, string, string) {
	kind, _ := doc["kind"].(string)
	meta, _ := doc["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	ns, _ := meta["namespace"].(string)
	if strings.TrimSpace(ns) == "" {
		ns = strings.TrimSpace(defaultNS)
	}
	if ns == "" {
		ns = "default"
	}
	return strings.TrimSpace(kind), strings.TrimSpace(ns), strings.TrimSpace(name)
}

func docKey(kind, ns, name string) string {
	return kind + "/" + ns + "/" + name
}

// ApplyRenderedObjects submits every rendered Kubernetes object using Server-Side Apply
// (fieldManager=hiops, force=true). If any object apply fails mid-way, the entire service
// is rolled back to prevDocs (if a previous successful snapshot exists) and any newly
// introduced objects are deleted (P5-20 #4 / B24).
func ApplyRenderedObjects(
	ctx context.Context,
	cluster environment.ResolvedK8sCluster,
	docs []map[string]any,
	prevDocs []map[string]any,
	defaultNS string,
) (appliedResources []string, workloads []TrackedWorkload, rolledBack bool, applyErr error) {
	client, err := environment.BuildK8sHTTPClient(cluster, 20*time.Second)
	if err != nil {
		return nil, nil, false, err
	}
	var appliedSoFar []map[string]any
	for _, doc := range docs {
		kind, ns, name := docIdentity(doc, defaultNS)
		applied, err := applyResourceSSA(ctx, client, cluster, kind, ns, name, doc)
		if err != nil {
			rb, rbErr := RollbackServiceObjects(ctx, cluster, prevDocs, appliedSoFar, defaultNS)
			applyErr = fmt.Errorf("应用 Kubernetes 资源 %s/%s 失败: %w", kind, name, err)
			if rbErr != nil {
				applyErr = fmt.Errorf("%w，整服务自动回滚失败：%w", applyErr, rbErr)
			}
			return appliedResources, workloads, rb, applyErr
		}
		appliedSoFar = append(appliedSoFar, doc)
		appliedResources = append(appliedResources, docKey(kind, ns, name))
		if isRolloutTrackedKind(kind) {
			meta, _ := applied["metadata"].(map[string]any)
			workloads = append(workloads, TrackedWorkload{
				Kind:               kind,
				Namespace:          ns,
				Name:               name,
				DesiredReplicas:    extractDesiredReplicas(applied),
				ExpectedGeneration: asInt64(meta["generation"]),
			})
		}
	}
	return appliedResources, workloads, false, nil
}

func isRolloutTrackedKind(kind string) bool {
	switch kind {
	case "Deployment", "StatefulSet", "DaemonSet", "Job":
		return true
	default:
		return false
	}
}

// CheckWorkloadsReadiness performs one non-blocking live check of every tracked workload.
// Returns allReady=true when every workload has completed rolling out; failedErr != nil
// if a workload (e.g. Job) has terminally failed; or allReady=false, failedErr=nil while still rolling.
func CheckWorkloadsReadiness(ctx context.Context, cluster environment.ResolvedK8sCluster, workloads []TrackedWorkload) (allReady bool, failedErr error, primaryLive *LiveWorkloadSpec) {
	if len(workloads) == 0 {
		return true, nil, nil
	}
	client, err := environment.BuildK8sHTTPClient(cluster, 15*time.Second)
	if err != nil {
		return false, nil, nil
	}
	allReady = true
	for _, wl := range workloads {
		doc, exists, gerr := getResource(ctx, client, cluster, wl.Kind, wl.Namespace, wl.Name)
		if gerr != nil {
			return false, nil, nil
		}
		if !exists {
			allReady = false
			continue
		}
		live := extractLiveWorkloadSpec(wl.Kind, wl.Namespace, wl.Name, doc)
		status, _ := doc["status"].(map[string]any)
		observedGen := asInt64(status["observedGeneration"])
		expectedGen := wl.ExpectedGeneration
		if expectedGen == 0 {
			expectedGen = live.Generation
		}

		switch wl.Kind {
		case "Deployment", "StatefulSet":
			updated := asInt(status["updatedReplicas"])
			if updated == 0 && live.ReadyReplicas > 0 {
				updated = live.ReadyReplicas
			}
			desired := wl.DesiredReplicas
			if desired <= 0 {
				desired = live.DesiredReplicas
			}
			ready := (expectedGen == 0 || observedGen >= expectedGen) && updated >= desired && live.ReadyReplicas >= desired
			if !ready {
				allReady = false
			}
			cp := live
			primaryLive = &cp

		case "DaemonSet":
			desiredSched := asInt(status["desiredNumberScheduled"])
			updatedSched := asInt(status["updatedNumberScheduled"])
			readySched := asInt(status["numberReady"])
			if desiredSched <= 0 {
				desiredSched = 1
			}
			live.DesiredReplicas = desiredSched
			live.ReadyReplicas = readySched
			ready := (expectedGen == 0 || observedGen >= expectedGen) && updatedSched >= desiredSched && readySched >= desiredSched
			if !ready {
				allReady = false
			}
			cp := live
			primaryLive = &cp

		case "Job":
			succeeded := asInt(status["succeeded"])
			failed := asInt(status["failed"])
			active := asInt(status["active"])
			if failed > 0 && active == 0 && succeeded == 0 {
				return false, fmt.Errorf("容器任务 Job/%s/%s 执行失败（failed=%d）", wl.Namespace, wl.Name, failed), &live
			}
			if succeeded < 1 {
				allReady = false
			}
			live.ReadyReplicas = succeeded
			live.DesiredReplicas = 1
			cp := live
			primaryLive = &cp
		}
	}
	return allReady, nil, primaryLive
}

// RollbackServiceObjects reverts the ENTIRE service back to prevDocs via Server-Side Apply
// and deletes any objects present in currentDocs that did not exist in prevDocs (P5-20 #4).
// When prevDocs is empty (initial install), objects are preserved for inspection/retry (rolledBack=false).
func RollbackServiceObjects(
	ctx context.Context,
	cluster environment.ResolvedK8sCluster,
	prevDocs []map[string]any,
	currentDocs []map[string]any,
	defaultNS string,
) (bool, error) {
	if len(prevDocs) == 0 {
		return false, nil
	}
	client, err := environment.BuildK8sHTTPClient(cluster, 20*time.Second)
	if err != nil {
		return false, err
	}
	prevKeys := make(map[string]bool, len(prevDocs))
	var firstErr error
	for _, doc := range prevDocs {
		kind, ns, name := docIdentity(doc, defaultNS)
		prevKeys[docKey(kind, ns, name)] = true
		if _, err := applyResourceSSA(ctx, client, cluster, kind, ns, name, doc); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, doc := range currentDocs {
		kind, ns, name := docIdentity(doc, defaultNS)
		if prevKeys[docKey(kind, ns, name)] {
			continue
		}
		if err := deleteOwnedResource(ctx, client, cluster, kind, ns, name, doc); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr == nil, firstErr
}

// DeployManifests applies YAML manifests synchronously (helper for direct unit tests)
// using Server-Side Apply and full-service rollback. Execution kernel steps use the
// non-blocking async ContainerDeployExecutor instead.
func DeployManifests(ctx context.Context, cluster environment.ResolvedK8sCluster, rawManifest []byte, opts ApplyOptions) (ApplyResult, error) {
	ns := strings.TrimSpace(opts.Namespace)
	if ns == "" {
		ns = cluster.Namespace
	}
	if ns == "" {
		ns = "default"
	}
	regHost := strings.TrimSpace(opts.RegistryHost)
	if regHost == "" {
		regHost = cluster.ImageRegistryHost
	}
	bundle, err := RenderManifests(rawManifest, RenderOptions{
		Namespace:    ns,
		Replicas:     opts.Replicas,
		Spec:         opts.Spec,
		RegistryHost: regHost,
	})
	if err != nil {
		return ApplyResult{}, err
	}
	rolloutTimeout := opts.RolloutTimeout
	if rolloutTimeout <= 0 {
		rolloutTimeout = time.Duration(cluster.RolloutTimeoutSeconds) * time.Second
	}
	if rolloutTimeout <= 0 {
		rolloutTimeout = 180 * time.Second
	}
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = 250 * time.Millisecond
	}

	client, err := environment.BuildK8sHTTPClient(cluster, 20*time.Second)
	if err != nil {
		return ApplyResult{}, err
	}
	// Snapshot previous live objects for synchronous caller rollback.
	var prevDocs []map[string]any
	for _, doc := range bundle.Docs {
		kind, docNS, name := docIdentity(doc, ns)
		if prev, exists, _ := getResource(ctx, client, cluster, kind, docNS, name); exists {
			delete(prev, "status")
			if pm, ok := prev["metadata"].(map[string]any); ok {
				delete(pm, "resourceVersion")
				delete(pm, "generation")
			}
			prevDocs = append(prevDocs, prev)
		}
	}

	appliedRes, workloads, rb, err := ApplyRenderedObjects(ctx, cluster, bundle.Docs, prevDocs, ns)
	result := ApplyResult{
		AppliedResources: appliedRes,
		RewrittenImages:  bundle.RewrittenImages,
		RenderDigest:     bundle.RenderDigest,
		RolledBack:       rb,
	}
	if err != nil {
		return result, err
	}
	if len(workloads) == 0 {
		return result, nil
	}
	deadline := time.Now().Add(rolloutTimeout)
	for {
		ready, ferr, live := CheckWorkloadsReadiness(ctx, cluster, workloads)
		if ferr != nil {
			rbOK, _ := RollbackServiceObjects(ctx, cluster, prevDocs, bundle.Docs, ns)
			result.RolledBack = rbOK
			return result, ferr
		}
		if ready {
			result.LiveWorkload = live
			return result, nil
		}
		if time.Now().After(deadline) {
			rbOK, _ := RollbackServiceObjects(ctx, cluster, prevDocs, bundle.Docs, ns)
			result.RolledBack = rbOK
			if rbOK {
				return result, fmt.Errorf("容器服务滚动发布超时（%s），已自动回滚整个服务至上一修订", rolloutTimeout)
			}
			return result, fmt.Errorf("容器服务滚动发布超时（%s）", rolloutTimeout)
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// ErrLiveWorkloadNotFound marks a workload that the cluster does not have, so the API can answer 404.
var ErrLiveWorkloadNotFound = errors.New("集群中未找到工作负载")

// ReadLiveWorkload directly queries the Kubernetes API Server for the actual running
// replicas, container images, and CPU/memory resource specifications of a Deployment/StatefulSet.
// LiveWorkloadNamespace 是读运行规格实际用的命名空间：没填用集群登记的默认命名空间，再没有用 default。
func LiveWorkloadNamespace(cluster environment.ResolvedK8sCluster, namespace string) string {
	if namespace == "" {
		namespace = cluster.Namespace
	}
	if namespace == "" {
		namespace = "default"
	}
	return namespace
}

func ReadLiveWorkload(ctx context.Context, cluster environment.ResolvedK8sCluster, kind, namespace, name string) (LiveWorkloadSpec, error) {
	if kind == "" {
		kind = "Deployment"
	}
	namespace = LiveWorkloadNamespace(cluster, namespace)
	client, err := environment.BuildK8sHTTPClient(cluster, 15*time.Second)
	if err != nil {
		return LiveWorkloadSpec{}, err
	}
	doc, exists, err := getResource(ctx, client, cluster, kind, namespace, name)
	if err != nil {
		return LiveWorkloadSpec{}, err
	}
	if !exists {
		return LiveWorkloadSpec{}, fmt.Errorf("%w %s/%s/%s", ErrLiveWorkloadNotFound, kind, namespace, name)
	}
	return extractLiveWorkloadSpec(kind, namespace, name, doc), nil
}

func getResource(ctx context.Context, client *http.Client, cluster environment.ResolvedK8sCluster, kind, ns, name string) (map[string]any, bool, error) {
	coll, err := ResourceCollectionPath(kind, ns)
	if err != nil {
		return nil, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cluster.APIServer+coll+"/"+name, nil)
	if err != nil {
		return nil, false, err
	}
	if cluster.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+cluster.BearerToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false, fmt.Errorf("K8s GET %s/%s 返回 HTTP %d: %s", kind, name, resp.StatusCode, string(raw))
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// applyResourceSSA submits doc using Kubernetes Server-Side Apply (PATCH ?fieldManager=hiops&force=true).
func applyResourceSSA(ctx context.Context, client *http.Client, cluster environment.ResolvedK8sCluster, kind, ns, name string, doc map[string]any) (map[string]any, error) {
	coll, err := ResourceCollectionPath(kind, ns)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	targetURL := cluster.APIServer + coll + "/" + name + "?fieldManager=hiops&force=true"
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/apply-patch+yaml")
	if cluster.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+cluster.BearerToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("K8s SSA PATCH %s/%s 返回 HTTP %d: %s", kind, name, resp.StatusCode, string(raw))
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return doc, nil
	}
	return out, nil
}

func deleteOwnedResource(ctx context.Context, client *http.Client, cluster environment.ResolvedK8sCluster, kind, ns, name string, rendered map[string]any) error {
	live, exists, err := getResource(ctx, client, cluster, kind, ns, name)
	if err != nil || !exists {
		return err
	}
	meta, _ := live["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	wantMeta, _ := rendered["metadata"].(map[string]any)
	wantLabels, _ := wantMeta["labels"].(map[string]any)
	for _, key := range []string{LabelEnv, LabelService} {
		if want, _ := wantLabels[key].(string); want == "" || labels[key] != want {
			return fmt.Errorf("资源 %s/%s 的环境或服务归属不符，已保留", kind, name)
		}
	}
	// Bind DELETE to the object whose labels were checked, including changes of ownership.
	preconditions := map[string]string{}
	for _, key := range []string{"uid", "resourceVersion"} {
		if value, _ := meta[key].(string); value != "" {
			preconditions[key] = value
		}
	}
	body, err := json.Marshal(map[string]any{"preconditions": preconditions})
	if err != nil {
		return err
	}
	coll, err := ResourceCollectionPath(kind, ns)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, cluster.APIServer+coll+"/"+name, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if cluster.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+cluster.BearerToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("K8s DELETE %s/%s 返回 HTTP %d: %s", kind, name, resp.StatusCode, string(raw))
	}
	if _, exists, err := getResource(ctx, client, cluster, kind, ns, name); err != nil {
		return err
	} else if exists {
		return fmt.Errorf("资源 %s/%s 删除未完成", kind, name)
	}
	return nil
}

func extractDesiredReplicas(doc map[string]any) int {
	spec, _ := doc["spec"].(map[string]any)
	r := asInt(spec["replicas"])
	if r <= 0 {
		return 1
	}
	return r
}

func extractLiveWorkloadSpec(kind, ns, name string, doc map[string]any) LiveWorkloadSpec {
	meta, _ := doc["metadata"].(map[string]any)
	spec, _ := doc["spec"].(map[string]any)
	status, _ := doc["status"].(map[string]any)
	desired := extractDesiredReplicas(doc)
	ready := asInt(status["readyReplicas"])
	runningSpec := map[string]string{}
	var images []string
	if tpl, ok := spec["template"].(map[string]any); ok {
		if podSpec, ok := tpl["spec"].(map[string]any); ok {
			if containers, ok := podSpec["containers"].([]any); ok {
				for idx, rawC := range containers {
					c, ok := rawC.(map[string]any)
					if !ok {
						continue
					}
					if img, ok := c["image"].(string); ok && img != "" {
						images = append(images, img)
					}
					if idx == 0 {
						if res, ok := c["resources"].(map[string]any); ok {
							if reqs, ok := res["requests"].(map[string]any); ok {
								if v, ok := reqs["cpu"].(string); ok && v != "" {
									runningSpec["cpu"] = v
								}
								if v, ok := reqs["memory"].(string); ok && v != "" {
									runningSpec["memory"] = v
								}
							}
							if lims, ok := res["limits"].(map[string]any); ok {
								if v, ok := lims["cpu"].(string); ok && v != "" {
									runningSpec["cpuLimit"] = v
								}
								if v, ok := lims["memory"].(string); ok && v != "" {
									runningSpec["memoryLimit"] = v
								}
							}
						}
					}
				}
			}
		}
	}
	if len(images) > 0 {
		runningSpec["image"] = images[0]
	}
	return LiveWorkloadSpec{
		Kind:            kind,
		Namespace:       ns,
		Name:            name,
		Generation:      asInt64(meta["generation"]),
		ReadyReplicas:   ready,
		DesiredReplicas: desired,
		Images:          images,
		RunningSpec:     runningSpec,
	}
}

func asInt(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	default:
		return 0
	}
}

func asInt64(v any) int64 {
	switch t := v.(type) {
	case int:
		return int64(t)
	case int64:
		return t
	case float64:
		return int64(t)
	default:
		return 0
	}
}
