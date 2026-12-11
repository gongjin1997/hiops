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

// ApplyResult summarizes a direct platform-to-Kubernetes deployment run.
type ApplyResult struct {
	AppliedResources []string          `json:"appliedResources"`
	RewrittenImages  []string          `json:"rewrittenImages"`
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

// ParseMultiYAMLManifest decodes one or more YAML documents from a product version manifest or Helm rendered bundle.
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
		// Normalize via JSON round-trip so all maps are map[string]any and ints/floats are JSON-compatible.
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

// DeployManifests applies YAML manifests directly to the Kubernetes API Server, rewrites
// image registries, injects Site Planning replicas & specs, waits for rollout completion,
// automatically rolls back on timeout/failure, and reads live running specs back from K8s!
func DeployManifests(ctx context.Context, cluster environment.ResolvedK8sCluster, rawManifest []byte, opts ApplyOptions) (ApplyResult, error) {
	docs, err := ParseMultiYAMLManifest(rawManifest)
	if err != nil {
		return ApplyResult{}, err
	}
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

	var result ApplyResult
	type trackedWorkload struct {
		kind     string
		ns       string
		name     string
		desired  int
		previous map[string]any
	}
	var workloads []trackedWorkload

	for _, doc := range docs {
		kind, _ := doc["kind"].(string)
		meta, _ := doc["metadata"].(map[string]any)
		if meta == nil {
			return result, errors.New("Kubernetes 清单缺少 metadata")
		}
		name, _ := meta["name"].(string)
		if strings.TrimSpace(name) == "" {
			return result, fmt.Errorf("Kubernetes 资源 %s 缺少 metadata.name", kind)
		}
		docNS, _ := meta["namespace"].(string)
		if strings.TrimSpace(docNS) == "" {
			docNS = ns
			meta["namespace"] = docNS
		}

		isWorkload := kind == "Deployment" || kind == "StatefulSet"
		var prevDoc map[string]any
		if isWorkload {
			// Rewrite container images + inject Site Planning replicas & resource specs!
			rewritten := patchWorkloadSpec(doc, opts.Replicas, opts.Spec, regHost)
			result.RewrittenImages = append(result.RewrittenImages, rewritten...)
			// Snapshot previous live revision before mutating so timeout/failure can auto-rollback!
			if prev, exists, _ := getResource(ctx, client, cluster, kind, docNS, name); exists {
				prevDoc = prev
			}
		}

		applied, err := upsertResource(ctx, client, cluster, kind, docNS, name, doc)
		if err != nil {
			return result, fmt.Errorf("应用 Kubernetes 资源 %s/%s 失败: %w", kind, name, err)
		}
		result.AppliedResources = append(result.AppliedResources, kind+"/"+docNS+"/"+name)

		if isWorkload {
			desired := extractDesiredReplicas(applied)
			workloads = append(workloads, trackedWorkload{
				kind:     kind,
				ns:       docNS,
				name:     name,
				desired:  desired,
				previous: prevDoc,
			})
		}
	}

	// Wait for every applied Deployment/StatefulSet rollout to become ready; auto-rollback on timeout!
	for _, wl := range workloads {
		live, werr := waitWorkloadRollout(ctx, client, cluster, wl.kind, wl.ns, wl.name, wl.desired, rolloutTimeout, pollInterval)
		if werr != nil {
			if wl.previous != nil {
				delete(wl.previous, "status")
				if pm, ok := wl.previous["metadata"].(map[string]any); ok {
					delete(pm, "resourceVersion")
					delete(pm, "generation")
				}
				_, _ = upsertResource(ctx, client, cluster, wl.kind, wl.ns, wl.name, wl.previous)
				result.RolledBack = true
				return result, fmt.Errorf("工作负载 %s/%s 滚动发布超时或未就绪，已自动回滚至上一修订: %w", wl.kind, wl.name, werr)
			}
			return result, fmt.Errorf("工作负载 %s/%s 滚动发布失败: %w", wl.kind, wl.name, werr)
		}
		result.LiveWorkload = &live
	}
	return result, nil
}

// ReadLiveWorkload directly queries the Kubernetes API Server for the actual running
// replicas, container images, and CPU/memory resource specifications of a Deployment/StatefulSet.
func ReadLiveWorkload(ctx context.Context, cluster environment.ResolvedK8sCluster, kind, namespace, name string) (LiveWorkloadSpec, error) {
	if kind == "" {
		kind = "Deployment"
	}
	if namespace == "" {
		namespace = cluster.Namespace
	}
	if namespace == "" {
		namespace = "default"
	}
	client, err := environment.BuildK8sHTTPClient(cluster, 15*time.Second)
	if err != nil {
		return LiveWorkloadSpec{}, err
	}
	doc, exists, err := getResource(ctx, client, cluster, kind, namespace, name)
	if err != nil {
		return LiveWorkloadSpec{}, err
	}
	if !exists {
		return LiveWorkloadSpec{}, fmt.Errorf("集群中未找到工作负载 %s/%s/%s", kind, namespace, name)
	}
	return extractLiveWorkloadSpec(kind, namespace, name, doc), nil
}

func patchWorkloadSpec(doc map[string]any, replicas int, planSpec map[string]string, registryHost string) []string {
	spec, _ := doc["spec"].(map[string]any)
	if spec == nil {
		spec = map[string]any{}
		doc["spec"] = spec
	}
	if replicas > 0 {
		spec["replicas"] = replicas
	}
	tpl, _ := spec["template"].(map[string]any)
	podSpec, _ := tpl["spec"].(map[string]any)
	containers, _ := podSpec["containers"].([]any)
	var rewritten []string
	for _, rawC := range containers {
		c, ok := rawC.(map[string]any)
		if !ok {
			continue
		}
		if img, ok := c["image"].(string); ok && img != "" {
			nextImg := RewriteImageRegistry(img, registryHost)
			c["image"] = nextImg
			rewritten = append(rewritten, nextImg)
		}
		if len(planSpec) > 0 {
			res, _ := c["resources"].(map[string]any)
			if res == nil {
				res = map[string]any{}
				c["resources"] = res
			}
			reqs, _ := res["requests"].(map[string]any)
			if reqs == nil {
				reqs = map[string]any{}
				res["requests"] = reqs
			}
			lims, _ := res["limits"].(map[string]any)
			if lims == nil {
				lims = map[string]any{}
				res["limits"] = lims
			}
			if cpu := strings.TrimSpace(planSpec["cpu"]); cpu != "" {
				reqs["cpu"] = cpu
				if lims["cpu"] == nil || strings.TrimSpace(planSpec["cpuLimit"]) == "" {
					lims["cpu"] = cpu
				}
			}
			if mem := strings.TrimSpace(planSpec["memory"]); mem != "" {
				reqs["memory"] = mem
				if lims["memory"] == nil || strings.TrimSpace(planSpec["memoryLimit"]) == "" {
					lims["memory"] = mem
				}
			}
			if cpuLim := strings.TrimSpace(planSpec["cpuLimit"]); cpuLim != "" {
				lims["cpu"] = cpuLim
			}
			if memLim := strings.TrimSpace(planSpec["memoryLimit"]); memLim != "" {
				lims["memory"] = memLim
			}
		}
	}
	return rewritten
}

func resourceCollectionPath(kind, ns string) (string, error) {
	switch kind {
	case "Deployment":
		return fmt.Sprintf("/apis/apps/v1/namespaces/%s/deployments", ns), nil
	case "StatefulSet":
		return fmt.Sprintf("/apis/apps/v1/namespaces/%s/statefulsets", ns), nil
	case "Service":
		return fmt.Sprintf("/api/v1/namespaces/%s/services", ns), nil
	case "ConfigMap":
		return fmt.Sprintf("/api/v1/namespaces/%s/configmaps", ns), nil
	default:
		return "", fmt.Errorf("不支持的 Kubernetes 资源类型: %s", kind)
	}
}

func getResource(ctx context.Context, client *http.Client, cluster environment.ResolvedK8sCluster, kind, ns, name string) (map[string]any, bool, error) {
	coll, err := resourceCollectionPath(kind, ns)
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

func upsertResource(ctx context.Context, client *http.Client, cluster environment.ResolvedK8sCluster, kind, ns, name string, doc map[string]any) (map[string]any, error) {
	coll, err := resourceCollectionPath(kind, ns)
	if err != nil {
		return nil, err
	}
	_, exists, err := getResource(ctx, client, cluster, kind, ns, name)
	if err != nil {
		return nil, err
	}
	method := http.MethodPost
	targetURL := cluster.APIServer + coll
	if exists {
		method = http.MethodPut
		targetURL = cluster.APIServer + coll + "/" + name
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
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
		return nil, fmt.Errorf("K8s %s %s/%s 返回 HTTP %d: %s", method, kind, name, resp.StatusCode, string(raw))
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return doc, nil
	}
	return out, nil
}

func waitWorkloadRollout(ctx context.Context, client *http.Client, cluster environment.ResolvedK8sCluster, kind, ns, name string, desired int, timeout, poll time.Duration) (LiveWorkloadSpec, error) {
	deadline := time.Now().Add(timeout)
	for {
		doc, exists, err := getResource(ctx, client, cluster, kind, ns, name)
		if err != nil {
			return LiveWorkloadSpec{}, err
		}
		if exists {
			live := extractLiveWorkloadSpec(kind, ns, name, doc)
			status, _ := doc["status"].(map[string]any)
			observedGen := asInt64(status["observedGeneration"])
			updated := asInt(status["updatedReplicas"])
			if updated == 0 && live.ReadyReplicas > 0 {
				updated = live.ReadyReplicas
			}
			if (live.Generation == 0 || observedGen >= live.Generation) && updated >= desired && live.ReadyReplicas >= desired {
				return live, nil
			}
		}
		if time.Now().After(deadline) {
			return LiveWorkloadSpec{}, fmt.Errorf("等待 %s/%s 滚动就绪超时（%s）", kind, name, timeout)
		}
		select {
		case <-ctx.Done():
			return LiveWorkloadSpec{}, ctx.Err()
		case <-time.After(poll):
		}
	}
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
