package site

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Operations: map[string]openapi.OperationOverride{
			"POST /environments/{project}/site/certificates": {SuccessStatus: "201"},
			"POST /environments/{project}/site/prechecks":    {SuccessStatus: "201"},
		},
		Name: "delivery_site",
		Schemas: map[string]any{
			"SitePlanView": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"envId":   map[string]any{"type": "string"},
					"product": map[string]any{"type": "string"},
				},
				"required": []string{"envId", "product"},
			},
			"PrecheckRun": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":            map[string]any{"type": "string"},
					"envId":         map[string]any{"type": "string"},
					"versionId":     map[string]any{"type": "string"},
					"status":        map[string]any{"type": "string", "enum": []string{PrecheckPassed, PrecheckFailed, PrecheckWaived}},
					"gateSatisfied": map[string]any{"type": "boolean"},
					"passedCount":   map[string]any{"type": "integer"},
					"failedCount":   map[string]any{"type": "integer"},
					"waivedCount":   map[string]any{"type": "integer"},
				},
				"required": []string{"id", "envId", "status", "gateSatisfied"},
			},
			"LiveInventoryEntry": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"envId":           map[string]any{"type": "string"},
					"serviceName":     map[string]any{"type": "string"},
					"targetKey":       map[string]any{"type": "string"},
					"targetKind":      map[string]any{"type": "string", "enum": []string{"host", "container"}},
					"version":         map[string]any{"type": "string"},
					"previousVersion": map[string]any{"type": "string"},
					"runningReplicas": map[string]any{"type": "integer"},
					"sourceStatus":    map[string]any{"type": "string", "enum": []string{LedgerSourceVerified, LedgerSourceInferred, LedgerSourceReconciled}},
					"externalChanges": map[string]any{"type": "integer"},
				},
				"required": []string{"envId", "serviceName", "targetKey", "version", "sourceStatus"},
			},
		},
	})
}

// RegisterRoutes mounts environment-scoped Site Planning, Precheck, Certificate, and Live Inventory routes.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	// Deployment planning
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/site/plan",
		Permission: perm.PermDeliveryParamRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Response:   SitePlanView{}, Summary: "获取现场部署规划、脱敏参数值、自动生成主机参数与证书到期状态",
	}, s.handleGetSitePlan)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPut,
		Pattern:    "/environments/{project}/site/plan",
		Permission: perm.PermDeliveryParamWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "保存现场部署规划与参数取值（按版本参数定义强校验）",
		Request:    SavePlanRequest{},
		Response:   SitePlanView{},
	}, s.handleSaveSitePlan)

	// Certificates
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/site/certificates",
		Permission: perm.PermDeliveryParamRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Summary:    "查询现场证书与到期提醒列表", Response: struct {
			Items []SiteCertificate `json:"items"`
			Total int               `json:"total"`
		}{},
	}, s.handleListCertificates)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPost,
		Pattern:    "/environments/{project}/site/certificates",
		Permission: perm.PermDeliveryParamWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "登记或更新现场证书到期信息",
		Request:    UpsertCertificateRequest{},
		Response:   SiteCertificate{},
	}, s.handleUpsertCertificate)

	// Prechecks
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPost,
		Pattern:    "/environments/{project}/site/prechecks",
		Permission: perm.PermDeliveryProjectExecute,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "执行部署前预检（逐主机、脚本、参数、连通性与证书检查）",
		Request:    RunPrecheckRequest{},
		Response:   PrecheckRun{},
	}, s.handleRunPrecheck)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/site/prechecks/latest",
		Permission: perm.PermDeliveryProjectRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Summary:    "获取当前环境最近一次部署前预检结果",
		Response:   PrecheckRun{},
	}, s.handleGetLatestPrecheck)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPost,
		Pattern:    "/environments/{project}/site/prechecks/{runId}/items/{itemId}/waive",
		Permission: perm.PermDeliveryProjectExecute,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "豁免单项失败的部署前预检项（理由选填，记审计）",
		Request:    WaivePrecheckRequest{},
		Response:   PrecheckRun{},
	}, s.handleWaivePrecheckItem)

	// Live Inventory Ledger + Running Specs + Inferred Bootstrap + Drift Check
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/site/inventory",
		Permission: perm.PermDeliveryProjectRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Summary:    "查询现网台账（各服务实例当前版本、制品摘要、运行中规格与检查状态）", Response: struct {
			Items []LiveInventoryEntry `json:"items"`
			Total int                  `json:"total"`
		}{},
	}, s.handleListInventory)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodGet,
		Pattern: "/environments/{project}/site/inventory/running-specs", Response: struct {
			Items []map[string]any `json:"items"`
			Total int              `json:"total"`
		}{},
		Permission: perm.PermDeliveryProjectRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Summary:    "从现网台账读取各服务运行中的副本数与资源规格",
	}, s.handleGetRunningSpecs)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPost,
		Pattern:    "/environments/{project}/site/inventory/bootstrap-inferred",
		Permission: perm.PermDeliveryProjectWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "从历史成功工程和堆栈记录推断生成存量台账（标为推断待确认）",
		Request:    BootstrapInferredRequest{},
	}, s.handleBootstrapInferred)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodPost,
		Pattern: "/environments/{project}/site/inventory/confirm", Response: struct {
			Confirmed bool `json:"confirmed"`
		}{},
		Permission: perm.PermDeliveryProjectWrite,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "人工核对确认推断的现网台账记录",
		Request:    ConfirmInferredRequest{},
	}, s.handleConfirmInferred)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodPost,
		Pattern: "/environments/{project}/site/inventory/acknowledge", Response: struct {
			Acknowledged int `json:"acknowledged"`
		}{},
		Permission: perm.PermDeliveryProjectExecute,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "确认已核对主机的台账外操作记录（B09）",
		Request:    AcknowledgeExternalEventsRequest{},
	}, s.handleAcknowledgeExternalEvents)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodPost,
		Pattern:    "/environments/{project}/site/inventory/drift-check",
		Permission: perm.PermDeliveryProjectExecute,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "现网台账主机漂移检查（尚未启用，返回 409）",
		Request:    DriftCheckRequest{},
		Response:   DriftCheckReport{},
	}, s.handleRunDriftCheck)
}

func actorSubj(r *http.Request) string {
	if st := store.SubjectTypeFromContext(r.Context()); st != "" {
		return st
	}
	return "user"
}

func (s *Service) handleGetSitePlan(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	view, err := s.GetSitePlan(r.Context(), r.PathValue("project"), r.URL.Query().Get("product"), r.URL.Query().Get("versionId"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) handleSaveSitePlan(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req SavePlanRequest
	if !httpx.DecodeLimit(w, r, &req, 2<<20) {
		return
	}
	view, err := s.SaveSitePlan(r.Context(), r.PathValue("project"), req, actor.ID, actor.Name, actorSubj(r))
	if err != nil {
		if errors.Is(err, errBindingChanged) {
			httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeConflict, "服务规划已更新，请刷新后重试", nil)
			return
		}
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		httpx.FailCode(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidationFailed, httpx.PublicMessage(w, err, "部署规划保存失败，请检查产品版本和绑定"), nil)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) handleListCertificates(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	items, err := s.ListCertificates(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s *Service) handleUpsertCertificate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in UpsertCertificateRequest
	if !httpx.DecodeLimit(w, r, &in, 128<<10) {
		return
	}
	var fe httpx.FieldErrors
	if strings.TrimSpace(in.Name) == "" {
		fe.Add("name", "证书名称不能为空")
	}
	if in.ExpiresAt.IsZero() {
		fe.Add("expiresAt", "证书过期时间不能为空")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	cert, err := s.UpsertCertificate(r.Context(), r.PathValue("project"), SiteCertificate{
		ID:          in.ID,
		Name:        in.Name,
		ServiceName: in.ServiceName,
		Subject:     in.Subject,
		ExpiresAt:   in.ExpiresAt,
	}, actor.ID, actor.Name, actorSubj(r))
	if err != nil {
		httpx.FailCode(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidationFailed, httpx.PublicMessage(w, err, "证书登记失败，请检查名称与有效期"), nil)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, cert)
}

func (s *Service) handleRunPrecheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req RunPrecheckRequest
	if !httpx.DecodeLimit(w, r, &req, 64<<10) {
		return
	}
	if strings.TrimSpace(req.VersionID) == "" {
		httpx.FailField(w, "versionId", "请选择要预检的产品版本")
		return
	}
	run, err := s.RunProjectPrecheck(r.Context(), r.PathValue("project"), strings.TrimSpace(req.VersionID), req.ProjectID, actor.ID, actor.Name, actorSubj(r))
	if err != nil {
		httpx.FailCode(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidationFailed, httpx.PublicMessage(w, err, "预检未完成，请核对产品版本和环境配置"), nil)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, run)
}

func (s *Service) handleGetLatestPrecheck(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	run, err := s.GetLatestProjectPrecheck(r.Context(), r.PathValue("project"), r.URL.Query().Get("versionId"), r.URL.Query().Get("projectId"))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "尚未执行部署前预检", nil)
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, run)
}

func (s *Service) handleWaivePrecheckItem(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req WaivePrecheckRequest
	if !httpx.DecodeLimit(w, r, &req, 64<<10) {
		return
	}
	run, err := s.WaivePrecheckItem(r.Context(), r.PathValue("project"), r.PathValue("runId"), r.PathValue("itemId"), req.Reason, actor.ID, actor.Name, actorSubj(r))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "预检记录不存在", nil)
		return
	}
	if err != nil {
		httpx.FailCode(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidationFailed, httpx.PublicMessage(w, err, "预检项豁免失败，请刷新后核对"), nil)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, run)
}

func (s *Service) handleListInventory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	items, err := s.ListLiveInventory(r.Context(), r.PathValue("project"), r.URL.Query().Get("product"), r.URL.Query().Get("serviceName"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s *Service) handleGetRunningSpecs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	items, err := s.GetRunningSpecs(r.Context(), r.PathValue("project"), r.URL.Query().Get("product"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s *Service) handleBootstrapInferred(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req BootstrapInferredRequest
	if !httpx.DecodeLimit(w, r, &req, 64<<10) {
		return
	}
	res, err := s.BootstrapInferredInventory(r.Context(), r.PathValue("project"), req.Product, actor.ID, actor.Name, actorSubj(r))
	if errors.Is(err, ErrBootstrapNeedsProduct) {
		httpx.FailField(w, "product", "请先选择产品版本再推断存量")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (s *Service) handleConfirmInferred(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req ConfirmInferredRequest
	if !httpx.DecodeLimit(w, r, &req, 64<<10) {
		return
	}
	var fe httpx.FieldErrors
	if strings.TrimSpace(req.ServiceName) == "" {
		fe.Add("serviceName", "服务名称不能为空")
	}
	if strings.TrimSpace(req.TargetKey) == "" {
		fe.Add("targetKey", "目标标识不能为空")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	if err := s.ConfirmInferredEntry(r.Context(), r.PathValue("project"), strings.TrimSpace(req.ServiceName), strings.TrimSpace(req.TargetKey), actor.ID, actor.Name, actorSubj(r)); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "现网台账条目不存在", nil)
			return
		}
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"confirmed": true})
}

func (s *Service) handleAcknowledgeExternalEvents(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req AcknowledgeExternalEventsRequest
	if !httpx.DecodeLimit(w, r, &req, 64<<10) {
		return
	}
	if strings.TrimSpace(req.TargetKey) == "" {
		httpx.FailField(w, "targetKey", "目标主机不能为空")
		return
	}
	n, err := s.AcknowledgeExternalEvents(r.Context(), r.PathValue("project"), req.TargetKey, actor.ID, actor.Name, actorSubj(r))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"acknowledged": n})
}

func (s *Service) handleRunDriftCheck(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req DriftCheckRequest
	if r.Body != nil && r.ContentLength != 0 {
		_ = httpx.DecodeLimit(w, r, &req, 64<<10)
	}
	report, err := s.RunDriftCheck(r.Context(), r.PathValue("project"), strings.TrimSpace(req.Product), actor.ID, actor.Name, actorSubj(r))
	if err != nil {
		if errors.Is(err, ErrDriftCheckDisabled) {
			httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeConflict, ErrDriftCheckDisabled.Error(), nil)
			return
		}
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}
