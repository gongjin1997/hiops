package site

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Operations: map[string]openapi.OperationOverride{
			"GET /environments/{environment}/site/plan": {QueryParameters: []map[string]any{
				openapi.StringParameter("query", "product", "产品标识。与版本编号至少填一项", false),
				openapi.StringParameter("query", "versionId", "就绪版本编号。填写产品标识时须属于该产品", false),
				openapi.StringParameter("query", "projectId", "限制在该工程的版本和所选服务内", false),
			}},
			"GET /environments/{environment}/site/plan/history": {QueryParameters: []map[string]any{
				openapi.StringParameter("query", "q", "产品、服务、参数名或操作人", false),
				openapi.StringParameter("query", "product", "限定产品标识", false),
				openapi.StringParameter("query", "category", "类别，site_plan 或 spec", false),
				openapi.StringParameter("query", "serviceName", "服务名称", false),
				openapi.StringParameter("query", "key", "参数名", false),
				openapi.StringParameter("query", "limit", "每页条数，默认 50，最多 200", false),
				openapi.StringParameter("query", "before", "上一页返回的 nextCursor", false),
			}},
			"GET /environments/{environment}/site/inventory": {QueryParameters: []map[string]any{
				openapi.StringParameter("query", "product", "产品标识", false),
				openapi.StringParameter("query", "serviceName", "服务名称", false),
			}},
			"GET /environments/{environment}/site/inventory/changes": {QueryParameters: []map[string]any{
				openapi.StringParameter("query", "serviceName", "台账服务名", true),
				openapi.StringParameter("query", "targetKey", "主机或工作负载", true),
				openapi.StringParameter("query", "state", "pending 待核对（默认），reviewed 已核对", false),
				openapi.StringParameter("query", "page", "页码，默认 1", false),
				openapi.StringParameter("query", "pageSize", "每页条数，默认 20，最多 200", false),
			}},
			"GET /environments/{environment}/site/inventory/running-specs": {QueryParameters: []map[string]any{
				openapi.StringParameter("query", "product", "产品标识，按该产品内的服务汇总", true),
			}},
			"GET /environments/{environment}/site/prechecks/latest": {QueryParameters: []map[string]any{
				openapi.StringParameter("query", "versionId", "产品版本编号。按工程查询时必填", false),
				openapi.StringParameter("query", "projectId", "交付工程编号", false),
			}},
			"POST /environments/{environment}/site/prechecks": {SuccessStatus: "201"},
		},
		Name: "delivery_site",
	})
}

// RegisterRoutes mounts environment-scoped Site Planning, Precheck and Live Inventory routes.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	httpx.RegisterEnvAPI(m, s.Routes, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: "/site/plan",
		Permission: perm.PermDeliveryParamRead,
		Response:   SitePlanView{}, Summary: "按产品或就绪版本获取现场部署规划、脱敏参数值与主机参数",
	}, s.handleGetSitePlan)

	siteWrite(s, m, 2<<20, httpx.RouteSpec{
		Method: http.MethodPut, Pattern: "/site/plan",
		Permission: perm.PermDeliveryParamWrite,
		Summary:    "保存现场部署规划与参数取值（按版本参数定义强校验）",
		Response:   SitePlanView{},
	}, s.handleSaveSitePlan)

	httpx.RegisterEnvAPI(m, s.Routes, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: "/site/plan/history", Response: ParamHistoryPage{},
		Permission: perm.PermDeliveryParamRead, OperationID: "listDeliveryParamHistory", Summary: "查询版本参数与规格变更历史",
	}, s.handleListHistory)

	siteWrite(s, m, 64<<10, httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/site/prechecks",
		Permission: perm.PermDeliveryProjectExecute,
		Summary:    "执行部署前预检（逐主机、脚本、参数、连通性与证书检查）",
		Response:   PrecheckRun{},
	}, s.handleRunPrecheck)

	httpx.RegisterEnvAPI(m, s.Routes, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: "/site/prechecks/latest",
		Permission: perm.PermDeliveryProjectRead,
		Summary:    "获取当前环境最近一次部署前预检结果",
		Response:   PrecheckRun{},
	}, s.handleGetLatestPrecheck)

	siteWrite(s, m, 64<<10, httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/site/prechecks/{runId}/items/{itemId}/waive",
		Permission: perm.PermDeliveryProjectExecute,
		Summary:    "豁免单项失败的部署前预检项（理由选填，记审计）",
		Response:   PrecheckRun{},
	}, s.handleWaivePrecheckItem)

	siteList(s, m, "/inventory", perm.PermDeliveryProjectRead, "查询现网台账（各服务实例当前版本、制品摘要、运行中规格与检查状态）",
		func(ctx context.Context, env string, q url.Values) ([]LiveInventoryEntry, error) {
			return s.ListLiveInventory(ctx, env, q.Get("product"), q.Get("serviceName"))
		}, "product", "serviceName")
	siteList(s, m, "/inventory/products", perm.PermDeliveryProjectRead, "列出当前环境现网台账中的产品标识",
		func(ctx context.Context, env string, _ url.Values) ([]string, error) {
			return store.Rows(ctx, s.DB, func(row *sql.Rows, product *string) error { return row.Scan(product) },
				`SELECT DISTINCT product FROM delivery_live_inventory WHERE environment_id=$1 ORDER BY product`, env)
		})
	siteList(s, m, "/inventory/running-specs", perm.PermDeliveryProjectRead, "从现网台账读取各服务运行中的副本数与资源规格",
		func(ctx context.Context, env string, q url.Values) ([]RunningSpecItem, error) {
			product := strings.TrimSpace(q.Get("product"))
			if product == "" {
				return nil, &httpx.ReleaseError{Status: http.StatusBadRequest, Message: "请选择产品后再读取运行规格"}
			}
			return s.GetRunningSpecs(ctx, env, product)
		}, "product")

	httpx.RegisterEnvAPI(m, s.Routes, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: "/site/inventory/changes", Response: InventoryEventPage{},
		Permission: perm.PermDeliveryProjectRead, Summary: "查询指定实例及共享主机的台账外变更",
	}, s.handleInventoryChanges)

	siteWrite(s, m, 64<<10, httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/site/inventory/acknowledge", Response: struct {
			Acknowledged int `json:"acknowledged"`
		}{},
		Permission: perm.PermDeliveryProjectExecute,
		Summary:    "仅确认本次已核对的实例或主机级变更",
	}, s.handleAcknowledgeExternalEvents)
}

// 写请求、接口声明共用同一个类型，操作权限和请求大小在解码前核对。
func siteWrite[T any](s *Service, m *http.ServeMux, limit int64, spec httpx.RouteSpec, handle func(http.ResponseWriter, *http.Request, httpx.Actor, T)) {
	var body T
	spec.Request = body
	spec.Idempotent = true
	httpx.RegisterEnvAPI(m, s.Routes, spec, func(w http.ResponseWriter, r *http.Request) {
		actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
		var req T
		if ok && httpx.DecodeLimit(w, r, &req, limit) {
			handle(w, r, actor, req)
		}
	})
}

func actorSubj(r *http.Request) string {
	if st := store.SubjectTypeFromContext(r.Context()); st != "" {
		return st
	}
	return "user"
}

func (s *Service) handleGetSitePlan(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	q, ok := httpx.ReadSingleQuery(w, r, "product", "versionId", "projectId")
	if !ok {
		return
	}
	view, err := s.GetSitePlan(r.Context(), r.PathValue("environment"), PlanSelection{Product: q.Get("product"), VersionID: q.Get("versionId"), ProjectID: q.Get("projectId")})
	if errors.Is(err, errPlanScope) {
		httpx.Fail(w, http.StatusBadRequest, errPlanScope.Error())
		return
	}
	if errors.Is(err, ErrPlanSnapshot) {
		httpx.Fail(w, http.StatusUnprocessableEntity, ErrPlanSnapshot.Error())
		return
	}
	if errors.Is(err, errPlanVersionMissing) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, errPlanVersionMissing.Error(), nil)
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) handleSaveSitePlan(w http.ResponseWriter, r *http.Request, actor httpx.Actor, req SavePlanRequest) {
	view, err := s.SaveSitePlan(r.Context(), r.PathValue("environment"), req, actor.ID, actor.Name, actorSubj(r))
	if err != nil {
		if errors.Is(err, errSuggestionChanged) {
			httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeConflict, errSuggestionChanged.Error(), nil)
			return
		}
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

func (s *Service) handleRunPrecheck(w http.ResponseWriter, r *http.Request, actor httpx.Actor, req RunPrecheckRequest) {
	if strings.TrimSpace(req.VersionID) == "" {
		httpx.FailField(w, "versionId", "请选择要预检的产品版本")
		return
	}
	run, err := s.RunProjectPrecheck(r.Context(), r.PathValue("environment"), strings.TrimSpace(req.VersionID), req.ProjectID, actor.ID, actor.Name, actorSubj(r))
	if err != nil {
		httpx.FailCode(w, http.StatusUnprocessableEntity, httpx.ErrCodeValidationFailed, httpx.PublicMessage(w, err, "预检未完成，请核对产品版本和环境配置"), nil)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, run)
}

func (s *Service) handleGetLatestPrecheck(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	q, ok := httpx.ReadSingleQuery(w, r, "versionId", "projectId")
	if !ok {
		return
	}
	versionID, projectID := strings.TrimSpace(q.Get("versionId")), strings.TrimSpace(q.Get("projectId"))
	if projectID != "" && versionID == "" {
		httpx.Fail(w, http.StatusBadRequest, "查询工程预检时请指定产品版本")
		return
	}
	run, err := s.GetLatestProjectPrecheck(r.Context(), r.PathValue("environment"), versionID, projectID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "还没有做部署前检查", nil)
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, run)
}

func (s *Service) handleWaivePrecheckItem(w http.ResponseWriter, r *http.Request, actor httpx.Actor, req WaivePrecheckRequest) {
	run, err := s.WaivePrecheckItem(r.Context(), r.PathValue("environment"), r.PathValue("runId"), r.PathValue("itemId"), req.Reason, actor.ID, actor.Name, actorSubj(r))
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

func siteList[T any](s *Service, m *http.ServeMux, suffix, permission, summary string, load func(context.Context, string, url.Values) ([]T, error), fields ...string) {
	httpx.RegisterEnvAPI(m, s.Routes, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: "/site" + suffix,
		Permission: permission, Summary: summary,
		Response: struct {
			Items []T `json:"items"`
			Total int `json:"total"`
		}{},
	}, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
			return
		}
		q, ok := httpx.ReadSingleQuery(w, r, fields...)
		if !ok {
			return
		}
		items, err := load(r.Context(), r.PathValue("environment"), q)
		if err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
	})
}
