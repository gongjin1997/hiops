// Package api implements the canonical /api/v1 Application Deployment endpoints
// backed by the P5-15 unified Execution Kernel (P5-04 / 方案 6.7 / DESIGN.md 7.4 & 7.5).
package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "deploy_api_v1",
		Schemas: map[string]any{
			"DeployTemplate": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":              map[string]any{"type": "string"},
					"name":            map[string]any{"type": "string"},
					"version":         map[string]any{"type": "string"},
					"description":     map[string]any{"type": "string"},
					"readOnly":        map[string]any{"type": "boolean"},
					"sourceVersionId": map[string]any{"type": "string"},
					"parameters": map[string]any{
						"type":  "array",
						"items": map[string]any{"$ref": "#/components/schemas/TemplateParam"},
					},
					"updatedAt": map[string]any{"type": "string"},
				},
			},
			"TemplateParam": map[string]any{
				"type":     "object",
				"required": []string{"key", "type"},
				"properties": map[string]any{
					"key":          map[string]any{"type": "string", "title": "参数名"},
					"label":        map[string]any{"type": "string", "title": "显示名称"},
					"type":         map[string]any{"type": "string", "title": "参数类型", "enum": []string{ParamTypeString, ParamTypeHost, ParamTypeBool}},
					"defaultValue": map[string]any{"type": "string", "title": "默认值", "description": "未设置默认值时省略；布尔参数显式默认值以 \"true\" 或 \"false\" 表示"},
					"description":  map[string]any{"type": "string", "title": "说明"},
					"required":     map[string]any{"type": "boolean", "title": "是否必填"},
					"sensitive":    map[string]any{"type": "boolean", "title": "是否敏感"},
				},
			},
			"DeployStack": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":             map[string]any{"type": "string"},
					"name":           map[string]any{"type": "string"},
					"templateId":     map[string]any{"type": "string"},
					"status":         map[string]any{"type": "string"},
					"executionRunId": map[string]any{"type": "string"},
					"createdAt":      map[string]any{"type": "string"},
				},
			},
		},
	})
}

// Options configures the canonical /api/v1 Application Deployment service (P5-04).
type Options struct {
	ControlDB         *sql.DB
	ExecutionService  *execution.Service
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ProjectAuth       func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	OpenEnvDB         func(ctx context.Context, envID string) (*sql.DB, string, error)
}

// Service serves canonical /api/v1 templates, components, run-groups, stacks, step-types, and graphs.
type Service struct {
	Options
}

// NewService constructs a P5-04 Application Deployment API service.
func NewService(opts Options) *Service {
	return &Service{Options: opts}
}

// TemplateStep represents one normalized template step in clean /api/v1 schema.
type TemplateStep struct {
	Key       string               `json:"key"`
	Name      string               `json:"name"`
	Type      string               `json:"type"`
	DependsOn []string             `json:"dependsOn,omitempty"`
	Config    map[string]any       `json:"config,omitempty"`
	Policy    execution.StepPolicy `json:"policy,omitempty"`
}

// TemplateParam represents one template input parameter (D26: string, host, bool).
// DefaultValue is the single lossless wire representation: omitted when unset,
// and "true" or "false" when explicitly set on a boolean parameter.
type TemplateParam struct {
	Key          string `json:"key"`
	Label        string `json:"label,omitempty"`
	Type         string `json:"type,omitempty"`
	DefaultValue string `json:"defaultValue,omitempty"`
	Description  string `json:"description,omitempty"`
	Required     bool   `json:"required,omitempty"`
	Sensitive    bool   `json:"sensitive,omitempty"`

	rawType             json.RawMessage
	hasRawType          bool
	rawDefault          json.RawMessage
	hasRawDefault       bool
	rawDefaultBool      json.RawMessage
	hasRawDefBool       bool
	inputDefaultBool    *bool
	rawKeyInvalid       bool
	rawLabelInvalid     bool
	rawDescInvalid      bool
	rawTypeInvalid      bool
	rawDefaultInvalid   bool
	rawDefaultIsBool    bool
	rawDefaultBoolVal   bool
	rawDefBoolInvalid   bool
	rawRequiredInvalid  bool
	rawSensitiveInvalid bool
}

// TemplateRecord is the clean ISS-24-compliant /api/v1 deployment template object.
type TemplateRecord struct {
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	Version         string          `json:"version"`
	Description     string          `json:"description,omitempty"`
	ReadOnly        bool            `json:"readOnly"`
	SourceVersionID string          `json:"sourceVersionId,omitempty"`
	Parameters      []TemplateParam `json:"parameters"`
	Steps           []TemplateStep  `json:"steps"`
	CreatedBy       string          `json:"createdBy,omitempty"`
	UpdatedAt       string          `json:"updatedAt,omitempty"`
}

// ComponentRecord represents one reusable component template.
type ComponentRecord struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Category    string         `json:"category,omitempty"`
	Description string         `json:"description,omitempty"`
	Steps       []TemplateStep `json:"steps"`
	UpdatedAt   string         `json:"updatedAt,omitempty"`
}

// RunGroupMember references one template inside a composite run group.
type RunGroupMember struct {
	Key        string   `json:"key"`
	TemplateID string   `json:"templateId"`
	Name       string   `json:"name,omitempty"`
	DependsOn  []string `json:"dependsOn,omitempty"`
}

// RunGroupRecord represents a composite run group executed as one kernel DAG run.
type RunGroupRecord struct {
	ID          string           `json:"id"`
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Members     []RunGroupMember `json:"members"`
	UpdatedAt   string           `json:"updatedAt,omitempty"`
}

// StackRecord represents a deployment stack executed on the P5-15 Execution Kernel.
type StackRecord struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	TemplateID     string            `json:"templateId,omitempty"`
	RunGroupID     string            `json:"runGroupId,omitempty"`
	ServiceName    string            `json:"serviceName,omitempty"`
	ExecutionRunID string            `json:"executionRunId"`
	Status         string            `json:"status"`
	Parameters     map[string]string `json:"parameters,omitempty"`
	CreatedBy      string            `json:"createdBy,omitempty"`
	CreatedAt      string            `json:"createdAt,omitempty"`
	Run            *execution.Run    `json:"run,omitempty"`
}

// RegisterRoutes mounts all canonical P5-04 /api/v1 application deployment routes.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	if s.Routes == nil {
		return
	}
	reg := func(spec httpx.RouteSpec, h http.HandlerFunc) {
		httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, spec, h)
	}
	base := "/environments/{project}/deploy"

	// Capability-driven step library (returns registered execution.StepExecutor descriptors!)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/step-types", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "listDeployStepTypes", Summary: "按已注册执行器返回可用步骤类型"}, s.handleStepTypes)

	// Templates (version-owned templates read-only; save-as creates editable env-local copy)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "listDeployTemplates", Summary: "查询部署模板列表"}, s.handleListTemplates)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "createDeployTemplate", Summary: "新建环境本地部署模板"}, s.handleCreateTemplate)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getDeployTemplate", Summary: "获取部署模板详情"}, s.handleGetTemplate)
	reg(httpx.RouteSpec{Method: "PUT", Pattern: base + "/templates/{id}", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "updateDeployTemplate", Summary: "修改环境本地部署模板（版本归属只读模板拒绝修改）"}, s.handleUpdateTemplate)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates/{id}/save-as", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "saveAsDeployTemplate", Summary: "将只读版本模板另存为可编辑的环境本地模板"}, s.handleSaveAsTemplate)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}/export", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "exportDeployTemplate", Summary: "导出部署模板 JSON"}, s.handleExportTemplate)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates/import", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "importDeployTemplate", Summary: "导入部署模板 JSON"}, s.handleImportTemplate)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}/graph", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getDeployTemplateGraph", Summary: "获取部署模板步骤编排图数据"}, s.handleTemplateGraph)

	// Components
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/components", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "listDeployComponents", Summary: "查询组件模板列表"}, s.handleListComponents)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/components", Permission: perm.PermDeployComponentWrt, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "createDeployComponent", Summary: "新建组件模板"}, s.handleCreateComponent)
	reg(httpx.RouteSpec{Method: "DELETE", Pattern: base + "/components/{id}", Permission: perm.PermDeployComponentWrt, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "deleteDeployComponent", Summary: "删除组件模板"}, s.handleDeleteComponent)

	// Run groups (composite kernel execution)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/run-groups", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "listDeployRunGroups", Summary: "查询运行组列表"}, s.handleListRunGroups)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/run-groups", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "createDeployRunGroup", Summary: "新建运行组"}, s.handleCreateRunGroup)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/run-groups/{id}/graph", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getDeployRunGroupGraph", Summary: "获取运行组编排图数据"}, s.handleRunGroupGraph)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/run-groups/{id}/execute", Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "executeDeployRunGroup", Summary: "在统一执行内核上作为组合执行启动运行组"}, s.handleExecuteRunGroup)

	// Stacks (backed by Execution Kernel with retry failed steps & logs)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/stacks", Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "listDeployStacks", Summary: "查询部署堆栈列表"}, s.handleListStacks)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/stacks", Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "createDeployStack", Summary: "创建并经统一执行内核启动部署堆栈"}, s.handleCreateStack)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/stacks/{id}", Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getDeployStack", Summary: "获取部署堆栈详情与内核运行状态"}, s.handleGetStack)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/stacks/{id}/logs", Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getDeployStackLogs", Summary: "查询部署堆栈事件与步骤日志"}, s.handleGetStackLogs)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/stacks/{id}/actions/{action}", Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "executeDeployStackAction", Summary: "执行部署堆栈命令（终止 cancel、重试失败步骤 retry、续跑 resume）"}, s.handleStackAction)
}

func (s *Service) handleStepTypes(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	availability, err := s.loadStepAvailability(r.Context(), envID, envDB, appID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": availability.items})
}

func (s *Service) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := s.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM deploy_templates WHERE family='dp_appmodel_t' ORDER BY seq DESC LIMIT $1`, limit)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	items := make([]TemplateRecord, 0)
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			httpx.Fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		items = append(items, decodeTemplatePayload(id, raw))
	}
	if err := rows.Err(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Service) handleCreateTemplate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req TemplateRecord
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求体 JSON 格式无效")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "模板名称不能为空")
		return
	}
	normParams, paramFields := ValidateAndNormalizeTemplateParams(req.Parameters)
	if len(paramFields) > 0 {
		httpx.FailFields(w, paramFields)
		return
	}
	req.Parameters = normParams
	if !s.checkDatabaseScripts(w, r, req.Steps) {
		return
	}
	if err := s.validateTemplateSteps(req.Steps); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if req.Version == "" {
		req.Version = "1.0.0"
	}
	envID := r.PathValue("project")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	req.ID = store.UID()
	req.CreatedBy = actor.ID
	req.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	payload := encodeTemplatePayload(appID, req)
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_appmodel_t', $1, $2)`, req.ID, payload); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordEnvAudit(r.Context(), envID, actor, "deploy.template.create", req.ID, map[string]any{"name": req.Name, "version": req.Version})
	httpx.WriteJSON(w, http.StatusCreated, req)
}

func (s *Service) handleGetTemplate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := s.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	tpl, err := loadTemplateByID(r.Context(), envDB, r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "部署模板不存在")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, tpl)
}

func (s *Service) handleUpdateTemplate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID, tplID := r.PathValue("project"), r.PathValue("id")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	existing, err := loadTemplateByID(r.Context(), envDB, tplID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "部署模板不存在")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	// P5-04 rule: templates owned by a ProductVersion are strictly read-only!
	if existing.ReadOnly || existing.SourceVersionID != "" {
		httpx.FailGate(w, http.StatusConflict, "来自产品版本的模板只读，不能直接修改，请使用“另存为”创建环境本地模板", []httpx.GateViolation{{
			Code:    "version_template_readonly",
			Message: "模板 " + existing.Name + " 归属产品版本 " + existing.SourceVersionID + "，禁止原地修改",
		}})
		return
	}
	var req TemplateRecord
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求体 JSON 格式无效")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		req.Name = existing.Name
	}
	if strings.TrimSpace(req.Version) == "" {
		req.Version = existing.Version
	}
	normParams, paramFields := ValidateAndNormalizeTemplateParams(req.Parameters)
	if len(paramFields) > 0 {
		httpx.FailFields(w, paramFields)
		return
	}
	req.Parameters = normParams
	if !s.checkDatabaseScripts(w, r, req.Steps) {
		return
	}
	if err := s.validateTemplateSteps(req.Steps); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	req.ID = tplID
	req.ReadOnly = false
	req.SourceVersionID = ""
	req.CreatedBy = existing.CreatedBy
	req.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	payload := encodeTemplatePayload(appID, req)
	if _, err := envDB.ExecContext(r.Context(), `UPDATE deploy_templates SET payload=$2 WHERE family='dp_appmodel_t' AND id=$1`, tplID, payload); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordEnvAudit(r.Context(), envID, actor, "deploy.template.update", tplID, map[string]any{"name": req.Name})
	httpx.WriteJSON(w, http.StatusOK, req)
}

func (s *Service) handleSaveAsTemplate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID, tplID := r.PathValue("project"), r.PathValue("id")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	var raw []byte
	err = envDB.QueryRowContext(r.Context(), `SELECT payload FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, tplID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "源部署模板不存在")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	normParams, paramFields := validateRawTemplateParams(raw)
	if len(paramFields) > 0 {
		httpx.FailFields(w, paramFields)
		return
	}
	src := decodeTemplatePayload(tplID, raw)
	src.Parameters = normParams
	var in struct {
		Name        string `json:"name"`
		Version     string `json:"version"`
		Description string `json:"description"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	clone := src
	clone.ID = store.UID()
	if strings.TrimSpace(in.Name) != "" {
		clone.Name = strings.TrimSpace(in.Name)
	} else {
		clone.Name = src.Name + "-本地副本"
	}
	if strings.TrimSpace(in.Version) != "" {
		clone.Version = strings.TrimSpace(in.Version)
	}
	if strings.TrimSpace(in.Description) != "" {
		clone.Description = strings.TrimSpace(in.Description)
	}
	clone.ReadOnly = false
	clone.SourceVersionID = ""
	clone.CreatedBy = actor.ID
	clone.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if !s.checkDatabaseScripts(w, r, clone.Steps) {
		return
	}
	payload := encodeTemplatePayload(appID, clone)
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_appmodel_t', $1, $2)`, clone.ID, payload); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordEnvAudit(r.Context(), envID, actor, "deploy.template.save_as", clone.ID, map[string]any{"sourceId": tplID, "name": clone.Name})
	httpx.WriteJSON(w, http.StatusCreated, clone)
}

func (s *Service) handleExportTemplate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := s.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	tpl, err := loadTemplateByID(r.Context(), envDB, r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "部署模板不存在")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"formatVersion": 2, "template": tpl})
}

func (s *Service) handleImportTemplate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var rawEnv struct {
		Template json.RawMessage `json:"template"`
	}
	if err := json.NewDecoder(r.Body).Decode(&rawEnv); err != nil || len(rawEnv.Template) == 0 || isJSONNull(rawEnv.Template) {
		httpx.Fail(w, http.StatusBadRequest, "导入模板 JSON 格式无效或缺少模板名称")
		return
	}
	var rawMap map[string]any
	if err := json.Unmarshal(rawEnv.Template, &rawMap); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "导入模板 JSON 格式无效或缺少模板名称")
		return
	}
	var tpl TemplateRecord
	if err := json.Unmarshal(rawEnv.Template, &tpl); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "导入模板 JSON 格式无效或缺少模板名称")
		return
	}
	if strings.TrimSpace(tpl.Name) == "" {
		tpl.Name, _ = rawMap["amName"].(string)
	}
	if strings.TrimSpace(tpl.Name) == "" {
		httpx.Fail(w, http.StatusBadRequest, "导入模板 JSON 格式无效或缺少模板名称")
		return
	}
	if strings.TrimSpace(tpl.Version) == "" {
		tpl.Version, _ = rawMap["amVersion"].(string)
	}
	if strings.TrimSpace(tpl.Description) == "" {
		tpl.Description, _ = rawMap["descInfo"].(string)
	}
	normParams, paramFields := validateRawTemplateParams(rawEnv.Template)
	if len(paramFields) > 0 {
		httpx.FailFields(w, paramFields)
		return
	}
	tpl.Parameters = normParams
	if !s.checkDatabaseScripts(w, r, tpl.Steps) {
		return
	}
	if err := s.validateTemplateSteps(tpl.Steps); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	tpl.ID = store.UID()
	tpl.ReadOnly = false
	tpl.SourceVersionID = ""
	tpl.CreatedBy = actor.ID
	tpl.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if tpl.Version == "" {
		tpl.Version = "1.0.0"
	}
	payload := encodeTemplatePayload(appID, tpl)
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_appmodel_t', $1, $2)`, tpl.ID, payload); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordEnvAudit(r.Context(), envID, actor, "deploy.template.import", tpl.ID, map[string]any{"name": tpl.Name})
	httpx.WriteJSON(w, http.StatusCreated, tpl)
}

func (s *Service) handleTemplateGraph(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := s.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	tpl, err := loadTemplateByID(r.Context(), envDB, r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "部署模板不存在")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	nodes := make([]map[string]any, 0, len(tpl.Steps))
	edges := make([]map[string]string, 0)
	for i, st := range tpl.Steps {
		k := st.Key
		if k == "" {
			k = fmt.Sprintf("step-%d", i+1)
		}
		nodes = append(nodes, map[string]any{"id": k, "label": st.Name, "type": st.Type, "index": i})
		for _, dep := range st.DependsOn {
			edges = append(edges, map[string]string{"from": dep, "to": k})
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"templateId": tpl.ID, "nodes": nodes, "edges": edges})
}

func (s *Service) handleListComponents(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := s.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM deploy_templates WHERE family='dp_component_t' ORDER BY seq DESC LIMIT 100`)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	items := make([]ComponentRecord, 0)
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			httpx.Fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		var rec ComponentRecord
		_ = json.Unmarshal(raw, &rec)
		rec.ID = id
		items = append(items, rec)
	}
	if err := rows.Err(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Service) handleCreateComponent(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req ComponentRecord
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "组件名称不能为空")
		return
	}
	if !s.checkDatabaseScripts(w, r, req.Steps) {
		return
	}
	if err := s.validateTemplateSteps(req.Steps); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	envID := r.PathValue("project")
	envDB, _, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	req.ID = store.UID()
	req.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	raw, _ := json.Marshal(req)
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_component_t', $1, $2)`, req.ID, raw); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordEnvAudit(r.Context(), envID, actor, "deploy.component.create", req.ID, map[string]any{"name": req.Name})
	httpx.WriteJSON(w, http.StatusCreated, req)
}

func (s *Service) handleDeleteComponent(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID, id := r.PathValue("project"), r.PathValue("id")
	envDB, _, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM deploy_templates WHERE family='dp_component_t' AND id=$1`, id)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "组件不存在")
		return
	}
	s.recordEnvAudit(r.Context(), envID, actor, "deploy.component.delete", id, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Service) handleListRunGroups(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := s.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM deploy_run_groups WHERE family='dp_appgroup_t' ORDER BY seq DESC LIMIT 100`)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	items := make([]RunGroupRecord, 0)
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			httpx.Fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		var rec RunGroupRecord
		_ = json.Unmarshal(raw, &rec)
		rec.ID = id
		items = append(items, rec)
	}
	if err := rows.Err(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Service) handleCreateRunGroup(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req RunGroupRecord
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" || len(req.Members) == 0 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "运行组名称及至少一个模板成员必填")
		return
	}
	envID := r.PathValue("project")
	envDB, _, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	req.ID = store.UID()
	req.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	raw, _ := json.Marshal(req)
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO deploy_run_groups(family, id, payload) VALUES('dp_appgroup_t', $1, $2)`, req.ID, raw); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordEnvAudit(r.Context(), envID, actor, "deploy.rungroup.create", req.ID, map[string]any{"name": req.Name, "members": len(req.Members)})
	httpx.WriteJSON(w, http.StatusCreated, req)
}

func (s *Service) handleRunGroupGraph(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := s.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	var raw []byte
	if err := envDB.QueryRowContext(r.Context(), `SELECT payload FROM deploy_run_groups WHERE family='dp_appgroup_t' AND id=$1`, r.PathValue("id")).Scan(&raw); err != nil {
		httpx.Fail(w, http.StatusNotFound, "运行组不存在")
		return
	}
	var rg RunGroupRecord
	_ = json.Unmarshal(raw, &rg)
	nodes := make([]map[string]any, 0, len(rg.Members))
	edges := make([]map[string]string, 0)
	for i, mem := range rg.Members {
		k := mem.Key
		if k == "" {
			k = fmt.Sprintf("member-%d", i+1)
		}
		nodes = append(nodes, map[string]any{"id": k, "templateId": mem.TemplateID, "label": mem.Name})
		for _, dep := range mem.DependsOn {
			edges = append(edges, map[string]string{"from": dep, "to": k})
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"runGroupId": r.PathValue("id"), "nodes": nodes, "edges": edges})
}

func (s *Service) handleExecuteRunGroup(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID, rgID := r.PathValue("project"), r.PathValue("id")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	var raw []byte
	if err := envDB.QueryRowContext(r.Context(), `SELECT payload FROM deploy_run_groups WHERE family='dp_appgroup_t' AND id=$1`, rgID).Scan(&raw); err != nil {
		httpx.Fail(w, http.StatusNotFound, "运行组不存在")
		return
	}
	var rg RunGroupRecord
	_ = json.Unmarshal(raw, &rg)
	var in struct {
		Name        string                     `json:"name"`
		ServiceName string                     `json:"serviceName"`
		Parameters  map[string]json.RawMessage `json:"parameters"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)

	availability, err := s.loadStepAvailability(r.Context(), envID, envDB, appID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}

	var fields httpx.FieldErrors
	// Flatten member templates into ONE composite execution kernel DAG run!
	var steps []execution.StepSpec
	memberTemplates := make([]TemplateRecord, 0, len(rg.Members))
	memberLastStep := map[string]string{}
	for mi, mem := range rg.Members {
		mk := mem.Key
		if mk == "" {
			mk = fmt.Sprintf("m%d", mi+1)
		}
		tpl, err := loadTemplateByID(r.Context(), envDB, mem.TemplateID)
		if err != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, fmt.Sprintf("运行组成员模板 %s 不存在", mem.TemplateID))
			return
		}
		memberTemplates = append(memberTemplates, tpl)
		if len(tpl.Steps) == 0 {
			fields.Add(fmt.Sprintf("members[%d].steps", mi), fmt.Sprintf("运行组第 %d 个成员模板未包含任何步骤，不能创建部署堆栈", mi+1))
			continue
		}
		var baseDeps []string
		for _, dep := range mem.DependsOn {
			if last, ok := memberLastStep[dep]; ok {
				baseDeps = append(baseDeps, last)
			}
		}
		prevKey := ""
		for si, st := range tpl.Steps {
			sk := mk + ":" + st.Key
			if st.Key == "" {
				sk = fmt.Sprintf("%s:s%d", mk, si+1)
			}
			var deps []string
			if len(st.DependsOn) > 0 {
				for _, d := range st.DependsOn {
					deps = append(deps, mk+":"+d)
				}
			} else if prevKey != "" {
				deps = []string{prevKey}
			} else {
				deps = append(deps, baseDeps...)
			}
			inp, _ := json.Marshal(st.Config)
			stType := strings.TrimSpace(st.Type)
			availability.checkStep(&fields, mi+1, si, stType, inp)
			steps = append(steps, execution.StepSpec{
				Key:          sk,
				Name:         tpl.Name + "/" + st.Name,
				ExecutorType: stType,
				DependsOn:    deps,
				Input:        inp,
				Policy:       st.Policy,
			})
			prevKey = sk
		}
		if prevKey != "" {
			memberLastStep[mk] = prevKey
		}
	}
	mergedParams := mergeRunGroupMemberParams(&fields, memberTemplates)
	resolvedParams := ResolveStackParameters(&fields, mergedParams, in.Parameters)
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
	if len(steps) == 0 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "运行组未包含可执行步骤")
		return
	}
	stackName := strings.TrimSpace(in.Name)
	if stackName == "" {
		stackName = rg.Name + "-" + time.Now().UTC().Format("20060102150405")
	}
	run, err := s.ExecutionService.CreateRun(r.Context(), execution.CreateRunRequest{
		EnvID:       envID,
		Kind:        execution.KindTemplate,
		Name:        stackName,
		ServiceName: strings.TrimSpace(in.ServiceName),
		SourceRef:   rgID,
		Actor:       actor.ID,
		ActorType:   actor.SubjectType,
		Steps:       steps,
	})
	if err != nil {
		httpx.Fail(w, http.StatusConflict, err.Error())
		return
	}
	_, _ = s.ExecutionService.AdvanceRun(r.Context(), run.ID)
	run, _ = s.ExecutionService.GetRun(r.Context(), envID, run.ID)

	stack := StackRecord{
		ID:             store.UID(),
		Name:           stackName,
		RunGroupID:     rgID,
		ServiceName:    strings.TrimSpace(in.ServiceName),
		ExecutionRunID: run.ID,
		Status:         run.Status,
		Parameters:     resolvedParams,
		CreatedBy:      actor.ID,
		CreatedAt:      time.Now().UTC().Format(time.RFC3339),
		Run:            &run,
	}
	rawStack, _ := json.Marshal(stack)
	_, _ = envDB.ExecContext(r.Context(), `INSERT INTO deploy_stacks(family, id, payload) VALUES('dp_stack_v1', $1, $2)`, stack.ID, rawStack)
	s.recordEnvAudit(r.Context(), envID, actor, "deploy.rungroup.execute", stack.ID, map[string]any{"runGroupId": rgID, "executionRunId": run.ID})
	httpx.WriteJSON(w, http.StatusAccepted, stack)
}

func (s *Service) handleListStacks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, _, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM deploy_stacks WHERE family='dp_stack_v1' ORDER BY seq DESC LIMIT 100`)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	items := make([]StackRecord, 0)
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			httpx.Fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		var st StackRecord
		_ = json.Unmarshal(raw, &st)
		st.ID = id
		if st.ExecutionRunID != "" && s.ExecutionService != nil {
			if run, rerr := s.ExecutionService.GetRun(r.Context(), envID, st.ExecutionRunID); rerr == nil {
				st.Status = run.Status
			}
		}
		items = append(items, st)
	}
	if err := rows.Err(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Service) handleCreateStack(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in struct {
		Name               string                     `json:"name"`
		TemplateID         string                     `json:"templateId"`
		ServiceName        string                     `json:"serviceName"`
		Parameters         map[string]json.RawMessage `json:"parameters"`
		ConfirmEnvironment string                     `json:"confirmEnvironment"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求体 JSON 格式无效")
		return
	}
	if strings.TrimSpace(in.TemplateID) == "" {
		httpx.FailField(w, "templateId", "templateId 必填")
		return
	}
	envID := r.PathValue("project")
	if err := httpx.RequireProductionConfirm(r.Context(), s.ControlDB, envID, in.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	tpl, err := loadTemplateByID(r.Context(), envDB, in.TemplateID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "部署模板不存在")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(tpl.Steps) == 0 {
		httpx.FailField(w, "steps", "模板未包含任何步骤，不能创建部署堆栈")
		return
	}
	availability, err := s.loadStepAvailability(r.Context(), envID, envDB, appID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var fields httpx.FieldErrors
	resolvedParams := ResolveStackParameters(&fields, tpl.Parameters, in.Parameters)
	steps := make([]execution.StepSpec, 0, len(tpl.Steps))
	prev := ""
	for i, st := range tpl.Steps {
		sk := st.Key
		if sk == "" {
			sk = fmt.Sprintf("step-%d", i+1)
		}
		deps := st.DependsOn
		if len(deps) == 0 && prev != "" {
			deps = []string{prev}
		}
		stType := strings.TrimSpace(st.Type)
		inp, _ := json.Marshal(st.Config)
		availability.checkStep(&fields, 0, i, stType, inp)
		steps = append(steps, execution.StepSpec{
			Key:          sk,
			Name:         st.Name,
			ExecutorType: stType,
			DependsOn:    deps,
			Input:        inp,
			Policy:       st.Policy,
		})
		prev = sk
	}
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
	stackName := strings.TrimSpace(in.Name)
	if stackName == "" {
		stackName = tpl.Name + "-" + time.Now().UTC().Format("20060102150405")
	}
	run, err := s.ExecutionService.CreateRun(r.Context(), execution.CreateRunRequest{
		EnvID:       envID,
		Kind:        execution.KindTemplate,
		Name:        stackName,
		ServiceName: strings.TrimSpace(in.ServiceName),
		SourceRef:   tpl.ID,
		Actor:       actor.ID,
		ActorType:   actor.SubjectType,
		Steps:       steps,
	})
	if err != nil {
		httpx.Fail(w, http.StatusConflict, err.Error())
		return
	}
	_, _ = s.ExecutionService.AdvanceRun(r.Context(), run.ID)
	run, _ = s.ExecutionService.GetRun(r.Context(), envID, run.ID)

	stack := StackRecord{
		ID:             store.UID(),
		Name:           stackName,
		TemplateID:     tpl.ID,
		ServiceName:    strings.TrimSpace(in.ServiceName),
		ExecutionRunID: run.ID,
		Status:         run.Status,
		Parameters:     resolvedParams,
		CreatedBy:      actor.ID,
		CreatedAt:      time.Now().UTC().Format(time.RFC3339),
		Run:            &run,
	}
	rawStack, _ := json.Marshal(stack)
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO deploy_stacks(family, id, payload) VALUES('dp_stack_v1', $1, $2)`, stack.ID, rawStack); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordEnvAudit(r.Context(), envID, actor, "deploy.stack.create", stack.ID, map[string]any{"templateId": tpl.ID, "executionRunId": run.ID})
	httpx.WriteJSON(w, http.StatusAccepted, stack)
}

func (s *Service) handleGetStack(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID, id := r.PathValue("project"), r.PathValue("id")
	envDB, _, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	var raw []byte
	if err := envDB.QueryRowContext(r.Context(), `SELECT payload FROM deploy_stacks WHERE family='dp_stack_v1' AND id=$1`, id).Scan(&raw); err != nil {
		httpx.Fail(w, http.StatusNotFound, "部署堆栈不存在")
		return
	}
	var st StackRecord
	_ = json.Unmarshal(raw, &st)
	st.ID = id
	if st.ExecutionRunID != "" && s.ExecutionService != nil {
		if run, rerr := s.ExecutionService.GetRun(r.Context(), envID, st.ExecutionRunID); rerr == nil {
			st.Status = run.Status
			st.Run = &run
		}
	}
	httpx.WriteJSON(w, http.StatusOK, st)
}

func (s *Service) handleGetStackLogs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID, id := r.PathValue("project"), r.PathValue("id")
	envDB, _, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	var raw []byte
	if err := envDB.QueryRowContext(r.Context(), `SELECT payload FROM deploy_stacks WHERE family='dp_stack_v1' AND id=$1`, id).Scan(&raw); err != nil {
		httpx.Fail(w, http.StatusNotFound, "部署堆栈不存在")
		return
	}
	var st StackRecord
	_ = json.Unmarshal(raw, &st)
	events, err := s.ExecutionService.ListEventsAfter(r.Context(), envID, st.ExecutionRunID, 0, 200)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"stackId": id, "executionRunId": st.ExecutionRunID, "events": events})
}

func (s *Service) handleStackAction(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID, id, action := r.PathValue("project"), r.PathValue("id"), strings.TrimSpace(r.PathValue("action"))
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	var raw []byte
	if err := envDB.QueryRowContext(r.Context(), `SELECT payload FROM deploy_stacks WHERE family='dp_stack_v1' AND id=$1`, id).Scan(&raw); err != nil {
		httpx.Fail(w, http.StatusNotFound, "部署堆栈不存在")
		return
	}
	var st StackRecord
	_ = json.Unmarshal(raw, &st)
	var body struct {
		StepID             string `json:"stepId"`
		Rationale          string `json:"rationale"`
		ConfirmEnvironment string `json:"confirmEnvironment"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if action == "retry" || action == "resume" {
		if err := httpx.RequireProductionConfirm(r.Context(), s.ControlDB, envID, body.ConfirmEnvironment); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
	}
	in := execution.ResolutionInput{
		StepID:    body.StepID,
		Rationale: body.Rationale,
		ActorID:   actor.ID,
		ActorName: actor.Username,
		ActorType: actor.SubjectType,
	}
	var run execution.Run
	switch action {
	case "cancel":
		run, err = s.ExecutionService.CancelRun(r.Context(), envID, st.ExecutionRunID, in)
	case "retry", "resume":
		current, readErr := s.ExecutionService.GetRun(r.Context(), envID, st.ExecutionRunID)
		if readErr != nil {
			httpx.Fail(w, http.StatusConflict, "无法读取当前环境的堆栈执行记录")
			return
		}
		availability, checkErr := s.loadStepAvailability(r.Context(), envID, envDB, appID)
		if checkErr != nil {
			httpx.InternalError(w, checkErr)
			return
		}
		if fields := availability.retryFields(current, body.StepID); len(fields) > 0 {
			httpx.FailFields(w, fields)
			return
		}
		run, err = s.ExecutionService.RetryRun(r.Context(), envID, st.ExecutionRunID, in)
		if err == nil {
			_, _ = s.ExecutionService.AdvanceRun(r.Context(), run.ID)
			run, _ = s.ExecutionService.GetRun(r.Context(), envID, run.ID)
		}
	default:
		httpx.Fail(w, http.StatusBadRequest, "不支持的堆栈操作: "+action)
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusConflict, err.Error())
		return
	}
	st.Status = run.Status
	st.Run = &run
	s.recordEnvAudit(r.Context(), envID, actor, "deploy.stack."+action, id, map[string]any{"executionRunId": run.ID})
	httpx.WriteJSON(w, http.StatusOK, st)
}

// Templates may be composed before their execution prerequisites are in place.
func (s *Service) validateTemplateSteps(steps []TemplateStep) error {
	for i, st := range steps {
		label := fmt.Sprintf("第 %d 步", i+1)
		if name := strings.TrimSpace(st.Name); name != "" {
			label = fmt.Sprintf("第 %d 步（%s）", i+1, name)
		}
		t := strings.TrimSpace(st.Type)
		if t == "" {
			return fmt.Errorf("%s 缺少步骤类型（如为旧格式模板请先按统一步骤格式适配），无法执行", label)
		}
		if s.ExecutionService == nil || s.ExecutionService.Registry == nil {
			return fmt.Errorf("%s 无法校验步骤类型 %q：执行内核未初始化", label, t)
		}
		if _, ok := s.ExecutionService.Registry.Get(t); !ok {
			return fmt.Errorf("%s 的步骤类型 %q 不存在或尚未支持", label, t)
		}
	}
	return nil
}

func loadTemplateByID(ctx context.Context, envDB *sql.DB, id string) (TemplateRecord, error) {
	var raw []byte
	if err := envDB.QueryRowContext(ctx, `SELECT payload FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, id).Scan(&raw); err != nil {
		return TemplateRecord{}, err
	}
	return decodeTemplatePayload(id, raw), nil
}

func encodeTemplatePayload(appID string, tpl TemplateRecord) []byte {
	params := make([]TemplateParam, len(tpl.Parameters))
	for i, p := range tpl.Parameters {
		params[i] = normalizeTemplateParamForRead(p)
	}
	doc := map[string]any{
		"appId":           appID,
		"name":            tpl.Name,
		"amName":          tpl.Name,
		"version":         tpl.Version,
		"amVersion":       tpl.Version,
		"description":     tpl.Description,
		"descInfo":        tpl.Description,
		"readOnly":        tpl.ReadOnly,
		"sourceVersionId": tpl.SourceVersionID,
		"parameters":      params,
		"steps":           tpl.Steps,
		"createdBy":       tpl.CreatedBy,
		"updatedAt":       tpl.UpdatedAt,
	}
	raw, _ := json.Marshal(doc)
	return raw
}

func decodeTemplatePayload(id string, raw []byte) TemplateRecord {
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	var tpl TemplateRecord
	_ = json.Unmarshal(raw, &tpl)
	tpl.ID = id
	if tpl.Name == "" {
		tpl.Name, _ = m["amName"].(string)
	}
	if tpl.Version == "" {
		tpl.Version, _ = m["amVersion"].(string)
	}
	if tpl.Description == "" {
		tpl.Description, _ = m["descInfo"].(string)
	}
	if _, hasParams := m["parameters"]; hasParams {
		if tpl.Parameters == nil {
			tpl.Parameters = []TemplateParam{}
		} else {
			for i, p := range tpl.Parameters {
				tpl.Parameters[i] = normalizeTemplateParamForRead(p)
			}
		}
	} else {
		tpl.Parameters = decodeLegacyTemplateParams(m)
	}
	if tpl.Steps == nil {
		tpl.Steps = []TemplateStep{}
	}
	return tpl
}

func (s *Service) recordEnvAudit(ctx context.Context, envID string, actor httpx.Actor, action, resID string, detail map[string]any) {
	if s.ControlDB == nil {
		return
	}
	actorType := actor.SubjectType
	if actorType == "" || actorType == store.SubjectTypePersonalToken {
		actorType = "user"
	}
	_ = audit.RecordEnv(ctx, s.ControlDB, audit.Event{
		ProjectID:    envID,
		ActorType:    actorType,
		ActorID:      actor.ID,
		ActorName:    actor.Username,
		Action:       action,
		ResourceType: "deploy",
		ResourceID:   resID,
		Outcome:      "success",
		Detail:       detail,
	})
}
