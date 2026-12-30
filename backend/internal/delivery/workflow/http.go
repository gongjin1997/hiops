package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/sheet"
	"hiops/internal/store"

	"github.com/xuri/excelize/v2"
)

const (
	deliveryListLimit  = 50
	projectsPath       = "/environments/{environment}/delivery/projects"
	envLedgerPath      = "/environments/{environment}/delivery/ledger"
	platformLedgerPath = "/system/delivery/ledger"
)

var reportFormats = []string{"json", "xlsx", "pdf"}

func init() {
	textParam := func(name, description string) map[string]any {
		return map[string]any{"name": name, "in": "query", "description": description, "schema": map[string]any{"type": "string"}}
	}
	ledgerParams := []map[string]any{
		textParam("q", "产品、版本或工程名的字面子串，忽略大小写"),
		textParam("product", "产品"),
		textParam("version", "版本，含回滚版本"),
		textParam("scenario", "交付场景"),
		{"name": "limit", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": deliveryListLimit}},
		textParam("cursor", "同一用户、范围与筛选条件下上一页的 nextCursor"),
	}

	openapi.RegisterFragment(openapi.Fragment{
		Name: "delivery_workflow",
		Operations: map[string]openapi.OperationOverride{
			"GET /environments/{environment}/delivery/projects/{id}/acceptance-report": {SuccessMediaTypes: []string{"application/json", sheet.MediaType, "application/pdf"}, QueryParameters: []map[string]any{{"name": "format", "in": "query", "schema": map[string]any{"type": "string", "default": "json", "enum": reportFormats}}}},
			"GET /environments/{environment}/delivery/projects/{id}/events": {QueryParameters: []map[string]any{
				textParam("after", "上次收到的事件编号，Last-Event-ID 优先"), textParam("once", "传 1 读取一批后关闭连接"),
			}},
			"POST /environments/{environment}/delivery/projects/{id}/plan":             {Description: "可用 forceReinstallServices 指定强制重装服务，用 expectedProjectUpdatedAt 核对生成计划时的工程版本。"},
			"POST /environments/{environment}/delivery/projects/{id}/actions/{action}": {AdditionalSuccess: []string{"202"}, ResponseTypes: []any{Project{}, DeliveryPlan{}, AcceptanceReport{}}, Description: "生成或重做计划返回计划，验收返回报告，其他动作返回工程。202 表示已受理，需继续查询工程状态。按命令校验参数。plan、replan 可传强制重装服务和工程更新时间。abandon 需填写原因，可传工程更新时间。start、retry 可指定运行参数，只有 retry 可选最新现场参数。verify、accept 不接受参数。计划项命令须提供 planItemId。未知命令返回 404，多余参数返回 422。"},
			"POST /environments/{environment}/delivery/projects":                       {SuccessStatus: "201"},
			"GET " + projectsPath: {QueryParameters: []map[string]any{
				textParam("q", "按工程编号、名称、产品或目标版本匹配字面子串，忽略大小写"),
				textParam("scenario", "交付场景"), textParam("status", "工程状态，in_progress 包含执行中和验证中"),
				textParam("precheckId", "按游标读取候选时，只取这次预检仍覆盖的工程"),
				{"name": "page", "in": "query", "description": "工程列表页码，不能与游标参数混用", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 100000}},
				{"name": "pageSize", "in": "query", "description": "工程列表每页条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": httpx.DefaultPageSize}},
				{"name": "limit", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": deliveryListLimit}},
				textParam("cursor", "同一主体、环境、场景、状态、预检和检索条件的上一页 nextCursor"),
			}},
			"GET " + envLedgerPath:      {QueryParameters: ledgerParams},
			"GET " + platformLedgerPath: {QueryParameters: append(ledgerParams, textParam("envId", "限定本实例内的环境"))},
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
		Method: "GET", Pattern: "/environments/{environment}/delivery/scenarios", Response: struct {
			Items []ScenarioDefinition `json:"items"`
		}{},
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, Tag: "delivery", OperationID: "listDeliveryScenarios", Summary: "获取后端定义的交付场景与步骤树模板",
	}, s.handleListScenarios)

	// Track-2 delivery projects CRUD (status/stage NEVER writable by client!)
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: projectsPath, Response: DeliveryProjectPage{},
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, Tag: "delivery", OperationID: "listDeliveryProjectsV2", Summary: "查询第 2 轨交付工程列表",
	}, s.handleListProjects)
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: "/environments/{environment}/delivery/project-overview", Response: DeliveryProjectOverview{},
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, Tag: "delivery", OperationID: "getDeliveryProjectOverview", Summary: "查询工程统计与最近更新的八个工程",
	}, s.handleProjectOverview)
	reg(httpx.RouteSpec{
		Method: "POST", Pattern: "/environments/{environment}/delivery/projects",
		Permission: perm.PermDeliveryProjectWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "delivery", OperationID: "createDeliveryProjectV2", Summary: "新建第 2 轨交付工程",
		Request: CreateProjectRequest{}, Response: Project{},
	}, s.handleCreateProject)
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: "/environments/{environment}/delivery/projects/{id}",
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, Tag: "delivery", OperationID: "getDeliveryProjectV2", Summary: "获取交付工程详情、步骤树、计划与门控状态",
		Response: Project{},
	}, s.handleGetProject)
	reg(httpx.RouteSpec{
		Method: "PATCH", Pattern: "/environments/{environment}/delivery/projects/{id}",
		Permission: perm.PermDeliveryProjectWrite, Scope: httpx.ScopeEnvironment, Tag: "delivery", OperationID: "updateDeliveryProjectConfigV2", Summary: "修改未冻结交付工程的说明、服务选择与强制重装服务",
		Request: UpdateProjectConfigRequest{}, Response: Project{},
	}, s.handleUpdateProjectConfig)

	// Plan preview & generation
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: "/environments/{environment}/delivery/projects/{id}/plan",
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, Tag: "delivery", OperationID: "getDeliveryPlan", Summary: "预览交付计划与计划摘要",
		Response: DeliveryPlan{},
	}, s.handleGetPlan)
	reg(httpx.RouteSpec{
		Method: "POST", Pattern: "/environments/{environment}/delivery/projects/{id}/plan",
		Permission: perm.PermDeliveryProjectWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "delivery", OperationID: "generateDeliveryPlan", Summary: "按场景 × 版本 × 现网台账 × 规划生成交付计划",
		Request: ActionRequest{}, Response: DeliveryPlan{},
	}, s.handleGeneratePlan)

	reg(httpx.RouteSpec{
		Method: "POST", Pattern: "/environments/{environment}/delivery/projects/{id}/actions/{action}",
		DuringMaintenance: []string{"stop", "reconcile", "confirm-succeeded", "abandon-item"},
		Permission:        perm.PermDeliveryProjectExecute, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "delivery", OperationID: "executeDeliveryProjectAction", Summary: "执行交付工程命令（生成计划、重新规划、开始、停止执行、核对、确认成功、放弃待核对项、调测、下一步、重试、跳过、豁免、放弃工程、验收）",
		Request: ActionRequest{},
	}, s.handleProjectAction)

	// Append-only SSE event stream with Last-Event-ID resume
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: "/environments/{environment}/delivery/projects/{id}/events", StreamSSE: true,
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, Tag: "delivery", OperationID: "streamDeliveryProjectEvents", Summary: "订阅交付工程实时事件流（SSE）",
	}, s.handleStreamEvents)

	// P5-18 Immutable acceptance report (JSON / XLSX / PDF) + Customer Sign-off
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: "/environments/{environment}/delivery/projects/{id}/acceptance-report", Response: AcceptanceReport{},
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, Tag: "delivery", OperationID: "getDeliveryAcceptanceReport", Summary: "获取或导出不可变验收报告（json/xlsx/pdf）",
	}, s.handleGetAcceptanceReport)
	reg(httpx.RouteSpec{
		Method: "POST", Pattern: "/environments/{environment}/delivery/projects/{id}/acceptance-report/signoff",
		Permission: perm.PermDeliveryProjectExecute, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "delivery", OperationID: "signoffDeliveryAcceptanceReport", Summary: "记录交付验收报告客户签收",
		Request: SignoffRequest{}, Response: AcceptanceReport{},
	}, s.handleSignoffAcceptanceReport)

	// P5-18 Delivery history ledger (env + platform, local instance only per D2)
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: envLedgerPath, Response: DeliveryLedgerPage{},
		Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, Tag: "delivery", OperationID: "listEnvDeliveryLedger", Summary: "查询环境交付历史台账",
	}, s.handleEnvLedger)
	reg(httpx.RouteSpec{
		Method: "GET", Pattern: platformLedgerPath, Response: DeliveryLedgerPage{},
		Permission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopePlatform,
		Tag: "delivery", OperationID: "listPlatformDeliveryLedger", Summary: "查询平台级本实例交付历史台账",
	}, s.handlePlatformLedger)
}

func (s *Service) handleListScenarios(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": ListScenarios()})
}

type deliveryCursor struct {
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	Scope string    `json:"scope"`
}

type deliveryList struct {
	route, subject, actor, env, product, version, scenario, status, search, precheckID string
	limit, page                                                                        int
	after                                                                              deliveryCursor
}

// 游标只用于翻页。每页重新鉴权，且必须沿用原主体、接口、环境和筛选条件。
func (q deliveryList) cursor(id string, at time.Time) string {
	at = at.UTC()
	raw, _ := json.Marshal([]any{q.route, q.subject, q.actor, q.env, q.product, q.version, q.scenario, q.status, q.search, q.precheckID, id, at})
	return httpx.EncodeCursor(deliveryCursor{ID: id, At: at, Scope: store.TokenDigest(string(raw))})
}

func readDeliveryList(w http.ResponseWriter, r *http.Request, actor httpx.Actor, route string) (deliveryList, bool) {
	w.Header().Set("Cache-Control", "no-store")
	fields := []string{"scenario", "product", "version"}
	switch route {
	case projectsPath:
		// 工程列表支持按页码定位。编排和预检选择器用游标连续取候选。
		if params := r.URL.Query(); params.Has("page") || params.Has("pageSize") {
			p, ok := httpx.ReadPageParams(w, r, httpx.DefaultPageSize, "q", "scenario", "status")
			if !ok {
				return deliveryList{}, false
			}
			return deliveryList{env: r.PathValue("environment"), search: p.Query, scenario: strings.TrimSpace(p.Values.Get("scenario")),
				status: strings.TrimSpace(p.Values.Get("status")), page: p.Page, limit: p.PageSize}, true
		}
		fields = []string{"scenario", "status", "precheckId"}
	case platformLedgerPath:
		fields = append(fields, "envId")
	}
	p, ok := httpx.ReadCandidateParams(w, r, deliveryListLimit, fields...)
	if !ok {
		return deliveryList{}, false
	}
	field := func(name string) string { return strings.TrimSpace(p.Values.Get(name)) }
	q := deliveryList{route: route, subject: actor.SubjectType, actor: actor.ID, env: r.PathValue("environment"),
		search: p.Query, product: field("product"), version: field("version"), scenario: field("scenario"), status: field("status"), precheckID: field("precheckId"), limit: p.Limit}
	if route == platformLedgerPath {
		q.env = field("envId")
	}
	if raw := p.Cursor; raw != "" {
		c := &q.after
		if httpx.DecodeCursor(raw, c) != nil || c.ID == "" || strings.ContainsRune(c.ID, 0) || c.At.IsZero() || q.cursor(c.ID, c.At) != raw {
			httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "翻页位置无效，请重新查询", map[string]any{"field": "cursor"})
			return deliveryList{}, false
		}
	}
	return q, true
}

func (s *Service) handleListProjects(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelRead)
	if !ok {
		return
	}
	q, ok := readDeliveryList(w, r, actor, projectsPath)
	if !ok {
		return
	}
	page, err := s.listProjects(r.Context(), q)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, page)
}

func (s *Service) handleProjectOverview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	if _, ok := httpx.ReadSingleQuery(w, r); !ok {
		return
	}
	view, err := s.projectOverview(r.Context(), r.PathValue("environment"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	body, ok := readProjectFields(w, r, false)
	if !ok {
		return
	}
	var req CreateProjectRequest
	body.read("name", "工程名称须为字符串", &req.Name)
	body.read("scenario", "交付场景须为字符串", &req.Scenario)
	body.read("product", "产品名称须为字符串", &req.Product)
	body.read("targetVersionId", "目标产品版本须为字符串", &req.TargetVersionID)
	body.read("description", "说明须为字符串", &req.Description)
	body.selection(&req.SelectedServices, &req.ForceReinstallServices)
	if !body.valid(w) {
		return
	}
	proj, err := s.CreateProject(r.Context(), r.PathValue("environment"), req, actor.ID, actor.Username, actor.SubjectType)
	if err != nil {
		if _, fields := httpx.AsFieldErrors(err); fields {
			writeWorkflowErr(w, err)
			return
		}
		if _, gate := errors.AsType[*GateError](err); gate {
			writeWorkflowErr(w, err)
			return
		}
		if isUniqueViolation(err) {
			httpx.Fail(w, http.StatusConflict, "创建交付工程失败（名称可能已存在）")
			return
		}
		httpx.Fail(w, http.StatusUnprocessableEntity, "创建交付工程未能确认，请核对目标版本和工程列表")
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, proj)
}

func (s *Service) handleGetProject(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	proj, err := s.GetProject(r.Context(), r.PathValue("environment"), r.PathValue("id"))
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
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	// Reject any attempt to write status/currentStep/planDigest directly!
	body, ok := readProjectFields(w, r, false)
	if !ok {
		return
	}
	for _, forbidden := range []string{"status", "currentStep", "planDigest", "planFrozen", "executionStatus", "checkStatus"} {
		if body.Has(forbidden) {
			httpx.FailGate(w, http.StatusUnprocessableEntity, "交付工程状态与阶段由后端依据执行和检查结果推导，禁止客户端直接写入", []httpx.GateViolation{{
				Code:    "client_status_write_forbidden",
				Message: "不允许客户端直接修改字段 " + forbidden,
			}})
			return
		}
	}
	var req UpdateProjectConfigRequest
	body.read("description", "说明须为字符串", &req.Description)
	body.read("expectedProjectUpdatedAt", "请原样传回工程更新时间", &req.ExpectedProjectUpdatedAt)
	body.selection(&req.SelectedServices, &req.ForceReinstallServices)
	if !body.valid(w) {
		return
	}
	proj, err := s.UpdateProjectConfig(r.Context(), r.PathValue("environment"), r.PathValue("id"), req, actor.ID, actor.Username, actor.SubjectType)
	if err != nil {
		writeProjectAccessError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, proj)
}

func (s *Service) handleGetPlan(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	plan, err := s.GetPlan(r.Context(), r.PathValue("environment"), r.PathValue("id"))
	if err != nil {
		writeWorkflowErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, plan)
}

func (s *Service) handleGeneratePlan(w http.ResponseWriter, r *http.Request) {
	s.projectAction(w, r, "plan")
}

func (s *Service) handleProjectAction(w http.ResponseWriter, r *http.Request) {
	s.projectAction(w, r, strings.TrimSpace(r.PathValue("action")))
}

func (s *Service) projectAction(w http.ResponseWriter, r *http.Request, action string) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	req, ok := readProjectAction(w, r, action)
	if !ok {
		return
	}
	envID, projectID := r.PathValue("environment"), r.PathValue("id")
	switch action {
	case "plan":
		plan, err := s.GeneratePlan(r.Context(), envID, projectID, req, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, plan)
	case "replan":
		plan, err := s.ReplanProject(r.Context(), envID, projectID, req, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, plan)
	case "start", "retry":
		if err := httpx.RequireProductionConfirm(r.Context(), s.DB, envID, req.ConfirmEnvironment); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		dispatch := s.StartExecution
		if action == "retry" {
			dispatch = s.RetryFailed
		}
		proj, err := dispatch(r.Context(), envID, projectID, actor, req.ExecutionOverrides)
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
		proj, err := s.AdvanceNextStep(r.Context(), envID, projectID, req.StepKey, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, proj)
	case "skip", "waive":
		proj, err := s.SkipOrWaiveItem(r.Context(), envID, projectID, action, req, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, proj)
	case "confirm-removed":
		proj, err := s.ConfirmItemRemoved(r.Context(), envID, projectID, req, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, proj)
	case "reconcile", "confirm-succeeded", "abandon-item":
		proj, err := s.ResolvePlanItem(r.Context(), envID, projectID, action, req, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, proj)
	case "stop":
		proj, err := s.StopExecution(r.Context(), envID, projectID, req.Reason, actor.ID, actor.Username, actor.SubjectType)
		if err != nil {
			writeWorkflowErr(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, proj)
	case "abandon":
		proj, err := s.AbandonProject(r.Context(), envID, projectID, req, actor.ID, actor.Username, actor.SubjectType)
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
	}
}

func (s *Service) projectEventPosition(ctx context.Context, envID, projectID string) (string, int64, error) {
	var status string
	var last int64
	err := s.DB.QueryRowContext(ctx, `SELECT p.status, coalesce((
 SELECT seq FROM delivery_v2_events WHERE project_id=p.id AND environment_id=p.environment_id ORDER BY seq DESC LIMIT 1
 ),0) FROM delivery_v2_projects p WHERE p.environment_id=$1 AND p.id=$2`, envID, projectID).Scan(&status, &last)
	return status, last, err
}

func (s *Service) handleStreamEvents(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	lastSeq, once, ok := httpx.ReadEventQuery(w, r, "once")
	if !ok {
		return
	}
	envID, projectID := r.PathValue("environment"), r.PathValue("id")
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
	pages := httpx.EventPages[ProjectEvent]{
		Read: func(ctx context.Context, after int64) ([]ProjectEvent, error) {
			return s.projectEvents(ctx, envID, projectID, after)
		},
		Fields:     func(ev *ProjectEvent) (int64, string) { return ev.Seq, ev.EventType },
		SinglePage: once,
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
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	query, ok := httpx.ReadSingleQuery(w, r, "format")
	if !ok {
		return
	}
	format := query.Get("format")
	if !query.Has("format") {
		format = "json"
	} else if !slices.Contains(reportFormats, format) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "报告格式仅支持 json、xlsx 和 pdf", map[string]any{"field": "format"})
		return
	}
	report, err := s.GetAcceptanceReport(r.Context(), r.PathValue("environment"), r.PathValue("id"))
	if err != nil {
		writeProjectAccessError(w, err)
		return
	}
	var data []byte
	switch format {
	case "xlsx":
		data, err = RenderReportXLSX(report)
		if errors.Is(err, excelize.ErrCellCharsLength) {
			httpx.FailCode(w, 422, httpx.ErrCodeValidationFailed, "验收报告内容超过工作表单元格上限，请下载 JSON 查看完整记录", nil)
			return
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		w.Header().Set("Content-Type", sheet.MediaType)
	case "pdf":
		data = RenderReportPDF(report)
		w.Header().Set("Content-Type", "application/pdf")
	default:
		httpx.WriteJSON(w, http.StatusOK, report)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="acceptance-report-`+report.ID+"."+format+`"`)
	_, _ = w.Write(data)
}

func (s *Service) handleSignoffAcceptanceReport(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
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
	report, err := s.RecordReportSignoff(r.Context(), r.PathValue("environment"), r.PathValue("id"), req, actor.ID, actor.Username, actor.SubjectType)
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
	actor, ok := s.ProjectAuth(w, r, perm.LevelRead)
	if !ok {
		return
	}
	env := r.PathValue("environment")
	if env == "" || strings.TrimSpace(env) != env {
		httpx.Fail(w, 404, "环境不存在")
		return
	}
	s.writeLedgerPage(w, r, actor, envLedgerPath)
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
	s.writeLedgerPage(w, r, actor, platformLedgerPath)
}

func (s *Service) writeLedgerPage(w http.ResponseWriter, r *http.Request, actor httpx.Actor, route string) {
	q, ok := readDeliveryList(w, r, actor, route)
	if !ok {
		return
	}
	page, err := s.ledgerPage(r.Context(), q)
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
	httpx.Fail(w, http.StatusUnprocessableEntity, httpx.PublicMessage(w, err, "交付工程操作未完成，请重新读取计划及执行状态"))
}
