package version

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"hiops/internal/artifact"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const (
	versionPageSize = 50
	versionSearch   = "产品编码、版本号或名称的字面子串，忽略大小写"
)

func init() {
	library := append(openapi.CandidateParameters(versionSearch, versionPageSize),
		openapi.StringParameter("query", "product", "按产品编码精确筛选", false),
		openapi.StringParameter("query", "versionId", "按目标版本编号精确筛选", false))
	openapi.RegisterFragment(openapi.Fragment{
		Name: "product_version",
		Operations: map[string]openapi.OperationOverride{
			"GET /system/product-versions": {
				QueryParameters: library,
			},
			"POST /system/product-versions/import": {
				Summary:       "从交付目录或清单引入产品版本",
				SuccessStatus: "201",
			},
			"GET /system/product-versions/diff": {
				Summary: "对比两个产品版本的服务、制品、模板、脚本与参数差异",
				QueryParameters: []map[string]any{
					{
						"name":        "from",
						"in":          "query",
						"required":    true,
						"description": "源产品版本编号",
						"schema":      map[string]any{"type": "string", "minLength": 1},
					},
					{
						"name":        "to",
						"in":          "query",
						"required":    true,
						"description": "目标产品版本编号",
						"schema":      map[string]any{"type": "string", "minLength": 1},
					},
				},
			},
			"GET /environments/{environment}/product-versions": {
				Description:     "仅按当前环境可见的现网台账和在途执行补充 deployment。没有确切证据时省略相应字段，不表示未部署。",
				QueryParameters: library,
			},
		},
	})
}

// RegisterRoutes mounts platform-level (Decision D2) and environment-level Product Version routes.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	// Platform-level Product Version library (shared across all environments in the instance).
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:   http.MethodGet,
		Pattern:  "/system/product-versions",
		Scope:    httpx.ScopeAuthenticated,
		Summary:  "查询平台产品版本库",
		Response: ProductVersionList{},
	}, s.handleListPlatformVersions)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/system/product-versions/sources",
		Permission: perm.PermSystemIntegrationWrite,
		Scope:      httpx.ScopePlatform,
		Summary:    "列出交付源中可选的版本目录",
		Response:   VersionSources{},
	}, s.handleVersionSources)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPost,
		Pattern:    "/system/product-versions/import",
		Permission: perm.PermSystemIntegrationWrite,
		Scope:      httpx.ScopePlatform,
		Idempotent: true,
		Summary:    "从交付目录或清单引入产品版本",
		Request:    ImportRequest{},
		Response:   ProductVersion{},
	}, s.handleImportPlatformVersion)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodGet,
		Pattern: "/system/product-versions/diff",
		Scope:   httpx.ScopeAuthenticated,
		Summary: "对比两个产品版本的差异", Response: VersionDiff{},
	}, s.handleDiffVersions)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:   http.MethodGet,
		Pattern:  "/system/product-versions/{id}",
		Scope:    httpx.ScopeAuthenticated,
		Summary:  "查看不可变产品版本详情",
		Response: ProductVersion{},
	}, s.handleGetVersion)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPut,
		Pattern:    "/system/product-versions/{id}/disabled",
		Permission: perm.PermSystemIntegrationWrite,
		Scope:      httpx.ScopePlatform,
		Summary:    "停用或恢复产品版本，停用后不能用于新建交付工程",
		Request:    VersionDisableRequest{},
		Response:   ProductVersionListItem{},
	}, s.handleSetVersionDisabled)

	// Environment-level version views, script registration, and artifact registration.
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{environment}/product-versions",
		Permission: perm.PermDeliveryProjectRead,
		Scope:      httpx.ScopeEnvironment,
		Summary:    "查看产品版本及其在当前环境的部署情况",
		Response:   ProductVersionList{},
	}, s.handleListEnvVersions)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{environment}/product-versions/{id}/scripts",
		Permission: perm.PermOpsRecordRead,
		Scope:      httpx.ScopeEnvironment,
		Summary:    "查看产品版本在本环境的脚本登记状态、沿用与差异",
	}, s.handleGetEnvVersionScripts)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPost,
		Pattern:    "/environments/{environment}/product-versions/{id}/scripts/register",
		Permission: perm.PermOpsScriptWrite,
		Scope:      httpx.ScopeEnvironment,
		Idempotent: true,
		Summary:    "按版本登记本环境脚本",
		Request:    RegisterVersionScriptsRequest{},
		Response:   VersionScriptsView{},
	}, s.handleRegisterEnvVersionScripts)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPost,
		Pattern:    "/environments/{environment}/product-versions/{id}/register-artifacts",
		Permission: perm.PermOpsSoftwareWrite,
		Scope:      httpx.ScopeEnvironment,
		Idempotent: true,
		Summary:    "将版本搬运的制品登记到环境统一软件仓库以供发布直接部署",
		Request:    RegisterArtifactsRequest{},
		Response:   RegisteredArtifacts{},
	}, s.handleRegisterEnvArtifacts)
}

func actorSubjectType(r *http.Request) string {
	if st := store.SubjectTypeFromContext(r.Context()); st != "" {
		return st
	}
	return "user"
}

func (s *Service) handleListPlatformVersions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if actor, ok := s.ActorAuth(w, r); ok {
		s.writeVersionPage(w, r, actor)
	}
}

// Keep internal defaults for validation and comparison. Import receipts and
// detail pages only need to know whether a protected default exists.
func publicVersion(pv ProductVersion) ProductVersion {
	pv.Parameters = PublicParameters(pv.Parameters)
	pv.Templates = map[string]TemplateSummary{}
	for i := range pv.Services {
		svc := &pv.Services[i]
		if tpl, err := svc.deploymentTemplate(); err == nil && len(tpl.Steps) > 0 {
			pv.Templates[svc.Name] = TemplateSummary{Name: tpl.Name, Version: tpl.Version, Steps: StepTitles(tpl.Steps)}
		}
	}
	return pv
}

// PublicParameters is the shared public projection for import, version and planning responses.
func PublicParameters(parameters []ParamDefinition) []ParamDefinition {
	out := slices.Clone(parameters)
	for i := range out {
		p := &out[i]
		p.Sensitive = p.IsSensitive()
		p.HasDefault = p.Sensitive && strings.TrimSpace(p.DefaultValue) != ""
		if p.Sensitive {
			p.DefaultValue = ""
		}
	}
	return out
}

func (s *Service) handleVersionSources(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.AccountAdmin(w, r); !ok {
		return
	}
	sources, err := s.versionSources(r.Context())
	if !versionFailure(w, err) {
		httpx.WriteJSON(w, http.StatusOK, sources)
	}
}

func (s *Service) handleImportPlatformVersion(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.AccountAdmin(w, r)
	if !ok {
		return
	}
	var req ImportRequest
	if !decodeFields(w, r, &req, 1<<20) {
		return
	}
	// All input has been decoded. The remaining server-side import has no
	// network body to refresh a deadline, and follows request cancellation.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	pv, err := s.ImportManifestV2(r.Context(), req, actor.ID, actor.Name, actorSubjectType(r))
	_ = rc.SetWriteDeadline(time.Now().Add(httpx.LongTransferTimeout))
	if err != nil {
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		if errors.Is(err, artifact.ErrStorage) {
			artifact.RespondError(w, err)
			return
		}
		if errors.Is(err, store.ErrWriteCount) || errors.Is(err, errRegistrationDenied) {
			versionFailure(w, err)
			return
		}
		httpx.FailCode(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidationFailed, httpx.PublicMessage(w, err, "产品版本引入失败，请检查清单格式、服务依赖和制品完整性"), nil)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, publicVersion(pv))
}

func (s *Service) handleDiffVersions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.ActorAuth(w, r); !ok {
		return
	}
	fromID := strings.TrimSpace(r.URL.Query().Get("from"))
	toID := strings.TrimSpace(r.URL.Query().Get("to"))
	if fromID == "" || toID == "" {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "必须提供 from 与 to 版本编号", nil)
		return
	}
	versions, err := s.RequireVersions(r.Context(), fromID, toID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "指定的产品版本不存在", nil)
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CompareVersions(versions[fromID], versions[toID]))
}

func (s *Service) handleGetVersion(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.ActorAuth(w, r); !ok {
		return
	}
	id := r.PathValue("id")
	versions, err := s.readVersions(r.Context(), []string{id}, readRequired)
	if versionFailure(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, publicVersion(versions[id]))
}

func (s *Service) handleSetVersionDisabled(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActorAuth(w, r)
	if !ok {
		return
	}
	var req VersionDisableRequest
	if !httpx.DecodeLimit(w, r, &req, 1<<10) {
		return
	}
	if req.Disabled == nil {
		httpx.FailField(w, "disabled", "请指定是否停用")
		return
	}
	item, err := s.setVersionDisabled(r.Context(), r.PathValue("id"), *req.Disabled, actor.Name)
	if versionFailure(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}

func (s *Service) handleListEnvVersions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if actor, ok := s.ProjectAuth(w, r, perm.LevelRead); ok {
		s.writeVersionPage(w, r, actor)
	}
}

func (s *Service) handleGetEnvVersionScripts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	view, err := s.GetVersionScriptsForEnv(r.Context(), r.PathValue("environment"), r.PathValue("id"))
	if versionFailure(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) handleRegisterEnvVersionScripts(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var req RegisterVersionScriptsRequest
	if r.Body != nil && r.ContentLength != 0 && !decodeFields(w, r, &req, 256<<10) {
		return
	}
	view, err := s.RegisterVersionScriptsForEnv(r.Context(), r.PathValue("environment"), r.PathValue("id"), req, actor.ID, actor.Name, actorSubjectType(r))
	if versionFailure(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) handleRegisterEnvArtifacts(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var req RegisterArtifactsRequest
	if r.Body != nil && r.ContentLength != 0 && !decodeFields(w, r, &req, 64<<10) {
		return
	}
	items, err := s.registerArtifacts(r.Context(), r.PathValue("environment"), r.PathValue("id"), registrationActor{actor.ID, actor.Name, actorSubjectType(r)}, req.Comment)
	if versionFailure(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, RegisteredArtifacts{Items: items, Total: len(items)})
}

func versionFailure(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "产品版本不存在", nil)
		return true
	}
	switch err {
	case errIdentity:
		httpx.FailField(w, "executeUser", errIdentity.Error())
	case errRegistrationComment:
		httpx.FailField(w, "comment", errRegistrationComment.Error())
	case errRegistrationDenied:
		httpx.FailCode(w, http.StatusForbidden, httpx.ErrCodeForbidden, errRegistrationDenied.Error(), nil)
	case errRegistrationConflict:
		httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeConflict, errRegistrationConflict.Error(), nil)
	case errInvalidScript:
		httpx.FailCode(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidationFailed, errInvalidScript.Error(), nil)
	case errNoKitRoot:
		httpx.FailCode(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidationFailed, errNoKitRoot.Error(), nil)
	case errOpenKitRoot:
		httpx.FailCode(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidationFailed, errOpenKitRoot.Error(), nil)
	default:
		httpx.InternalError(w, err)
	}
	return true
}

// Reject duplicate and null fields before applying defaults.
func decodeFields(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	var raw json.RawMessage
	if !httpx.DecodeLimit(w, r, &raw, limit) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if !uniqueFields(raw) || dec.Decode(dst) != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return false
	}
	return true
}

func uniqueFields(raw json.RawMessage) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		name, ok := tok.(string)
		key := strings.ToLower(name)
		var value json.RawMessage
		if !ok || seen[key] || dec.Decode(&value) != nil || bytes.Equal(value, []byte("null")) {
			return false
		}
		seen[key] = true
	}
	return true // raw has already been parsed by DecodeLimit
}
