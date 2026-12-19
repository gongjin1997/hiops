package k8s

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	auditpkg "hiops/internal/audit"
	"hiops/internal/delivery/site"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "delivery_k8s",
		Operations: map[string]openapi.OperationOverride{
			"GET " + previewSnapshotsPath:                                    previewSnapshotOperation(),
			"GET " + previewVersionsPath:                                     previewCatalogOperation("按产品编码、版本号或名称搜索，忽略大小写，字面匹配"),
			"POST /environments/{project}/k8s/manifests/{service}/revisions": {SuccessStatus: "201"},
		},
	})
}

// SaveManifestRevisionRequest is the request body for creating a new manual container manifest revision.
type SaveManifestRevisionRequest struct {
	Content string `json:"content" label:"容器清单 YAML 内容"`
	Summary string `json:"summary,omitempty" label:"变更说明"`
}

// K8sDriftCheckRequest is the optional filter for Kubernetes cluster drift check.
type K8sDriftCheckRequest struct {
	ServiceName string `json:"serviceName,omitempty" label:"服务名称"`
}

// API exposes live Kubernetes workload inspection, per-environment container manifest
// revisions (P5-20 #4), and K8s cluster drift check routes.
type API struct {
	DB                *sql.DB
	CredentialKey     string
	SiteService       *site.Service
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ProjectAuth       func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
}

// RegisterRoutes mounts environment-scoped K8s manifest revision, live workload, and drift check routes.
func (a API) RegisterRoutes(m *http.ServeMux) {
	if a.Routes == nil {
		return
	}
	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:      http.MethodPost,
		Pattern:     "/environments/{project}/k8s/manifests/{service}/preview",
		Permission:  perm.PermConfigFileRead,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "config",
		OperationID: "previewServiceK8sManifestRevision",
		Summary:     "只读预览已保存的容器清单修订，另需本环境交付工程和工程参数读取权限",
		Request:     ManifestPreviewRequest{},
		Response:    ManifestPreview{},
	}, a.handlePreview)
	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: previewVersionsPath, Permission: perm.PermConfigFileRead,
		Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "config",
		OperationID: "listManifestPreviewVersions", Summary: "按已存清单修订选择预览版本", Response: ManifestPreviewVersions{},
	}, a.previewCatalogHandler(previewVersionsPath, previewVersions))
	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: previewSnapshotsPath, Permission: perm.PermConfigFileRead,
		Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "config",
		OperationID: "listManifestPreviewSnapshots", Summary: "按清单修订和产品版本选择工程参数快照", Response: ManifestPreviewSnapshots{},
	}, a.previewCatalogHandler(previewSnapshotsPath, previewSnapshots))
	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     "/environments/{project}/k8s/workloads/{name}/live-spec",
		Permission:  perm.PermDeliveryProjectRead,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "delivery",
		OperationID: "getK8sLiveWorkloadSpec",
		Summary:     "直接从环境 Kubernetes 集群读取运行中工作负载副本数与资源规格",
		Response:    LiveWorkloadSpec{},
	}, a.handleGetLiveWorkload)

	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     "/environments/{project}/k8s/manifests",
		Permission:  perm.PermConfigFileRead,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "config",
		OperationID: "listEnvK8sManifests",
		Summary:     "查询当前环境各容器服务的清单当前修订与待确认提议",
	}, a.handleListManifests)

	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     "/environments/{project}/k8s/manifests/{service}/revisions",
		Permission:  perm.PermConfigFileRead,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "config",
		OperationID: "listServiceK8sManifestRevisions",
		Summary:     "查询指定容器服务的全部清单修订与差异基线",
	}, a.handleListRevisions)

	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:      http.MethodPost,
		Pattern:     "/environments/{project}/k8s/manifests/{service}/revisions",
		Permission:  perm.PermConfigFileWrite,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "config",
		OperationID: "createServiceK8sManifestRevision",
		Summary:     "保存容器服务的新清单修订（仅允许命名空间级白名单对象）",
		Request:     SaveManifestRevisionRequest{},
		Response:    ManifestRevision{},
	}, a.handleCreateRevision)

	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:  http.MethodPost,
		Pattern: "/environments/{project}/k8s/manifests/{service}/revisions/{id}/adopt", NoRequestBody: true,
		Permission:  perm.PermConfigFileWrite,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "config",
		OperationID: "adoptServiceK8sManifestRevision",
		Summary:     "采用待确认或历史容器清单修订作为当前生效修订",
		Response:    ManifestRevision{},
	}, a.handleAdoptRevision)

	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:  http.MethodPost,
		Pattern: "/environments/{project}/k8s/manifests/{service}/revisions/{id}/ignore", NoRequestBody: true,
		Permission:  perm.PermConfigFileWrite,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "config",
		OperationID: "ignoreServiceK8sManifestProposal",
		Summary:     "忽略版本引入生成的待确认容器清单提议（保留环境现行修订）",
		Response:    ManifestRevision{},
	}, a.handleIgnoreProposal)

	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:      http.MethodPost,
		Pattern:     "/environments/{project}/k8s/drift-check",
		Permission:  perm.PermDeliveryProjectExecute,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "delivery",
		OperationID: "runK8sDriftCheck",
		Summary:     "比对环境容器集群实际对象与上次成功应用渲染结果并标记漂移",
		Request:     K8sDriftCheckRequest{},
		Response:    K8sDriftReport{},
	}, a.handleDriftCheck)
}

var (
	k8sObjectName    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	k8sNamespaceName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
)

func (a API) handleGetLiveWorkload(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID, name := r.PathValue("project"), strings.TrimSpace(r.PathValue("name"))
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	ns := strings.TrimSpace(r.URL.Query().Get("namespace"))
	if kind == "" {
		kind = "Deployment"
	}
	// 名称和命名空间直接拼进集群地址，先按 Kubernetes 的命名规则拦住，只读工作负载两种类型。
	var invalid httpx.FieldErrors
	if kind != "Deployment" && kind != "StatefulSet" {
		invalid.Add("kind", "只能读取 Deployment 或 StatefulSet")
	}
	if len(name) > 253 || !k8sObjectName.MatchString(name) {
		invalid.Add("name", "工作负载名称只能用小写字母、数字、连字符和点，不超过 253 个字符")
	}
	if ns != "" && (len(ns) > 63 || !k8sNamespaceName.MatchString(ns)) {
		invalid.Add("namespace", "命名空间只能用小写字母、数字和连字符，不超过 63 个字符")
	}
	if invalid.Any() {
		httpx.FailFields(w, invalid.List())
		return
	}
	cluster, ok, err := environment.ResolveK8sCluster(r.Context(), a.DB, a.CredentialKey, envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !ok {
		httpx.Fail(w, http.StatusUnprocessableEntity, "当前环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）")
		return
	}
	live, err := ReadLiveWorkload(r.Context(), cluster, kind, ns, name)
	if errors.Is(err, ErrLiveWorkloadNotFound) {
		// 只拼已校验过的类型、命名空间和名称，不把错误原文写进响应（TestE03NoRawInternalErrors）
		httpx.Fail(w, http.StatusNotFound, fmt.Sprintf("%s %s/%s/%s", ErrLiveWorkloadNotFound.Error(), kind, LiveWorkloadNamespace(cluster, ns), name))
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, httpx.PublicMessage(w, err, "读取集群工作负载失败，请检查集群连接和读取权限"))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, live)
}

func (a API) handleListManifests(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	items, err := ListEnvManifests(r.Context(), a.DB, r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	for i := range items {
		maskRevision(items[i].ActiveRevision)
		maskRevision(items[i].LatestPending)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (a API) handleListRevisions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	items, err := ListServiceRevisions(r.Context(), a.DB, r.PathValue("project"), strings.TrimSpace(r.PathValue("service")))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	for i := range items {
		maskRevision(&items[i])
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (a API) handleCreateRevision(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	svc := strings.TrimSpace(r.PathValue("service"))
	if svc == "" {
		httpx.FailField(w, "service", "服务名称不能为空")
		return
	}
	var req SaveManifestRevisionRequest
	if !httpx.DecodeLimit(w, r, &req, 2<<20) {
		return
	}
	if strings.TrimSpace(req.Content) == "" {
		httpx.FailField(w, "content", "容器清单内容不能为空")
		return
	}
	rev, err := CreateManualRevision(r.Context(), a.DB, envID, svc, req.Content, req.Summary, actor.ID)
	if err != nil {
		switch {
		case errors.Is(err, errManifestService):
			httpx.FailField(w, "service", errManifestService.Error())
		case errors.Is(err, errManifestContent):
			httpx.FailField(w, "content", errManifestContent.Error())
		default:
			httpx.Fail(w, http.StatusInternalServerError, "保存清单失败，请稍后重试")
		}
		return
	}
	a.recordAudit(r.Context(), envID, actor, "k8s.manifest.save", rev.ID, map[string]any{
		"serviceName": svc,
		"revision":    rev.Revision,
		"sha256":      rev.ContentSHA256,
	})
	writeRevision(w, http.StatusCreated, rev)
}

func (a API) handleAdoptRevision(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	svc := strings.TrimSpace(r.PathValue("service"))
	revID := strings.TrimSpace(r.PathValue("id"))
	rev, err := AdoptRevision(r.Context(), a.DB, envID, svc, revID, actor.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "容器清单修订不存在")
			return
		}
		httpx.FailField(w, "revisionId", "无法采用此清单修订，请检查清单格式和资源种类")
		return
	}
	a.recordAudit(r.Context(), envID, actor, "k8s.manifest.adopt", rev.ID, map[string]any{
		"serviceName":   svc,
		"revision":      rev.Revision,
		"sourceVersion": rev.SourceVersion,
	})
	writeRevision(w, http.StatusOK, rev)
}

func (a API) handleIgnoreProposal(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	svc := strings.TrimSpace(r.PathValue("service"))
	revID := strings.TrimSpace(r.PathValue("id"))
	rev, err := IgnoreProposal(r.Context(), a.DB, envID, svc, revID, actor.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "容器清单修订不存在")
			return
		}
		httpx.Fail(w, http.StatusConflict, httpx.PublicMessage(w, err, "无法忽略此容器清单提议，请刷新后重试"))
		return
	}
	a.recordAudit(r.Context(), envID, actor, "k8s.manifest.ignore", rev.ID, map[string]any{
		"serviceName":   svc,
		"revision":      rev.Revision,
		"sourceVersion": rev.SourceVersion,
	})
	writeRevision(w, http.StatusOK, rev)
}

func (a API) handleDriftCheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	var req K8sDriftCheckRequest
	if r.Body != nil && r.ContentLength != 0 {
		if !httpx.DecodeLimit(w, r, &req, 64<<10) {
			return
		}
	}
	report, err := RunK8sDriftCheck(r.Context(), a.DB, a.CredentialKey, envID, strings.TrimSpace(req.ServiceName), actor.ID)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, httpx.PublicMessage(w, err, "容器漂移检查未完成，请核对目标服务与集群配置"))
		return
	}
	a.recordAudit(r.Context(), envID, actor, "k8s.drift_check", envID, map[string]any{
		"serviceName":    req.ServiceName,
		"checkedObjects": report.CheckedObjects,
		"driftedCount":   report.DriftedCount,
	})
	httpx.WriteJSON(w, http.StatusOK, report)
}

func (a API) recordAudit(ctx context.Context, envID string, actor httpx.Actor, action, target string, detail map[string]any) {
	if a.DB == nil {
		return
	}
	actorName := strings.TrimSpace(actor.Name)
	if actorName == "" {
		actorName = actor.Username
	}
	_ = auditpkg.RecordEnv(ctx, a.DB, auditpkg.Event{
		ProjectID:    envID,
		ActorType:    "user",
		ActorID:      actor.ID,
		ActorName:    actorName,
		Action:       action,
		ResourceType: "k8s_manifest",
		ResourceID:   target,
		Detail:       detail,
	})
}
