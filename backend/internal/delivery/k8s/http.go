package k8s

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/artifact"
	"hiops/internal/delivery/site"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const revisionContent = "/environments/{environment}/k8s/manifests/{product}/{service}/revisions/{id}/content"

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "delivery_k8s",
		Operations: map[string]openapi.OperationOverride{
			"GET " + revisionContent:      {SuccessMediaTypes: []string{"application/yaml"}},
			"GET " + previewSnapshotsPath: previewSnapshotOperation(),
			"GET " + previewVersionsPath:  previewCatalogOperation("按产品编码、版本号或名称搜索，忽略大小写，字面匹配"),
			"POST /environments/{environment}/k8s/manifests/{product}/{service}/revisions": {SuccessStatus: "201"},
		},
	})
}

// SaveManifestRevisionRequest is the request body for creating a new manual container manifest revision.
type SaveManifestRevisionRequest struct {
	BaseRevisionID string `json:"baseRevisionId" label:"开始编辑的修订" required:"true"`
	UploadID       string `json:"uploadId" label:"清单上传编号" required:"true"`
}

// K8sDriftCheckRequest is the optional filter for Kubernetes cluster drift check.
type K8sDriftCheckRequest struct {
	Product     string `json:"product,omitempty" label:"所属产品"`
	ServiceName string `json:"serviceName,omitempty" label:"服务名称"`
}

// API exposes live Kubernetes workload inspection, per-environment container manifest
// revisions (P5-20 #4), and K8s cluster drift check routes.
type API struct {
	DB            *sql.DB
	CredentialKey string
	SiteService   *site.Service
	Routes        *httpx.RouteRegistry

	ProjectAuth httpx.ProjectAuth
}

// RegisterRoutes mounts environment-scoped K8s manifest revision, live workload, and drift check routes.
func (a API) RegisterRoutes(m *http.ServeMux) {
	if a.Routes == nil {
		return
	}
	a.storage().RegisterUploads(m, a.Routes, "/environments/{environment}/k8s/manifests", perm.PermConfigFileWrite, func(w http.ResponseWriter, r *http.Request) (artifact.Owner, bool) {
		actor, ok := a.ProjectAuth(w, r, perm.LevelOperate)
		return artifact.Owner{Env: r.PathValue("environment"), Actor: actor.ID, Purpose: artifact.ContainerManifest}, ok
	})
	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: revisionContent, Permission: perm.PermConfigFileRead, Scope: httpx.ScopeEnvironment, Tag: "config",
		OperationID: "getServiceK8sManifestContent", Summary: "读取指定容器清单修订，隐藏 Secret 值",
	}, a.handleRevisionContent)
	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method:      http.MethodPost,
		Pattern:     "/environments/{environment}/k8s/manifests/{product}/{service}/preview",
		Permission:  perm.PermConfigFileRead,
		Scope:       httpx.ScopeEnvironment,
		Tag:         "config",
		OperationID: "previewServiceK8sManifestRevision",
		Summary:     "只读预览已保存的容器清单修订，另需本环境交付工程和工程参数读取权限",
		Request:     ManifestPreviewRequest{},
		Response:    ManifestPreview{},
	}, a.handlePreview)
	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: previewVersionsPath, Permission: perm.PermConfigFileRead,
		Scope: httpx.ScopeEnvironment, Tag: "config",
		OperationID: "listManifestPreviewVersions", Summary: "按已存清单修订选择预览版本", Response: ManifestPreviewVersions{},
	}, a.previewCatalogHandler(previewVersionsPath, previewVersions))
	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: previewSnapshotsPath, Permission: perm.PermConfigFileRead,
		Scope: httpx.ScopeEnvironment, Tag: "config",
		OperationID: "listManifestPreviewSnapshots", Summary: "按清单修订和产品版本选择工程参数快照", Response: ManifestPreviewSnapshots{},
	}, a.previewCatalogHandler(previewSnapshotsPath, previewSnapshots))
	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     "/environments/{environment}/k8s/workloads/{product}/{service}/live-spec",
		Permission:  perm.PermDeliveryProjectRead,
		Scope:       httpx.ScopeEnvironment,
		Tag:         "delivery",
		OperationID: "getServiceWorkloads",
		Summary:     "按实际部署清单读取本产品服务的工作负载和运行规格",
		Response:    ServiceWorkloads{},
	}, a.handleServiceWorkloads)

	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     "/environments/{environment}/k8s/manifests",
		Permission:  perm.PermConfigFileRead,
		Scope:       httpx.ScopeEnvironment,
		Tag:         "config",
		OperationID: "listEnvK8sManifests",
		Summary:     "查询当前环境各容器服务的清单当前修订与待确认提议",
		Response:    ManifestServiceList{},
	}, a.handleListManifests)

	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     "/environments/{environment}/k8s/manifests/{product}/{service}/revisions",
		Permission:  perm.PermConfigFileRead,
		Scope:       httpx.ScopeEnvironment,
		Tag:         "config",
		OperationID: "listServiceK8sManifestRevisions",
		Summary:     "查询指定容器服务的全部清单修订",
		Response:    ManifestRevisionList{},
	}, a.handleListRevisions)

	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method:      http.MethodPost,
		Pattern:     "/environments/{environment}/k8s/manifests/{product}/{service}/revisions",
		Permission:  perm.PermConfigFileWrite,
		Scope:       httpx.ScopeEnvironment,
		Tag:         "config",
		OperationID: "createServiceK8sManifestRevision",
		Summary:     "从当前修订或第一份待确认提议修改现场清单",
		Request:     SaveManifestRevisionRequest{},
		Response:    ManifestRevision{},
	}, a.handleCreateRevision)

	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method:  http.MethodPost,
		Pattern: "/environments/{environment}/k8s/manifests/{product}/{service}/revisions/{id}/adopt", NoRequestBody: true,
		Permission:  perm.PermConfigFileWrite,
		Scope:       httpx.ScopeEnvironment,
		Tag:         "config",
		OperationID: "adoptServiceK8sManifestRevision",
		Summary:     "采用待确认或历史容器清单修订作为当前生效修订",
		Response:    ManifestRevision{},
	}, a.revisionDecision(RevisionStatusActive))

	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method:  http.MethodPost,
		Pattern: "/environments/{environment}/k8s/manifests/{product}/{service}/revisions/{id}/ignore", NoRequestBody: true,
		Permission:  perm.PermConfigFileWrite,
		Scope:       httpx.ScopeEnvironment,
		Tag:         "config",
		OperationID: "ignoreServiceK8sManifestProposal",
		Summary:     "忽略版本引入生成的待确认容器清单提议（保留环境现行修订）",
		Response:    ManifestRevision{},
	}, a.revisionDecision(RevisionStatusIgnored))

	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{
		Method:      http.MethodPost,
		Pattern:     "/environments/{environment}/k8s/drift-check",
		Permission:  perm.PermDeliveryProjectExecute,
		Scope:       httpx.ScopeEnvironment,
		Tag:         "delivery",
		OperationID: "runK8sDriftCheck",
		Summary:     "比对环境容器集群实际对象与上次成功应用渲染结果并标记漂移",
		Request:     K8sDriftCheckRequest{},
		Response:    K8sDriftReport{},
	}, a.handleDriftCheck)
}

func (a API) handleServiceWorkloads(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	source := WorkloadSource{EnvID: r.PathValue("environment"), Product: r.PathValue("product"), Service: r.PathValue("service")}
	result, err := source.Read(r.Context(), a.DB, a.CredentialKey, "")
	if err != nil {
		status := http.StatusBadGateway
		if _, ok := errors.AsType[httpx.Rejection](err); ok {
			status = http.StatusUnprocessableEntity
		}
		httpx.Fail(w, status, httpx.PublicMessage(w, err, "读取集群工作负载失败，请检查集群连接和读取权限"))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (a API) handleListManifests(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := a.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	items, err := ListEnvManifests(r.Context(), a.DB, r.PathValue("environment"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ManifestServiceList{Items: items})
}

func (a API) handleListRevisions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := a.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	items, err := ListServiceRevisions(r.Context(), a.DB, r.PathValue("environment"), r.PathValue("product"), strings.TrimSpace(r.PathValue("service")))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ManifestRevisionList{Items: items})
}

func (a API) storage() artifact.Store {
	return artifact.Store{DB: a.DB, Key: a.CredentialKey}
}

func (a API) handleRevisionContent(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	rev, err := GetRevisionByID(r.Context(), a.DB, r.PathValue("environment"), r.PathValue("product"), r.PathValue("service"), r.PathValue("id"), a.CredentialKey)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, errRevisionMissing.Error())
		return
	}
	if err != nil {
		artifact.RespondError(w, err)
		return
	}
	maskRevision(&rev)
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	httpx.ServeTransfer(w, r, rev.ServiceName+".yaml", store.SHA256Hex([]byte(rev.Content)), strings.NewReader(rev.Content))
}

func (a API) handleCreateRevision(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	envID := r.PathValue("environment")
	svc := strings.TrimSpace(r.PathValue("service"))
	if svc == "" {
		httpx.FailField(w, "service", "服务名称不能为空")
		return
	}
	var req SaveManifestRevisionRequest
	if !httpx.DecodeLimit(w, r, &req, 4096) {
		return
	}
	if strings.TrimSpace(req.BaseRevisionID) == "" {
		httpx.FailField(w, "baseRevisionId", "请从当前清单修订开始编辑")
		return
	}
	if req.UploadID == "" {
		httpx.FailField(w, "uploadId", "请选择本环境已上传的清单文件")
		return
	}
	rev, err := a.saveRevision(r.Context(), envID, r.PathValue("product"), svc, req, actor)
	if err != nil {
		switch {
		case errors.Is(err, errRevisionChanged):
			httpx.Fail(w, http.StatusConflict, errRevisionChanged.Error())
		case errors.Is(err, errRevisionSame):
			httpx.FailField(w, "uploadId", errRevisionSame.Error())
		case errors.Is(err, errManifestService):
			httpx.FailField(w, "service", errManifestService.Error())
		case errors.Is(err, errManifestContent):
			httpx.FailField(w, "uploadId", errManifestContent.Error())
		default:
			artifact.RespondError(w, err)
		}
		return
	}
	writeRevision(w, http.StatusCreated, rev)
}

func (a API) revisionDecision(status string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := a.ProjectAuth(w, r, perm.LevelOperate)
		if !ok {
			return
		}
		rev, err := DecideRevision(r.Context(), a.DB, r.PathValue("environment"), r.PathValue("product"), strings.TrimSpace(r.PathValue("service")), strings.TrimSpace(r.PathValue("id")), status, actor, a.CredentialKey)
		switch {
		case err == nil:
			writeRevision(w, http.StatusOK, rev)
		case errors.Is(err, errRevisionMissing):
			httpx.Fail(w, http.StatusNotFound, errRevisionMissing.Error())
		case errors.Is(err, errRevisionNotPending):
			httpx.Fail(w, http.StatusConflict, errRevisionNotPending.Error())
		case errors.Is(err, errManifestContent):
			httpx.FailField(w, "revisionId", "无法采用此清单修订，请检查清单格式和资源种类")
		default:
			httpx.InternalError(w, err)
		}
	}
}

func (a API) handleDriftCheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	envID := r.PathValue("environment")
	var req K8sDriftCheckRequest
	if r.Body != nil && r.ContentLength != 0 {
		if !httpx.DecodeLimit(w, r, &req, 64<<10) {
			return
		}
	}
	product, service := strings.TrimSpace(req.Product), strings.TrimSpace(req.ServiceName)
	if (service == "") != (product == "") {
		httpx.FailField(w, "serviceName", "请选择产品下的容器服务")
		return
	}
	report, err := runDriftCheck(r.Context(), a.DB, a.CredentialKey, envID, product, service, actor)
	var invalid httpx.Rejection
	switch {
	case err == nil:
		httpx.WriteJSON(w, http.StatusOK, report)
	case errors.Is(err, errSnapshotChanged):
		httpx.Fail(w, http.StatusConflict, errSnapshotChanged.Error())
	case errors.As(err, &invalid):
		httpx.Fail(w, http.StatusUnprocessableEntity, invalid.Error())
	default:
		httpx.InternalError(w, err)
	}
}
