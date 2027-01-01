package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"hiops/internal/deploy/kubeyaml"
	"hiops/internal/environment"
)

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
	UID                string `json:"uid"`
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

// SubmittedObject 只保存集群确认过的写入，供部分失败、超时和取消共用。
type SubmittedObject struct {
	Key        string `json:"key"`
	Definition string `json:"definition"`
	Created    bool   `json:"created,omitempty"`
}

// ApplyRenderedObjects 先检查整份清单的对象归属，再按提交顺序写入。
// 同名对象已存在时带上读取时的 UID 与资源版本，防止并发部署覆盖对方。
func ApplyRenderedObjects(
	ctx context.Context,
	cluster environment.ResolvedK8sCluster,
	docs []map[string]any,
	prevDocs []map[string]any,
	defaultNS string,
) (submitted []SubmittedObject, workloads []TrackedWorkload, rolledBack bool, applyErr error) {
	c, err := newResourceClient(cluster, 20*time.Second)
	if err != nil {
		return nil, nil, false, err
	}
	versions := make([]*objectVersion, len(docs))
	for i, doc := range docs {
		kind, ns, name := docIdentity(doc, defaultNS)
		versions[i], err = c.readOwnedVersion(ctx, kind, ns, name, doc)
		if err != nil {
			return nil, nil, false, err
		}
	}
	for i, doc := range docs {
		kind, ns, name := docIdentity(doc, defaultNS)
		applied, err := c.writeResource(ctx, kind, ns, name, doc, versions[i])
		var confirmed *objectVersion
		if err == nil {
			confirmed, err = inspectVersion(applied, doc, kind, ns, name)
		}
		if err != nil {
			applyErr = fmt.Errorf("应用 Kubernetes 资源 %s/%s 失败: %w", kind, name, err)
			rb, rbErr := RollbackServiceObjects(ctx, cluster, prevDocs, docs[:i], submitted, defaultNS)
			if rbErr != nil {
				applyErr = fmt.Errorf("%w，自动回滚失败：%w", applyErr, rbErr)
			}
			return submitted, workloads, rb, applyErr
		}
		submitted = append(submitted, SubmittedObject{
			Key: docKey(kind, ns, name), Definition: confirmed.definition, Created: versions[i] == nil,
		})
		if isRolloutTrackedKind(kind) {
			meta, _ := applied["metadata"].(map[string]any)
			workloads = append(workloads, TrackedWorkload{UID: confirmed.UID,
				Kind:               kind,
				Namespace:          ns,
				Name:               name,
				DesiredReplicas:    extractDesiredReplicas(applied),
				ExpectedGeneration: asInt64(meta["generation"]),
			})
		}
	}
	return submitted, workloads, false, nil
}

func isRolloutTrackedKind(kind string) bool {
	switch kind {
	case "Deployment", "StatefulSet", "DaemonSet", "Job":
		return true
	default:
		return false
	}
}

// RollbackServiceObjects 只处理本次已确认的写入。首次安装保留现场，以便排查后重试。
func RollbackServiceObjects(
	ctx context.Context,
	cluster environment.ResolvedK8sCluster,
	prevDocs, currentDocs []map[string]any,
	submitted []SubmittedObject,
	defaultNS string,
) (bool, error) {
	if len(prevDocs) == 0 || len(currentDocs) == 0 {
		return false, nil
	}
	if len(submitted) != len(currentDocs) {
		return false, errors.New("集群写入回执不完整，已保留现场")
	}
	c, err := newResourceClient(cluster, 20*time.Second)
	if err != nil {
		return false, err
	}
	previous := make(map[string]map[string]any, len(prevDocs))
	for _, doc := range prevDocs {
		previous[docKey(docIdentity(doc, defaultNS))] = doc
	}
	var failures []error
	for i, doc := range currentDocs {
		kind, ns, name := docIdentity(doc, defaultNS)
		key := docKey(kind, ns, name)
		old := previous[key]
		written := submitted[i]
		version, err := c.readOwnedVersion(ctx, kind, ns, name, doc)
		if err == nil {
			switch {
			case written.Key != key || written.Definition == "":
				err = fmt.Errorf("资源 %s 的写入回执不符，已保留", key)
			case version == nil && old == nil:
				continue
			case version == nil || version.definition != written.Definition:
				err = fmt.Errorf("资源 %s 在下发后已变化，请核对现场", key)
			case old != nil && ownerOf(old) == ownerOf(doc):
				_, err = c.writeResource(ctx, kind, ns, name, old, version)
			case old == nil && written.Created:
				err = c.deleteOwnedResource(ctx, kind, ns, name, version)
			default:
				err = fmt.Errorf("资源 %s 无匹配的上次成功快照，已保留", key)
			}
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return len(failures) == 0, errors.Join(failures...)
}

// resourceClient 供交付、回滚、就绪检查和漂移检查共用，所有请求使用相同的集群连接。
type resourceClient struct {
	http          *http.Client
	server, token string
}

func newResourceClient(cluster environment.ResolvedK8sCluster, timeout time.Duration) (resourceClient, error) {
	client, err := environment.BuildK8sHTTPClient(cluster, timeout)
	return resourceClient{client, cluster.APIServer, cluster.BearerToken}, err
}

func (c resourceClient) get(ctx context.Context, kind, ns, name string) (map[string]any, error) {
	return c.request(ctx, http.MethodGet, kind, ns, name, nil)
}

// GET 和 DELETE 遇到不存在的对象返回 nil。其他写入必须收到目标对象作为确认。
func (c resourceClient) request(ctx context.Context, method, kind, ns, name string, doc map[string]any) (map[string]any, error) {
	if !kubeyaml.ValidNamespace(ns) || !kubeyaml.ValidObjectName(name) {
		return nil, errors.New("容器资源的名称或命名空间无效")
	}
	coll, err := kubeyaml.CollectionPath(kind, ns)
	if err != nil {
		return nil, err
	}
	path, contentType := coll+"/"+name, "application/json"
	switch method {
	case http.MethodPost:
		path = coll + "?fieldManager=hiops"
	case http.MethodPatch:
		path += "?fieldManager=hiops&force=true"
		contentType = "application/apply-patch+yaml"
	}
	var body io.Reader
	if doc != nil {
		data, err := json.Marshal(doc)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.server+path, body)
	if err != nil {
		return nil, err
	}
	if doc != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound && (method == http.MethodGet || method == http.MethodDelete) {
		return nil, nil
	}
	const limit = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, fmt.Errorf("集群返回的 %s/%s 超过 4 MiB", kind, name)
	}
	if resp.StatusCode == http.StatusConflict && method == http.MethodPatch && isRolloutTrackedKind(kind) {
		return nil, fmt.Errorf("%s: %w", docKey(kind, ns, name), errWorkloadConflict)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("K8s %s %s/%s 返回 HTTP %d: %s", method, kind, name, resp.StatusCode, string(raw))
	}
	if method == http.MethodDelete {
		return nil, nil
	}
	var out map[string]any
	if err := decodeObjects(raw, &out); err != nil {
		return nil, err
	}
	if k, n, id := docIdentity(out, ns); k != kind || n != ns || id != name {
		return nil, errors.New("集群返回的对象与指定资源不一致")
	}
	return out, nil
}

// 快照、回执和现场都保留原始数值。两个相邻的大整数转成 float64 后可能相等。
func decodeObjects(raw []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw[decoder.InputOffset():])) != 0 {
		return errors.New("发现多余的对象内容")
	}
	return nil
}

type objectVersion struct {
	UID      string `json:"uid"`
	Revision string `json:"resourceVersion"`
	// 下面两项只在进程内比较，不放入删除请求的 preconditions。
	definition, status string
}

// 无对象时只能创建。已有对象需同时属于当前环境、产品和服务，更新或删除均携带前置条件。
func (c resourceClient) readOwnedVersion(ctx context.Context, kind, ns, name string, doc map[string]any) (*objectVersion, error) {
	live, err := c.get(ctx, kind, ns, name)
	if err != nil || live == nil {
		return nil, err
	}
	return inspectVersion(live, doc, kind, ns, name)
}

// live 是本次 GET、POST 或 PATCH 独立解码的响应。只修改该副本。
func inspectVersion(live, doc map[string]any, kind, ns, name string) (*objectVersion, error) {
	meta, _ := live["metadata"].(map[string]any)
	owner := ownerOf(doc)
	if !owner.valid() || ownerOf(live) != owner {
		return nil, fmt.Errorf("资源 %s 归属不符，已保留。请核对命名空间和对象名称", docKey(kind, ns, name))
	}
	v := &objectVersion{}
	v.UID, _ = meta["uid"].(string)
	v.Revision, _ = meta["resourceVersion"].(string)
	if v.UID == "" || v.Revision == "" {
		return nil, fmt.Errorf("无法确认资源 %s 的标识和版本", docKey(kind, ns, name))
	}
	// 控制器写 status 时还会更新对应的字段管理记录。
	var err error
	v.status, err = digestJSON(live["status"])
	if err != nil {
		return nil, err
	}
	delete(live, "status")
	delete(meta, "resourceVersion")
	if fields, ok := meta["managedFields"].([]any); ok {
		kept := slices.DeleteFunc(fields, func(item any) bool {
			field, _ := item.(map[string]any)
			return field["subresource"] == "status"
		})
		if len(kept) == 0 {
			delete(meta, "managedFields")
		} else {
			meta["managedFields"] = kept
		}
	}
	v.definition, err = digestJSON(live)
	return v, err
}

var errWorkloadConflict = errors.New("工作负载已变更（HTTP 409），请核对集群对象后重试")

func (c resourceClient) writeResource(ctx context.Context, kind, ns, name string, doc map[string]any, version *objectVersion) (map[string]any, error) {
	applied, err := c.sendResource(ctx, kind, ns, name, doc, version)
	if !errors.Is(err, errWorkloadConflict) {
		return applied, err
	}
	next, readErr := c.readOwnedVersion(ctx, kind, ns, name, doc)
	if readErr != nil {
		return nil, fmt.Errorf("%w，重新读取失败：%w", err, readErr)
	}
	if next == nil || version.UID != next.UID || version.Revision == next.Revision ||
		version.definition != next.definition || version.status == next.status {
		return nil, err
	}
	return c.sendResource(ctx, kind, ns, name, doc, next)
}

func (c resourceClient) sendResource(ctx context.Context, kind, ns, name string, doc map[string]any, version *objectVersion) (map[string]any, error) {
	if version == nil {
		return c.request(ctx, http.MethodPost, kind, ns, name, doc)
	}
	// 不要将一次写入的元数据放进渲染快照。
	meta := maps.Clone(doc["metadata"].(map[string]any))
	meta["uid"], meta["resourceVersion"] = version.UID, version.Revision
	doc = maps.Clone(doc)
	doc["metadata"] = meta
	return c.request(ctx, http.MethodPatch, kind, ns, name, doc)
}

func (c resourceClient) deleteOwnedResource(ctx context.Context, kind, ns, name string, preconditions *objectVersion) error {
	if _, err := c.request(ctx, http.MethodDelete, kind, ns, name, map[string]any{"preconditions": preconditions}); err != nil {
		return err
	}
	if live, err := c.get(ctx, kind, ns, name); err != nil {
		return err
	} else if live != nil {
		return fmt.Errorf("资源 %s/%s 删除未完成", kind, name)
	}
	return nil
}

func extractDesiredReplicas(doc map[string]any) int {
	spec, _ := doc["spec"].(map[string]any)
	switch doc["kind"] {
	case "Job":
		return max(1, asInt(spec["completions"]))
	case "DaemonSet":
		return 0
	default:
		if spec["replicas"] == nil {
			return 1
		}
		return asInt(spec["replicas"])
	}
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

func asInt(v any) int { return int(asInt64(v)) }

func asInt64(v any) int64 {
	switch t := v.(type) {
	case int:
		return int64(t)
	case int64:
		return t
	case float64:
		return int64(t)
	case json.Number:
		n, err := t.Int64()
		if err != nil {
			return 0
		}
		return n
	default:
		return 0
	}
}
