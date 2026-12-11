package k8s

import (
	"database/sql"
	"net/http"
	"strings"

	"hiops/internal/delivery/site"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "delivery_k8s",
		Schemas: map[string]any{
			"LiveWorkloadSpec": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"kind":            map[string]any{"type": "string"},
					"namespace":       map[string]any{"type": "string"},
					"name":            map[string]any{"type": "string"},
					"readyReplicas":   map[string]any{"type": "integer"},
					"desiredReplicas": map[string]any{"type": "integer"},
					"images":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
			},
		},
	})
}

// API exposes live Kubernetes workload inspection and inventory sync routes (P5-19).
type API struct {
	DB                *sql.DB
	CredentialKey     string
	SiteService       *site.Service
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ProjectAuth       func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
}

// RegisterRoutes mounts environment-scoped platform-controlled K8s live workload routes.
func (a API) RegisterRoutes(m *http.ServeMux) {
	if a.Routes == nil {
		return
	}
	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     "/environments/{project}/k8s/workloads/{name}/live-spec",
		Permission:  perm.PermDeliveryProjectRead,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "delivery",
		OperationID: "getK8sLiveWorkloadSpec",
		Summary:     "直接从环境 Kubernetes 集群读取运行中工作负载副本数与资源规格",
	}, a.handleGetLiveWorkload)
}

func (a API) handleGetLiveWorkload(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID, name := r.PathValue("project"), strings.TrimSpace(r.PathValue("name"))
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	ns := strings.TrimSpace(r.URL.Query().Get("namespace"))
	cluster, ok, err := environment.ResolveK8sCluster(r.Context(), a.DB, a.CredentialKey, envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		httpx.Fail(w, http.StatusUnprocessableEntity, "当前环境与平台尚未配置 Kubernetes 集群集成（k8s_cluster）")
		return
	}
	live, err := ReadLiveWorkload(r.Context(), cluster, kind, ns, name)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, live)
}
