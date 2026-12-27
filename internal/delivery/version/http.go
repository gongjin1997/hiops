package version

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func versionListQueryParams() []map[string]any {
	return []map[string]any{
		{
			"name":        "product",
			"in":          "query",
			"required":    false,
			"description": "按产品编码精确筛选",
			"schema":      map[string]any{"type": "string"},
		},
		{
			"name":        "limit",
			"in":          "query",
			"required":    false,
			"description": "返回条数上限（默认 50，最大 200）",
			"schema":      map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 50},
		},
	}
}

func init() {
	fragment := openapi.Fragment{
		Name: "product_version",
		Schemas: map[string]any{
			"ProductVersion": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":             map[string]any{"type": "string"},
					"product":        map[string]any{"type": "string"},
					"name":           map[string]any{"type": "string"},
					"version":        map[string]any{"type": "string"},
					"formatVersion":  map[string]any{"type": "integer"},
					"scope":          map[string]any{"type": "string", "enum": []string{ScopePlatform, ScopeEnvLocal}},
					"envId":          map[string]any{"type": "string"},
					"manifestSha256": map[string]any{"type": "string"},
					"signedVerified": map[string]any{"type": "boolean"},
					"createdBy":      map[string]any{"type": "string"},
					"createdAt":      map[string]any{"type": "string", "format": "date-time"},
				},
				"required": []string{"id", "product", "version", "formatVersion", "scope", "manifestSha256", "createdAt"},
			},
			"VersionDiff": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"fromVersionId": map[string]any{"type": "string"},
					"fromVersion":   map[string]any{"type": "string"},
					"toVersionId":   map[string]any{"type": "string"},
					"toVersion":     map[string]any{"type": "string"},
				},
				"required": []string{"fromVersionId", "toVersionId"},
			},
		},
		Operations: map[string]openapi.OperationOverride{
			"GET /system/product-versions": {
				ResponseSchema:  "ProductVersionList",
				QueryParameters: versionListQueryParams(),
			},
			"POST /system/product-versions/import": {
				Summary:       "引入平台级产品版本（清单第 2 版：校验摘要/签名/依赖与流式搬运）",
				SuccessStatus: "201",
			},
			"GET /system/product-versions/diff": {
				Summary:        "对比两个产品版本的服务、制品、模板、脚本与参数差异",
				ResponseSchema: "VersionDiff",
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
			"GET /environments/{project}/product-versions": {
				Description:     "仅按当前环境可见的现网台账和在途执行补充 deployment。没有确切证据时省略相应字段，不表示未部署。",
				ResponseSchema:  "ProductVersionList",
				QueryParameters: versionListQueryParams(),
			},
			"GET " + candidatePath: {
				Description: "按产品编码、版本号或名称检索本环境可见的就绪版本。按创建时间和编号降序，末页省略 nextCursor。",
				QueryParameters: []map[string]any{
					{"name": "q", "in": "query", "description": "字面子串，忽略大小写", "schema": map[string]any{"type": "string"}},
					{"name": "limit", "in": "query", "description": "每页版本数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": httpx.DefaultPageSize}},
					{"name": "cursor", "in": "query", "description": "同主体、环境及查询条件的上一页游标", "schema": map[string]any{"type": "string"}},
				},
			},
			"GET " + versionFilesPath: {
				Description: "仅列本环境可见的已就绪版本登记的齐套文件。按相对路径去重、升序翻页，只返回元数据。",
				QueryParameters: []map[string]any{
					{"name": "q", "in": "query", "description": "按相对路径搜索，忽略大小写，按普通字符匹配", "schema": map[string]any{"type": "string"}},
					{"name": "limit", "in": "query", "description": "单页条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": httpx.DefaultPageSize}},
					{"name": "cursor", "in": "query", "description": "同一账号、环境、版本和搜索条件下上一页的游标", "schema": map[string]any{"type": "string"}},
				},
			},
			"POST /environments/{project}/product-versions/import-v1": {
				SuccessStatus: "201",
			},
		},
	}
	// Both list routes use the same projection. The existing empty response
	// encodes a nil slice as null, with total still equal to zero.
	openapi.ReflectSchema(ProductVersionList{}, fragment.Schemas)
	props := fragment.Schemas["ProductVersionList"].(map[string]any)["properties"].(map[string]any)
	props["items"].(map[string]any)["type"] = []string{"array", "null"}
	openapi.RegisterFragment(fragment)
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
		Method:     http.MethodPost,
		Pattern:    "/system/product-versions/import",
		Permission: perm.PermSystemIntegrationWrite,
		Scope:      httpx.ScopePlatform,
		Idempotent: true,
		Summary:    "引入清单第 2 版产品版本到平台版本库",
		Request:    ImportRequest{},
		Response:   ProductVersion{},
	}, s.handleImportPlatformVersion)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodGet,
		Pattern: "/system/product-versions/diff",
		Scope:   httpx.ScopeAuthenticated,
		Summary: "对比两个产品版本的差异",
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

	// Environment-level version views, v1 local import, script registration, and artifact registration.
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/product-versions",
		Permission: perm.PermDeliveryProjectRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Summary:    "查看当前环境可用的产品版本（含平台版本与环境本地版本）",
		Response:   ProductVersionList{},
	}, s.handleListEnvVersions)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: candidatePath, Permission: perm.PermDeliveryProjectRead,
		Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "delivery",
		OperationID: "listEnvironmentProductVersionCandidates", Summary: "分页选择本环境齐套文件所属产品版本",
		Response: ProductVersionCandidates{},
	}, s.handleVersionCandidates)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     versionFilesPath,
		Permission:  perm.PermDeliveryProjectRead,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "delivery",
		OperationID: "listEnvironmentProductVersionFiles",
		Summary:     "选择当前环境产品版本的齐套文件",
		Response:    VersionFileCandidates{},
	}, s.handleListVersionFiles)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPost,
		Pattern:    "/environments/{project}/product-versions/import-v1",
		Permission: perm.PermDeliveryProjectWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "按清单第 1 版与本环境服务目录生成只读环境本地版本",
		Request:    ImportV1Request{},
		Response:   ProductVersion{},
	}, s.handleImportEnvV1)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/product-versions/{id}/scripts",
		Permission: perm.PermOpsRecordRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Summary:    "查看产品版本在本环境的脚本登记状态、沿用与差异",
	}, s.handleGetEnvVersionScripts)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPost,
		Pattern:    "/environments/{project}/product-versions/{id}/scripts/register",
		Permission: perm.PermOpsScriptWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "按版本登记本环境脚本或仅重试同步模板和清单",
		Request:    RegisterVersionScriptsRequest{},
		Response:   VersionScriptsView{},
	}, s.handleRegisterEnvVersionScripts)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPost,
		Pattern:    "/environments/{project}/product-versions/{id}/register-artifacts",
		Permission: perm.PermOpsSoftwareWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "将版本搬运的制品登记到环境统一软件仓库以供发布直接部署",
		Request:    RegisterArtifactsRequest{},
	}, s.handleRegisterEnvArtifacts)
}

func actorSubjectType(r *http.Request) string {
	if st := store.SubjectTypeFromContext(r.Context()); st != "" {
		return st
	}
	return "user"
}

func parseLimitParam(r *http.Request, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	if n > 200 {
		return 200
	}
	return n
}

func (s *Service) handleListPlatformVersions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.ActorAuth(w, r); !ok {
		return
	}
	items, err := s.ListVersions(r.Context(), "", r.URL.Query().Get("product"), parseLimitParam(r, 50))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ProductVersionList{Items: items, Total: len(items)})
}

// Keep internal defaults for validation and comparison. Import receipts and
// detail pages only need to know whether a protected default exists.
func publicVersion(pv ProductVersion) ProductVersion {
	pv.Parameters = slices.Clone(pv.Parameters)
	for i := range pv.Parameters {
		p := &pv.Parameters[i]
		p.Sensitive = p.IsSensitive()
		p.HasDefault = p.Sensitive && strings.TrimSpace(p.DefaultValue) != ""
		if p.Sensitive {
			p.DefaultValue = ""
		}
	}
	return pv
}

func (s *Service) handleImportPlatformVersion(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.AccountAdmin(w, r)
	if !ok {
		return
	}
	var req ImportRequest
	if !decodeRegistration(w, r, &req, 1<<20) {
		return
	}
	if _, _, fe := validateImportPlatformRequest(req); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	pv, err := s.ImportManifestV2(r.Context(), req, actor.ID, actor.Name, actorSubjectType(r))
	if err != nil {
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		if registrationFailure(w, err, "scriptRegistration") {
			return
		}
		httpx.FailCode(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidationFailed, httpx.PublicMessage(w, err, "产品版本引入失败，请检查清单格式、服务依赖和制品完整性"), nil)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, publicVersion(pv))
}

func (s *Service) handleDiffVersions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ActorAuth(w, r)
	if !ok {
		return
	}
	fromID := strings.TrimSpace(r.URL.Query().Get("from"))
	toID := strings.TrimSpace(r.URL.Query().Get("to"))
	if fromID == "" || toID == "" {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "必须提供 from 与 to 版本编号", nil)
		return
	}
	versions, err := s.readVersions(r.Context(), versionReader{actorID: actor.ID}, fromID, toID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "指定的产品版本不存在", nil)
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CompareVersions(versions[0], versions[1]))
}

func (s *Service) handleGetVersion(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ActorAuth(w, r)
	if !ok {
		return
	}
	versions, err := s.readVersions(r.Context(), versionReader{actorID: actor.ID}, r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "产品版本不存在", nil)
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, publicVersion(versions[0]))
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
	item, err := s.SetVersionDisabled(r.Context(), r.PathValue("id"), req.Disabled, actor.Name)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "产品版本不存在", nil)
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}

func (s *Service) handleListEnvVersions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	items, err := s.listEnvVersions(r.Context(), actor.ID, envID, r.URL.Query().Get("product"), parseLimitParam(r, 50))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ProductVersionList{Items: items, Total: len(items)})
}

func (s *Service) handleImportEnvV1(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req ImportV1Request
	if !httpx.DecodeLimit(w, r, &req, 1<<20) {
		return
	}
	if _, fe := validateImportEnvV1Request(req); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	pv, err := s.ImportEnvLocalV1(r.Context(), r.PathValue("project"), req, actor.ID, actor.Name, actorSubjectType(r))
	if err != nil {
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		httpx.FailCode(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidationFailed, httpx.PublicMessage(w, err, "环境本地版本引入失败，请核对清单及版本是否重复"), nil)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, publicVersion(pv))
}

func (s *Service) handleGetEnvVersionScripts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	view, err := s.GetVersionScriptsForEnv(r.Context(), r.PathValue("project"), r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "产品版本不存在", nil)
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) handleRegisterEnvVersionScripts(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req RegisterVersionScriptsRequest
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeRegistration(w, r, &req, 256<<10) {
			return
		}
	}
	view, err := s.RegisterVersionScriptsForEnv(r.Context(), r.PathValue("project"), r.PathValue("id"), req, actor.ID, actor.Name, actorSubjectType(r))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "产品版本不存在", nil)
		return
	}
	if err != nil {
		if !registrationFailure(w, err, "executeUser") {
			httpx.InternalError(w, err)
		}
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) handleRegisterEnvArtifacts(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	items, err := s.RegisterArtifactsIntoEnv(r.Context(), r.PathValue("project"), r.PathValue("id"), actor.ID, actor.Name, actorSubjectType(r))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "产品版本不存在", nil)
		return
	}
	if err != nil {
		if !registrationFailure(w, err, "executeUser") {
			httpx.InternalError(w, err)
		}
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func registrationFailure(w http.ResponseWriter, err error, field string) bool {
	switch err {
	case errIdentity:
		httpx.FailField(w, field, errIdentity.Error())
	case errSyncOptions:
		httpx.FailField(w, "syncOnly", errSyncOptions.Error())
	case errSyncPending:
		httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeConflict, errSyncPending.Error(), nil)
	case errRegistrationDenied:
		httpx.FailCode(w, http.StatusForbidden, httpx.ErrCodeForbidden, errRegistrationDenied.Error(), nil)
	case errRegistrationConflict:
		httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeConflict, errRegistrationConflict.Error(), nil)
	case errInvalidScript:
		httpx.FailCode(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidationFailed, errInvalidScript.Error(), nil)
	case errRegistrationStorage:
		httpx.InternalError(w, err)
	default:
		return false
	}
	return true
}

// A null or duplicate binding must not degrade a targeted request to Z5
// registration in every environment. Keep normal strict unknown-field checks.
func decodeRegistration(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	var raw json.RawMessage
	if !httpx.DecodeLimit(w, r, &raw, limit) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if !uniqueRegistrationFields(raw, true) || dec.Decode(dst) != nil {
		httpx.Fail(w, http.StatusBadRequest, "登记请求内容无效")
		return false
	}
	return true
}

func uniqueRegistrationFields(raw json.RawMessage, top bool) bool {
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
		if !ok || seen[key] || dec.Decode(&value) != nil {
			return false
		}
		seen[key] = true
		switch key {
		case "scriptregistration":
			if !top || !uniqueRegistrationFields(value, false) {
				return false
			}
		case "executeuser", "environmentid", "synconly":
			if bytes.Equal(value, []byte("null")) {
				return false
			}
		}
	}
	return true // raw has already been parsed by DecodeLimit
}
