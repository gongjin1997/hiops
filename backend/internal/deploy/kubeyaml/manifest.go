// Package kubeyaml 统一产品文件、现场清单与执行快照的对象范围。
package kubeyaml

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// kinds is the exact P5-20 #4 whitelist of namespace-scoped Kubernetes
// resource kinds accepted by container manifest revisions and Server-Side Apply.
// Cluster-scoped kinds (ClusterRole, Namespace, PersistentVolume, CRD, etc.) are rejected.
var kinds = map[string]string{
	"Deployment":              "/apis/apps/v1/namespaces/%s/deployments",
	"StatefulSet":             "/apis/apps/v1/namespaces/%s/statefulsets",
	"DaemonSet":               "/apis/apps/v1/namespaces/%s/daemonsets",
	"Job":                     "/apis/batch/v1/namespaces/%s/jobs",
	"CronJob":                 "/apis/batch/v1/namespaces/%s/cronjobs",
	"Service":                 "/api/v1/namespaces/%s/services",
	"ConfigMap":               "/api/v1/namespaces/%s/configmaps",
	"Secret":                  "/api/v1/namespaces/%s/secrets",
	"Ingress":                 "/apis/networking.k8s.io/v1/namespaces/%s/ingresses",
	"PersistentVolumeClaim":   "/api/v1/namespaces/%s/persistentvolumeclaims",
	"ServiceAccount":          "/api/v1/namespaces/%s/serviceaccounts",
	"HorizontalPodAutoscaler": "/apis/autoscaling/v2/namespaces/%s/horizontalpodautoscalers",
}

// CollectionPath returns the Kubernetes REST collection path for a whitelisted
// namespace-scoped kind, or an error for disallowed / cluster-scoped kinds.
func CollectionPath(kind, ns string) (string, error) {
	tmpl, ok := kinds[strings.TrimSpace(kind)]
	if !ok {
		return "", fmt.Errorf("不支持或不允许的 Kubernetes 资源类型（仅允许命名空间级白名单对象）: %s", kind)
	}
	ns = strings.TrimSpace(ns)
	if ns == "" {
		ns = "default"
	}
	return fmt.Sprintf(tmpl, ns), nil
}

var (
	objectName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	namespace  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
)

func ValidObjectName(name string) bool { return len(name) <= 253 && objectName.MatchString(name) }
func ValidNamespace(ns string) bool    { return len(ns) <= 63 && namespace.MatchString(ns) }

// Parse decodes one or more YAML documents from a container manifest.
func Parse(raw []byte) ([]map[string]any, error) {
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
	if err := Validate(docs); err != nil {
		return nil, err
	}
	return docs, nil
}

// Validate 校验已解析的清单或已保存的执行快照。
func Validate(docs []map[string]any) error {
	if len(docs) == 0 {
		return errors.New("容器应用快照缺少渲染对象")
	}
	for idx, doc := range docs {
		kind, _ := doc["kind"].(string)
		kind = strings.TrimSpace(kind)
		if kind == "" {
			return fmt.Errorf("容器清单第 %d 个对象缺少 kind", idx+1)
		}
		if _, ok := kinds[kind]; !ok {
			return fmt.Errorf("容器清单第 %d 个对象不允许使用资源类型 %s（仅支持命名空间级对象）", idx+1, kind)
		}
		meta, _ := doc["metadata"].(map[string]any)
		if meta == nil {
			return fmt.Errorf("容器清单第 %d 个对象（%s）缺少 metadata", idx+1, kind)
		}
		name, _ := meta["name"].(string)
		if !ValidObjectName(name) {
			return fmt.Errorf("容器清单第 %d 个对象（%s）的 metadata.name 无效", idx+1, kind)
		}
		if raw, ok := meta["namespace"]; ok {
			if ns, ok := raw.(string); !ok || ns != "" && !ValidNamespace(ns) {
				return fmt.Errorf("容器清单第 %d 个对象的 metadata.namespace 无效", idx+1)
			}
		}
	}
	return nil
}
