package sampleproduct

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Kubernetes 为模板、交付工程和台账提供同一套集群接口。
type Kubernetes struct {
	mu           sync.Mutex
	token        string
	stallRollout bool
	stallNames   map[string]bool           // name -> stalled
	objects      map[string]map[string]any // kind/ns/name -> doc
	writeCount   int
	lastManagers []string
	srv          *httptest.Server
}

func NewKubernetes(t testing.TB, token string) *Kubernetes {
	t.Helper()
	f := &Kubernetes{
		token:      token,
		stallNames: map[string]bool{},
		objects:    map[string]map[string]any{},
	}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *Kubernetes) URL() string { return f.srv.URL }
func (f *Kubernetes) FieldManagers() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.lastManagers)
}
func (f *Kubernetes) SetObject(key string, doc map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[key] = doc
}

func (f *Kubernetes) Writes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writeCount
}

func (f *Kubernetes) SetStall(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stallRollout = v
	// Refresh status of existing workloads so live GET reflects current stall setting.
	for k, doc := range f.objects {
		if strings.HasPrefix(k, "Deployment/") || strings.HasPrefix(k, "StatefulSet/") ||
			strings.HasPrefix(k, "DaemonSet/") || strings.HasPrefix(k, "Job/") {
			f.refreshWorkloadStatusLocked(doc, "")
		}
	}
}

func (f *Kubernetes) SetStallName(name string, stalled bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stallNames[name] = stalled
	for k, doc := range f.objects {
		if strings.HasSuffix(k, "/"+name) {
			f.refreshWorkloadStatusLocked(doc, name)
		}
	}
}

func (f *Kubernetes) Object(kind, ns, name string) (map[string]any, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	doc, ok := f.objects[kind+"/"+ns+"/"+name]
	if !ok {
		return nil, false
	}
	raw, _ := json.Marshal(doc)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out, true
}

func (f *Kubernetes) Deployment(ns, name string) map[string]any {
	doc, _ := f.Object("Deployment", ns, name)
	return doc
}

func (f *Kubernetes) MutateObject(kind, ns, name string, fn func(map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := kind + "/" + ns + "/" + name
	if doc, ok := f.objects[key]; ok {
		fn(doc)
	}
}

func (f *Kubernetes) DeleteObject(kind, ns, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, kind+"/"+ns+"/"+name)
}

func (f *Kubernetes) refreshWorkloadStatusLocked(doc map[string]any, name string) {
	meta, _ := doc["metadata"].(map[string]any)
	if name == "" && meta != nil {
		name, _ = meta["name"].(string)
	}
	gen := float64(1)
	if meta != nil {
		if g, ok := meta["generation"].(float64); ok && g > 0 {
			gen = g
		}
	}
	desired := 1
	if sp, ok := doc["spec"].(map[string]any); ok {
		if rep, ok := sp["replicas"].(float64); ok && rep > 0 {
			desired = int(rep)
		}
	}
	stalled := f.stallRollout || f.stallNames[name]
	kind, _ := doc["kind"].(string)
	switch kind {
	case "DaemonSet":
		ready := desired
		updated := desired
		if stalled {
			ready = 0
			updated = 0
		}
		doc["status"] = map[string]any{
			"observedGeneration":     gen,
			"desiredNumberScheduled": desired,
			"updatedNumberScheduled": updated,
			"numberReady":            ready,
		}
	case "Job":
		if stalled {
			doc["status"] = map[string]any{
				"active":    1,
				"succeeded": 0,
				"failed":    0,
			}
		} else {
			doc["status"] = map[string]any{
				"active":    0,
				"succeeded": 1,
				"failed":    0,
			}
		}
	default:
		ready := desired
		updated := desired
		if stalled {
			ready = 0
			updated = 0
		}
		doc["status"] = map[string]any{
			"observedGeneration": gen,
			"replicas":           desired,
			"updatedReplicas":    updated,
			"readyReplicas":      ready,
		}
	}
}

var pluralToKind = map[string]string{
	"deployments":              "Deployment",
	"statefulsets":             "StatefulSet",
	"daemonsets":               "DaemonSet",
	"jobs":                     "Job",
	"cronjobs":                 "CronJob",
	"services":                 "Service",
	"configmaps":               "ConfigMap",
	"secrets":                  "Secret",
	"ingresses":                "Ingress",
	"persistentvolumeclaims":   "PersistentVolumeClaim",
	"serviceaccounts":          "ServiceAccount",
	"horizontalpodautoscalers": "HorizontalPodAutoscaler",
}

func ParseK8sResourceURL(path string) (kind, ns, name string, ok bool) {
	// /api/v1/namespaces/{ns}/{resource}[/{name}]
	// /apis/{group}/{version}/namespaces/{ns}/{resource}[/{name}]
	parts := strings.Split(strings.Trim(path, "/"), "/")
	nsIdx := slices.Index(parts, "namespaces")
	if nsIdx < 0 || nsIdx+2 >= len(parts) {
		return "", "", "", false
	}
	ns = parts[nsIdx+1]
	res := parts[nsIdx+2]
	kind, ok = pluralToKind[res]
	if !ok {
		return "", "", "", false
	}
	if nsIdx+3 < len(parts) {
		name = parts[nsIdx+3]
	}
	return kind, ns, name, true
}

func (f *Kubernetes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.token != "" && r.Header.Get("Authorization") != "Bearer "+f.token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.URL.Path == "/version" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"major":"1","minor":"30","gitVersion":"v1.30.4"}`))
		return
	}
	kind, ns, name, ok := ParseK8sResourceURL(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	key := kind + "/" + ns + "/" + name

	switch r.Method {
	case http.MethodGet:
		doc, exists := f.objects[key]
		if !exists {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)

	case http.MethodPatch, http.MethodPost:
		if fm := r.URL.Query().Get("fieldManager"); fm != "" {
			f.lastManagers = append(f.lastManagers, fm)
		}
		var incoming map[string]any
		if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		incoming["kind"] = kind
		meta, _ := incoming["metadata"].(map[string]any)
		if meta == nil {
			meta = map[string]any{}
			incoming["metadata"] = meta
		}
		if r.Method == http.MethodPost {
			if name != "" || meta["uid"] != nil || meta["resourceVersion"] != nil {
				http.Error(w, "invalid create", 400)
				return
			}
			name, _ = meta["name"].(string)
			key = kind + "/" + ns + "/" + name
			if _, exists := f.objects[key]; exists {
				http.Error(w, "already exists", 409)
				return
			}
			meta["uid"] = "object-" + strconv.Itoa(f.writeCount+1)
		} else {
			saved, _ := f.objects[key]["metadata"].(map[string]any)
			if saved == nil || meta["uid"] == nil || meta["resourceVersion"] == nil || saved["uid"] != meta["uid"] || saved["resourceVersion"] != meta["resourceVersion"] {
				http.Error(w, "resource changed", 409)
				return
			}
		}
		meta["resourceVersion"] = strconv.Itoa(f.writeCount + 1)

		var gen float64 = 1
		if prev, exists := f.objects[key]; exists {
			if pm, ok := prev["metadata"].(map[string]any); ok {
				if g, ok := pm["generation"].(float64); ok {
					gen = g + 1
				}
				// SSA behavior: preserve third-party annotations not owned by fieldManager!
				if prevAnns, ok := pm["annotations"].(map[string]any); ok && len(prevAnns) > 0 {
					curAnns, _ := meta["annotations"].(map[string]any)
					if curAnns == nil {
						curAnns = map[string]any{}
						meta["annotations"] = curAnns
					}
					for ak, av := range prevAnns {
						if _, overridden := curAnns[ak]; !overridden {
							curAnns[ak] = av
						}
					}
				}
			}
		}
		meta["name"] = name
		meta["namespace"] = ns
		meta["generation"] = gen
		if kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet" || kind == "Job" {
			f.refreshWorkloadStatusLocked(incoming, name)
		}
		f.objects[key] = incoming
		f.writeCount++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(incoming)

	case http.MethodDelete:
		if _, exists := f.objects[key]; !exists {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Preconditions map[string]string `json:"preconditions"`
		}
		meta, _ := f.objects[key]["metadata"].(map[string]any)
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Preconditions["uid"] != meta["uid"] || req.Preconditions["resourceVersion"] != meta["resourceVersion"] {
			http.Error(w, "resource changed", 409)
			return
		}
		delete(f.objects, key)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"Success"}`))

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}
