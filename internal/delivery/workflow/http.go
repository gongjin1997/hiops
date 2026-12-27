package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
)

const (
	projectsPath       = "/environments/{project}/delivery/projects"
	envLedgerPath      = "/environments/{project}/delivery/ledger"
	platformLedgerPath = "/system/delivery/ledger"
)

func init() {
	textParam := func(name, description string) map[string]any {
		return map[string]any{"name": name, "in": "query", "description": description, "schema": map[string]any{"type": "string"}}
	}
	ledgerParams := []map[string]any{
		textParam("q", "产品、版本或工程名的字面子串，忽略大小写"),
		textParam("product", "产品"),
		textParam("version", "版本，含回滚版本"),
		textParam("scenario", "交付场景"),
		{"name": "limit", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": ledgerDefaultLimit}},
		textParam("cursor", "同一用户、范围与筛选条件下上一页的 nextCursor"),
	}

	openapi.RegisterFragment(openapi.Fragment{
		Name: "delivery_workflow",
		Operations: map[string]openapi.OperationOverride{
			"GET /environments/{project}/delivery/projects/{id}/acceptance-report": {SuccessMediaTypes: []string{"application/json", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", "application/pdf"}, QueryParameters: []map[string]any{textParam("format", "默认 json，工作簿用 xlsx 或 excel，另可选 pdf")}},
			"GET /environments/{project}/delivery/projects/{id}/events": {QueryParameters: []map[string]any{
				textParam("after", "上次收到的事件编号"), textParam("lastEventId", "续读编号，优先于 after"), textParam("once", "传 1 读取一批后关闭连接"),
			}},
			"POST /environments/{project}/delivery/projects/{id}/actions/{action}": {AdditionalSuccess: []string{"202"}, ResponseTypes: []any{Project{}, DeliveryPlan{}, AcceptanceReport{}}, Description: "生成或重做计划返回计划，验收返回报告，其他动作返回工程。202 表示已受理，需继续查询工程状态。"},
			"POST /environments/{project}/delivery/projects":                       {SuccessStatus: "201"},
			"GET " + projectsPath: {ResponseSchema: "DeliveryProjectPage", QueryParameters: []map[string]any{
				textParam("q", "按工程编号、名称、产品或目标版本匹配字面子串，忽略大小写"),
				textParam("scenario", "交付场景"), textParam("status", "工程状态"),
				{"name": "limit", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": projectDefaultLimit}},
				textParam("cursor", "同一主体、环境、场景、状态和检索条件的上一页 nextCursor"),
			}},
			"GET " + envLedgerPath:      {QueryParameters: ledgerParams},
			"GET " + platformLedgerPath: {QueryParameters: append(ledgerParams, textParam("envId", "限定本实例内的环境"))},
		},
		Schemas: map[string]any{
			"DeliveryProjectPage": map[string]any{"type": "object", "required": []string{"items"}, "properties": map[string]any{
				"items":      map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/DeliveryProjectV2"}},
				"nextCursor": map[string]any{"type": "string"},
			}},
			"DeliveryProjectV2": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":                 map[string]any{"type": "string"},
					"envId":              map[string]any{"type": "string"},
					"name":               map[string]any{"type": "string"},
					"product":            map[string]any{"type": "string"},
					"scenario":           map[string]any{"type": "string"},
					"targetVersionId":    map[string]any{"type": "string"},
					"targetVersion":      map[string]any{"type": "string"},
					"status":             map[string]any{"type": "string"},
					"currentStep":        map[string]any{"type": "string"},
					"planDigest":         map[string]any{"type": "string"},
					"planFrozen":         map[string]any{"type": "boolean"},
					"executionRunId":     map[string]any{"type": "string"},
					"acceptanceReportId": map[string]any{"type": "string"},
					"readOnly":           map[string]any{"type": "boolean"},
				},
			},
			"DeliveryAcceptanceReport": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":             map[string]any{"type": "string"},
					"projectId":      map[string]any{"type": "string"},
					"product":        map[string]any{"type": "string"},
					"version":        map[string]any{"type": "string"},
					"manifestDigest": map[string]any{"type": "string"},
					"planDigest":     map[string]any{"type": "string"},
					"reportDigest":   map[string]any{"type": "string"},
					"acceptedBy":     map[string]any{"type": "string"},
					"signedBy":       map[string]any{"type": "string"},
				},
			},
		},
	})
}

// RegisterRoutes registers all Track-2 Delivery Workflow (P5-03) and Acceptance Report /
// Ledger (P5-18 / D2) /api/v1 routes.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	if s.Routes == nil {
		return
	}
	reg := func(spec httpx.RouteSpec, h http.HandlerFunc) {
		httpx.RegisterAPI(m, s.Routes, spec, h)
	}
	// Scenario catalog
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: "/environments/{project}/delivery/scenarios", Response: struct {
			Items []ScenarioDefinition `json:"items"`
		}{},
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "listDeliveryScenarios", Summary: "获取后端定义的交付场景与步骤树模板",
	}, s.handleListScenarios)

	// Track-2 delivery projects CRUD (status/stage NEVER writable by client!)
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: projectsPath,
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "listDeliveryProjectsV2", Summary: "查询第 2 轨交付工程列表",
	}, s.handleListProjects)
	reg(httpx.RouteSpec{
		Method: "POST", Pattern: "/environments/{project}/delivery/projects",
		Permission: perm.PermDeliveryProjectWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "delivery", OperationID: "createDeliveryProjectV2", Summary: "新建第 2 轨交付工程",
		Request: CreateProjectRequest{}, Response: Project{},
	}, s.handleCreateProject)
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: "/environments/{project}/delivery/projects/{id}",
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "getDeliveryProjectV2", Summary: "获取交付工程详情、步骤树、计划与门控状态",
		Response: Project{},
	}, s.handleGetProject)
	reg(httpx.RouteSpec{
		Method: "PATCH", Pattern: "/environments/{project}/delivery/projects/{id}",
		Permission: perm.PermDeliveryProjectWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "updateDeliveryProjectConfigV2", Summary: "修改未冻结交付工程的说明、服务选择与强制重装服务",
		Request: UpdateProjectConfigRequest{}, Response: Project{},
	}, s.handleUpdateProjectConfig)

	// Plan preview & generation
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: "/environments/{project}/delivery/projects/{id}/plan",
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "getDeliveryPlan", Summary: "预览交付计划与计划摘要",
		Response: DeliveryPlan{},
	}, s.handleGetPlan)
	reg(httpx.RouteSpec{
		Method: "POST", Pattern: "/environments/{project}/delivery/projects/{id}/plan",
		Permission: perm.PermDeliveryProjectWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "delivery", OperationID: "generateDeliveryPlan", Summary: "按场景 × 版本 × 现网台账 × 规划生成交付计划",
		Request: ActionRequest{}, Response: DeliveryPlan{},
	}, s.handleGeneratePlan)

	// Imperative workflow commands (plan/replan/start/next/retry/skip/waive/stop/reconcile/confirm-succeeded/abandon-item/verify/cancel/accept)
	reg(httpx.RouteSpec{
		Method: "POST", Pattern: "/environments/{project}/delivery/projects/{id}/actions/{action}",
		Permission: perm.PermDeliveryProjectExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "delivery", OperationID: "executeDeliveryProjectAction", Summary: "执行交付工程命令（生成计划、重新规划、开始、停止执行、核对、确认成功、放弃待核对项、调测、下一步、重试、跳过、豁免、放弃工程、验收）",
		Request: ActionRequest{},
	}, s.handleProjectAction)

	// Append-only SSE event stream with Last-Event-ID resume
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: "/environments/{project}/delivery/projects/{id}/events", StreamSSE: true,
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "streamDeliveryProjectEvents", Summary: "订阅交付工程实时事件流（SSE）",
	}, s.handleStreamEvents)

	// P5-18 Immutable acceptance report (JSON / XLSX / PDF) + Customer Sign-off
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: "/environments/{project}/delivery/projects/{id}/acceptance-report", Response: AcceptanceReport{},
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "getDeliveryAcceptanceReport", Summary: "获取或导出不可变验收报告（json/xlsx/pdf）",
	}, s.handleGetAcceptanceReport)
	reg(httpx.RouteSpec{
		Method: "POST", Pattern: "/environments/{project}/delivery/projects/{id}/acceptance-report/signoff",
		Permission: perm.PermDeliveryProjectExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "delivery", OperationID: "signoffDeliveryAcceptanceReport", Summary: "记录交付验收报告客户签收",
		Request: SignoffRequest{}, Response: AcceptanceReport{},
	}, s.handleSignoffAcceptanceReport)

	// P5-18 Delivery history ledger (env + platform, local instance only per D2)
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: envLedgerPath, Response: DeliveryLedgerPage{},
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "listEnvDeliveryLedger", Summary: "查询环境交付历史台账",
	}, s.handleEnvLedger)
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: platformLedgerPath, Response: DeliveryLedgerPage{},
		Permission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopePlatform,
		Tag: "delivery", OperationID: "listPlatformDeliveryLedger", Summary: "查询平台级本实例交付历史台账",
	}, s.handlePlatformLedger)
}

func (s *Service) handleListScenarios(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": ListScenarios()})
}

func (s *Service) handleListProjects(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	bad := func(field string) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "工程查询参数无效，请重新查询", map[string]any{"field": field})
	}
	vals, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		if strings.Contains(r.URL.RawQuery, "cursor=") {
			bad("cursor")
		} else {
			bad("q")
		}
		return
	}
	for _, field := range []string{"q", "scenario", "status", "limit", "cursor"} {
		v := vals.Get(field)
		if len(vals[field]) > 1 || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			bad(field)
			return
		}
	}
	q := projectFilter{env: r.PathValue("project"), subject: actor.SubjectType, actor: actor.ID,
		search: strings.TrimSpace(vals.Get("q")), scenario: strings.TrimSpace(vals.Get("scenario")), status: strings.TrimSpace(vals.Get("status"))}
	var c projectCursor
	if raw := vals.Get("cursor"); raw != "" {
		if len(raw) > 32768 || httpx.DecodeCursor(raw, &c) != nil || c.ID == "" || strings.ContainsRune(c.ID, 0) || c.At.IsZero() || q.cursor(c.ID, c.At) != raw {
			bad("cursor")
			return
		}
	}
	limit, _ := strconv.Atoi(vals.Get("limit"))
	page, err := s.listProjects(r.Context(), q, c, limit)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, page)
}

func (s *Service) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	raw, ok := readProjectFields(w, r)
	if !ok {
		return
	}
	var fe httpx.FieldErrors
	sel, hasSel, badSelType := extractRawSelectedServices(raw)
	if hasSel {
		delete(raw, "selectedServices")
		if badSelType {
			fe.Add("selectedServices", "选择的服务须为字符串数组")
		} else if normSel, serr := ValidateSelectedServices(sel, false); serr != nil {
			if sfe, ok := httpx.AsFieldErrors(serr); ok {
				for _, item := range sfe.List() {
					fe.Add(item.Field, item.Message)
				}
			}
		} else {
			sel = normSel
		}
	}
	b, _ := json.Marshal(raw)
	var req CreateProjectRequest
	if err := json.Unmarshal(b, &req); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求体 JSON 格式无效")
		return
	}
	if hasSel && !badSelType && len(sel) > 0 {
		req.SelectedServices = sel
	}
	if strings.TrimSpace(req.Name) == "" {
		fe.Add("name", "工程名称不能为空")
	} else if len([]rune(strings.TrimSpace(req.Name))) > 256 {
		fe.Add("name", "工程名称不能超过 256 个字符")
	}
	scenario := strings.TrimSpace(req.Scenario)
	if scenario == "" {
		fe.Add("scenario", "请选择交付场景")
	} else if !ValidScenario(scenario) {
		fe.Add("scenario", "不支持的交付场景")
	} else {
		needsVersion := scenario != ScenarioDialingTest && scenario != ScenarioRollback
		if needsVersion && strings.TrimSpace(req.TargetVersionID) == "" {
			fe.Add("targetVersionId", "该交付场景必须指定目标产品版本")
		} else if !needsVersion && strings.TrimSpace(req.Product) == "" && strings.TrimSpace(req.TargetVersionID) == "" {
			fe.Add("product", "请填写产品标识或选择目标产品版本")
		}
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	proj, err := s.CreateProject(r.Context(), r.PathValue("project"), req, actor.ID, actor.Username, actor.SubjectType)
	if err != nil {
		if fErr, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fErr.List())
			return
		}
		if _, ok := errors.AsType[*GateError](err); ok {
			writeWorkflowErr(w, err)
			return
		}
		if isUniqueViolation(err) {
			httpx.Fail(w, http.StatusConflict, "创建交付工程失败（名称可能已存在）")
			return
		}
		msg := "创建交付工程未能确认，请核对目标版本和工程列表"
		if errors.Is(err, sql.ErrNoRows) && req.TargetVersionID != "" {
			msg = "目标产品版本不存在"
		} else if input, ok := errors.AsType[projectInputError](err); ok {
			msg = input.Error()
		}
		httpx.Fail(w, http.StatusUnprocessableEntity, msg)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, proj)
}

func (s *Service) handleGetProject(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	proj, err := s.GetProject(r.Context(), r.PathValue("project"), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "交付工程不存在")
			return
		}
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, proj)
}

func (s *Service) handleUpdateProjectConfig(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	// Reject any attempt to write status/currentStep/planDigest directly!
	raw, ok := readProjectFields(w, r)
	if !ok {
		return
	}
	for _, forbidden := range []string{"status", "currentStep", "planDigest", "planFrozen", "executionStatus", "checkStatus"} {
		if _, exists := raw[forbidden]; exists {
			httpx.FailGate(w, http.StatusUnprocessableEntity, "交付工程状态与阶段由后端依据执行和检查结果推导，禁止客户端直接写入", []httpx.GateViolation{{
				Code:    "client_status_write_forbidden",
				Message: "不允许客户端直接修改字段 " + forbidden,
			}})
			return
		}
	}
	sel, hasSel, badSelType := extractRawSelectedServices(raw)
	if hasSel {
		if badSelType {
			httpx.FailField(w, "selectedServices", "选择的服务须为字符串数组")
			return
		}
		delete(raw, "selectedServices")
	}
	b, _ := json.Marshal(raw)
	var req UpdateProjectConfigRequest
	if err := json.Unmarshal(b, &req); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求体 JSON 格式无效")
		return
	}
	if hasSel {
		req.SelectedServices = sel
	}

	proj, err := s.UpdateProjectConfig(r.Context(), r.PathValue("project"), r.PathValue("id"), req, actor.ID, actor.Username, actor.SubjectType)
	if err != nil {
		writeProjectAccessError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, proj)
}

func (s *Service) handleGetPlan(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	plan, err := s.GetPlan(r.Context(), r.PathValue("project"), r.PathValue("id"))
	if err != nil {
		writeWorkflowErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, plan)
}

func (s *Service) handleGeneratePlan(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req ActionRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	plan, err := s.GeneratePlan(r.Context(), r.PathValue("project"), r.PathValue("id"), req.ForceReinstall, actor.ID, actor.Username, actor.SubjectType)
	if err != nil {
		writeWorkflowErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, plan)
}

func (s *Service) handleProjectAction(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req ActionRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	envID, projectID, action := r.PathValue("project"), r.PathValue("id"), strings.TrimSpace(r.PathValue("action"))

	switch action {
	case "plan":
		plan, err := s.GeneratePlan(r.Context(), envID, projectID, req.ForceReinstall, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, plan)
	case "replan":
		plan, err := s.ReplanProject(r.Context(), envID, projectID, req.ForceReinstall, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, plan)
	case "start":
		if err := httpx.RequireProductionConfirm(r.Context(), s.DB, envID, req.ConfirmEnvironment); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		var fe httpx.FieldErrors
		if req.OverallTimeoutSeconds != 0 && (req.OverallTimeoutSeconds < 60 || req.OverallTimeoutSeconds > MaxOverallTimeoutSeconds) {
			fe.Add("overallTimeoutSeconds", "整体超时秒数必须在 60 到 86400 之间")
		}
		if req.BatchSize != nil && *req.BatchSize < 0 {
			fe.Add("batchSize", "每批主机数不能小于 0")
		}
		if req.MaxConcurrency != nil && *req.MaxConcurrency < 0 {
			fe.Add("maxConcurrency", "最大并发数不能小于 0")
		}
		if req.FailureTolerancePercent != nil && (*req.FailureTolerancePercent < 0 || *req.FailureTolerancePercent > 100) {
			fe.Add("failureTolerancePercent", "失败容错百分比必须在 0 到 100 之间")
		}
		if fe.Any() {
			httpx.FailFields(w, fe.List())
			return
		}
		proj, err := s.StartExecution(r.Context(), envID, projectID, actor.ID, actor.Username, actor.SubjectType, ExecutionOverrides{
			OverallTimeoutSeconds:   req.OverallTimeoutSeconds,
			BatchSize:               req.BatchSize,
			MaxConcurrency:          req.MaxConcurrency,
			FailureTolerancePercent: req.FailureTolerancePercent,
		})
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusAccepted, proj)
	case "verify":
		proj, err := s.VerifyProject(r.Context(), envID, projectID, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		if proj.Status == StatusVerifying {
			httpx.WriteJSON(w, http.StatusAccepted, proj)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, proj)
	case "next":
		proj, err := s.AdvanceNextStep(r.Context(), envID, projectID, actor.ID)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, proj)
	case "retry":
		if err := httpx.RequireProductionConfirm(r.Context(), s.DB, envID, req.ConfirmEnvironment); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		var fe httpx.FieldErrors
		if req.OverallTimeoutSeconds != 0 && (req.OverallTimeoutSeconds < 60 || req.OverallTimeoutSeconds > MaxOverallTimeoutSeconds) {
			fe.Add("overallTimeoutSeconds", "整体超时秒数必须在 60 到 86400 之间")
		}
		if req.BatchSize != nil && *req.BatchSize < 0 {
			fe.Add("batchSize", "每批主机数不能小于 0")
		}
		if req.MaxConcurrency != nil && *req.MaxConcurrency < 0 {
			fe.Add("maxConcurrency", "最大并发数不能小于 0")
		}
		if req.FailureTolerancePercent != nil && (*req.FailureTolerancePercent < 0 || *req.FailureTolerancePercent > 100) {
			fe.Add("failureTolerancePercent", "失败容错百分比必须在 0 到 100 之间")
		}
		if fe.Any() {
			httpx.FailFields(w, fe.List())
			return
		}
		proj, err := s.RetryFailed(r.Context(), envID, projectID, req.UseLatestParams, actor.ID, actor.Username, actor.SubjectType, ExecutionOverrides{
			OverallTimeoutSeconds:   req.OverallTimeoutSeconds,
			BatchSize:               req.BatchSize,
			MaxConcurrency:          req.MaxConcurrency,
			FailureTolerancePercent: req.FailureTolerancePercent,
		})
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusAccepted, proj)
	case "skip", "waive":
		if strings.TrimSpace(req.PlanItemID) == "" {
			httpx.FailField(w, "planItemId", "必须指定要处理的计划项")
			return
		}
		proj, err := s.SkipOrWaiveItem(r.Context(), envID, projectID, action, req.PlanItemID, req.StepKey, req.Reason, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, proj)
	case "confirm-removed":
		if strings.TrimSpace(req.PlanItemID) == "" {
			httpx.FailField(w, "planItemId", "必须指定要处理的计划项")
			return
		}
		proj, err := s.ConfirmItemRemoved(r.Context(), envID, projectID, req.PlanItemID, req.Reason, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, proj)
	case "reconcile", "confirm-succeeded", "abandon-item":
		var fe httpx.FieldErrors
		if strings.TrimSpace(req.PlanItemID) == "" {
			fe.Add("planItemId", "必须指定要处理的计划项")
		}
		if fe.Any() {
			httpx.FailFields(w, fe.List())
			return
		}
		proj, err := s.ResolvePlanItem(r.Context(), envID, projectID, action, req.PlanItemID, req.Reason, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, proj)
	case "pause", "resume":
		httpx.Fail(w, http.StatusNotFound, "接口不存在")
	case "stop":
		proj, err := s.StopExecution(r.Context(), envID, projectID, req.Reason, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, proj)
	case "cancel", "abandon":
		proj, err := s.CancelProject(r.Context(), envID, projectID, req.Reason, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, proj)
	case "accept":
		report, err := s.AcceptProject(r.Context(), envID, projectID, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, report)
	default:
		httpx.Fail(w, http.StatusBadRequest, "不支持的交付工程命令: "+action)
	}
}

func (s *Service) projectEventPosition(ctx context.Context, envID, projectID string) (string, int64, error) {
	var status string
	var last int64
	err := s.DB.QueryRowContext(ctx, `SELECT p.status, coalesce((
 SELECT seq FROM delivery_v2_events WHERE project_id=p.id AND env_id=p.env_id ORDER BY seq DESC LIMIT 1
 ),0) FROM delivery_v2_projects p WHERE p.env_id=$1 AND p.id=$2`, envID, projectID).Scan(&status, &last)
	return status, last, err
}

func (s *Service) handleStreamEvents(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID, projectID := r.PathValue("project"), r.PathValue("id")
	ctx := r.Context()
	status, through, err := s.projectEventPosition(ctx, envID, projectID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeProjectAccessError(w, err)
		} else {
			httpx.ReadError(w, r, err)
		}
		return
	}
	sse, err := httpx.NewSSEWriter(w)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var lastSeq int64
	if hdr := strings.TrimSpace(r.Header.Get("Last-Event-ID")); hdr != "" {
		lastSeq, _ = strconv.ParseInt(hdr, 10, 64)
	}
	if q := strings.TrimSpace(r.URL.Query().Get("lastEventId")); q != "" && lastSeq == 0 {
		lastSeq, _ = strconv.ParseInt(q, 10, 64)
	}
	if q := strings.TrimSpace(r.URL.Query().Get("after")); q != "" && lastSeq == 0 {
		lastSeq, _ = strconv.ParseInt(q, 10, 64)
	}
	lastSeq = max(lastSeq, 0)
	pages := httpx.EventPages[ProjectEvent]{
		Read: func(ctx context.Context, after int64) ([]ProjectEvent, error) {
			return s.ListEventsAfter(ctx, envID, projectID, after, 100)
		},
		Fields:     func(ev *ProjectEvent) (int64, string) { return ev.Seq, ev.EventType },
		SinglePage: r.URL.Query().Get("once") == "1",
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		lastSeq, err = pages.SendThrough(ctx, sse, lastSeq, through)
		if err != nil || status == StatusAccepted || status == StatusAbandoned || pages.SinglePage {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			status, through, err = s.projectEventPosition(ctx, envID, projectID)
			if err != nil {
				return
			}
		}
	}
}

func (s *Service) handleGetAcceptanceReport(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	report, err := s.GetAcceptanceReport(r.Context(), r.PathValue("project"), r.PathValue("id"))
	if err != nil {
		writeProjectAccessError(w, err)
		return
	}
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format"))) {
	case "xlsx", "excel":
		data, err := RenderReportXLSX(report)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
		w.Header().Set("Content-Disposition", `attachment; filename="acceptance-report-`+report.ID+`.xlsx"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case "pdf":
		data := RenderReportPDF(report)
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", `attachment; filename="acceptance-report-`+report.ID+`.pdf"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	default:
		httpx.WriteJSON(w, http.StatusOK, report)
	}
}

func (s *Service) handleSignoffAcceptanceReport(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, 2<<20, false)
	if !ok {
		return
	}
	// Reject an unknown or repeated field before recording the only
	// permitted signature. Silently dropping the note cannot be repaired.
	body.Only("signedBy", "signoffNote")
	req := SignoffRequest{
		SignedBy:    body.Label("signedBy", "签收人", true),
		SignoffNote: body.Label("signoffNote", "签收备注", false),
	}
	if !body.OK(w) {
		return
	}
	report, err := s.RecordReportSignoff(r.Context(), r.PathValue("project"), r.PathValue("id"), req, actor.ID, actor.Username, actor.SubjectType)
	if err != nil {
		if errors.Is(err, errReportNotSignable) {
			httpx.Fail(w, http.StatusUnprocessableEntity, errReportNotSignable.Error())
		} else {
			writeWorkflowErr(w, err)
		}
		return
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}

func (s *Service) handleEnvLedger(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	env := r.PathValue("project")
	if env == "" || strings.TrimSpace(env) != env {
		httpx.Fail(w, 404, "环境不存在")
		return
	}
	s.writeLedgerPage(w, r, ledgerFilter{route: envLedgerPath, env: env, actor: actor.ID, subject: actor.SubjectType})
}

func (s *Service) handlePlatformLedger(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActorAuth(w, r)
	if !ok {
		return
	}
	if !actor.IsAdmin {
		httpx.Fail(w, 403, "无权查看全部环境交付台账")
		return
	}
	s.writeLedgerPage(w, r, ledgerFilter{route: platformLedgerPath, actor: actor.ID, subject: actor.SubjectType})
}

func (s *Service) writeLedgerPage(w http.ResponseWriter, r *http.Request, q ledgerFilter) {
	w.Header().Set("Cache-Control", "no-store")
	bad := func(field string) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "台账查询参数无效，请重新查询", map[string]any{"field": field})
	}
	vals, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		if strings.Contains(r.URL.RawQuery, "cursor=") {
			bad("cursor")
		} else {
			bad("q")
		}
		return
	}
	for _, field := range []string{"product", "version", "scenario", "envId", "limit", "q", "cursor"} {
		value := vals.Get(field)
		if len(vals[field]) > 1 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			bad(field)
			return
		}
	}
	if q.route == platformLedgerPath {
		q.env = strings.TrimSpace(vals.Get("envId"))
	}
	q.product = strings.TrimSpace(vals.Get("product"))
	q.version = strings.TrimSpace(vals.Get("version"))
	q.scenario = strings.TrimSpace(vals.Get("scenario"))
	q.search = strings.TrimSpace(vals.Get("q"))
	limit, _ := strconv.Atoi(vals.Get("limit"))
	var after ledgerCursor
	if raw := vals.Get("cursor"); raw != "" {
		if len(raw) > 32768 || httpx.DecodeCursor(raw, &after) != nil || after.ID == "" || strings.ContainsRune(after.ID, 0) || q.cursor(after.ID, after.At) != raw {
			bad("cursor")
			return
		}
	}
	page, err := s.ledgerPage(r.Context(), q, after, limit)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, page)
}

// These operations only have typed public rejections. An unmatched
// read/write failure may include database text and must not be echoed.
func writeProjectAccessError(w http.ResponseWriter, err error) {
	var gate *GateError
	if _, fields := httpx.AsFieldErrors(err); fields || errors.As(err, &gate) || errors.Is(err, sql.ErrNoRows) {
		writeWorkflowErr(w, err)
		return
	}
	httpx.Fail(w, http.StatusUnprocessableEntity, "交付工程或报告操作未能确认，请重新读取记录")
}

func writeWorkflowErr(w http.ResponseWriter, err error) {
	if fe, ok := httpx.AsFieldErrors(err); ok {
		httpx.FailFields(w, fe.List())
		return
	}
	var ge *GateError
	if errors.As(err, &ge) {
		status := ge.Status
		if status == 0 {
			status = http.StatusUnprocessableEntity
		}
		if len(ge.Violations) > 0 {
			switch code := ge.Violations[0].Code; code {
			case "precheck_stale", "precheck_expired", "params_unavailable":
				var reasons []string
				for _, v := range ge.Violations {
					if v.Code != code {
						break
					}
					reasons = append(reasons, v.Message)
				}
				if len(reasons) == len(ge.Violations) {
					httpx.FailCode(w, status, code, strings.Join(reasons, "；"), map[string]any{"violations": ge.Violations})
					return
				}
			}
			httpx.FailGate(w, status, ge.Message, ge.Violations)
			return
		}
		httpx.Fail(w, status, ge.Message)
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "交付工程或计划项不存在")
		return
	}
	var input projectInputError
	if errors.As(err, &input) {
		httpx.Fail(w, http.StatusUnprocessableEntity, string(input))
		return
	}
	httpx.Fail(w, http.StatusUnprocessableEntity, httpx.PublicMessage(w, err, "交付工程操作未完成，请重新读取计划及执行状态"))
}
