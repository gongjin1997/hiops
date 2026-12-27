package notification

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/notification/channelinput"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const (
	channels     = "/system/notification-channels"
	channel      = channels + "/{id}"
	tests        = "/system/notification-tests/{testId}"
	options      = "/environments/{environment}/notification-options"
	checkBinding = "/environments/{environment}/checks/{checkId}/notification-binding"
	taskBinding  = "/environments/{environment}/schedules/{schedule}/notification-binding"
)

func init() {
	// The generic Idempotent route flag wraps a handler in a separate, optional
	// replay transaction. These writes require the key and share the mutation tx.
	idem := []map[string]any{{"name": httpx.IdempotencyKeyHeader, "in": "header", "required": true,
		"description": "同键同体复用结果，变更内容需更换幂等键", "schema": map[string]any{"type": "string", "minLength": 1, "maxLength": 128}}}
	fragment := openapi.Fragment{Name: "notification", Tags: []openapi.Tag{{Name: "notification", Description: "平台通知渠道与环境业务绑定"}},
		Operations: map[string]openapi.OperationOverride{
			"POST " + channels:          {SuccessStatus: "201", QueryParameters: idem},
			"PUT " + channel:            {QueryParameters: idem},
			"POST " + channel + "/test": {QueryParameters: idem, Description: "受理后查询测试结果。成功仅表示接收端返回成功响应。"},
			"GET " + options:            {QueryParameters: []map[string]any{{"name": "purpose", "in": "query", "required": true, "schema": map[string]any{"type": "string", "enum": []string{"alert", "task"}}}}},
			"PUT " + checkBinding:       {QueryParameters: idem, Description: "服务检查告警，事件为 triggered、recovered。初始版本为 0，两个空数组表示解绑。"},
			"PUT " + taskBinding:        {QueryParameters: idem, Description: "计划所有人或管理员设置后续执行通知，事件为 succeeded、failed。初始版本为 0，两个空数组表示解绑。"},
		}}
	openapi.RegisterFragment(fragment)
}

func (s *Service) RegisterRoutes(m *http.ServeMux, routes *httpx.RouteRegistry) {
	reg := func(spec httpx.RouteSpec, h http.HandlerFunc) {
		spec.Tag = "notification"
		httpx.RegisterAPI(m, routes, spec, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if !strings.HasPrefix(r.URL.Path, httpx.APIV1Prefix+"/") {
				http.NotFound(w, r)
				return
			}
			h(w, r)
		})
	}
	reg(httpx.RouteSpec{Method: "GET", Pattern: channels, Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform, Summary: "获取通知渠道及可用能力", OperationID: "listNotificationChannels", Response: ChannelList{}}, s.list)
	reg(httpx.RouteSpec{Method: "GET", Pattern: tests, Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform, Summary: "读取通知渠道测试结果", OperationID: "getNotificationTest", Response: TestResult{}}, s.testResult)
	reg(httpx.RouteSpec{Method: "POST", Pattern: channels, Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "创建通知渠道", OperationID: "createNotificationChannel", Request: channelinput.CreateChannelRequest{}, Response: Channel{}}, s.write(perm.PermSystemIntegrationWrite, s.save))
	reg(httpx.RouteSpec{Method: "PUT", Pattern: channel, Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "更新或停用通知渠道", OperationID: "updateNotificationChannel", Request: channelinput.UpdateChannelRequest{}, Response: Channel{}}, s.write(perm.PermSystemIntegrationWrite, s.save))
	reg(httpx.RouteSpec{Method: "POST", Pattern: channel + "/test", Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "发送固定的通知测试消息", OperationID: "sendNotificationTest", AsyncAccepted: true, Request: channelinput.TestChannelRequest{}, Response: TestAccepted{}}, s.write(perm.PermSystemIntegrationWrite, s.acceptTest))
	reg(httpx.RouteSpec{Method: "GET", Pattern: options, Scope: httpx.ScopeEnvironment, AnyOf: []string{perm.PermObserveMetricRead, perm.PermFlowWorkflowRead}, Summary: "按业务用途列出可用通知渠道", OperationID: "listNotificationOptions", Response: NotificationOptions{}}, s.listOptions)
	for _, src := range sources {
		reg(httpx.RouteSpec{Method: "GET", Pattern: src.route, Permission: src.read, Scope: httpx.ScopeEnvironment, Summary: "读取" + src.label + "通知设置", OperationID: "read" + src.operation + "NotificationBinding", Response: NotificationBinding{}}, s.getBinding(src))
		reg(httpx.RouteSpec{Method: "PUT", Pattern: src.route, Permission: src.write, Scope: httpx.ScopeEnvironment, Summary: "设置" + src.label + "通知渠道和事件", OperationID: "update" + src.operation + "NotificationBinding", Request: BindingRequest{}, Response: NotificationBinding{}}, s.write(src.write, s.putBinding(src)))
	}
}

type mutation func(http.ResponseWriter, *http.Request, *sql.Tx, string) error

func (s *Service) write(permission string, fn mutation) http.HandlerFunc {
	return httpx.AtomicIdempotency(s.DB, func(r *http.Request) string {
		a, _ := s.IAM.SessionActor(r)
		return a.ID
	}, func(w http.ResponseWriter, r *http.Request, tx *sql.Tx) {
		a, ok := s.IAM.Actor(w, r)
		if !ok {
			return
		}
		scope := perm.ScopePlatform
		if r.PathValue("environment") != "" {
			scope = perm.ScopeEnvironment
		}
		decision, err := iam.Evaluate(r.Context(), tx, iam.AuthzRequest{SubjectID: a.ID, Permission: permission, ScopeType: scope, EnvID: r.PathValue("environment")})
		if err != nil {
			respondError(w, r, err)
			return
		}
		if !decision.Allowed {
			httpx.Fail(w, 403, "无权修改通知设置")
			return
		}
		if err := fn(w, r, tx, a.ID); err != nil {
			respondError(w, r, err)
		}
	})
}

func respondError(w http.ResponseWriter, r *http.Request, err error) {
	var business *httpx.ReleaseError
	if fields, ok := httpx.AsFieldErrors(err); ok {
		httpx.FailFields(w, fields.List())
		return
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, 404, "通知渠道、测试记录或业务对象不存在")
	case errors.Is(err, channelinput.ErrRevisionConflict):
		httpx.Fail(w, 409, "配置已更新，请保留当前内容并重新读取")
	case errors.Is(err, channelinput.ErrDuplicateName):
		httpx.FailField(w, "name", "该名称已被使用，请更换名称")
	case errors.Is(err, channelinput.ErrChannelUnavailable):
		httpx.FailField(w, "channelIds", "渠道已停用、未配置或用途不匹配，请重新选择")
	case errors.As(err, &business):
		httpx.FailCode(w, business.Status, business.Code, business.Message, business.Details)
	default:
		id := audit.RequestMetaFromContext(r.Context()).RequestID
		if id == "" {
			id = store.UID()
		}
		httpx.FailCode(w, 500, httpx.ErrCodeInternal, "操作未完成，请稍后重试或把请求编号交给管理员", map[string]any{"requestId": id})
	}
}

func invalid(field, message string) error {
	var fields httpx.FieldErrors
	fields.Add(field, message)
	return fields.Err()
}
