package parameter

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/openapi"
	"hiops/internal/recordformat"
)

const redactedSecretLabel = "已设置"

// ValidateAppScope enforces K02: parameter appid must match the current environment or "ALL".
func ValidateAppScope(env, app string) (string, bool) {
	trimmed := strings.TrimSpace(app)
	if trimmed == "" {
		return "", false
	}
	if strings.EqualFold(trimmed, "ALL") {
		return "ALL", true
	}
	if trimmed == env {
		return trimmed, true
	}
	return "", false
}

// GlobalParamInput creates or updates an environment-scoped global parameter (G04/K02).
type GlobalParamInput struct {
	AppID       string `json:"appid,omitempty" label:"适用范围" maxLength:"64"`
	Key         string `json:"key" label:"参数名" required:"true" minLength:"1" maxLength:"64"`
	Value       string `json:"value" label:"参数值" maxLength:"8192"`
	Description string `json:"description,omitempty" label:"说明" maxLength:"255"`
	Sensitive   *bool  `json:"sensitive,omitempty" label:"是否敏感"`
}

// GlobalParamImportRequest batch-imports environment parameters (G04).
type GlobalParamImportRequest struct {
	Items []GlobalParamInput `json:"items" label:"环境参数列表" required:"true"`
}

// ServiceParamInput creates or updates a service-scoped parameter (G04/K02).
type ServiceParamInput struct {
	GlobalParamInput
	Mapping string `json:"mapping" label:"所属服务或资源栈" required:"true" minLength:"1" maxLength:"64"`
}

// ServiceParamImportRequest batch-imports service parameters (G04).
type ServiceParamImportRequest struct {
	Items []ServiceParamInput `json:"items" label:"服务参数列表" required:"true"`
}

// DeliveryParamView omits mapping for environment parameters.
type DeliveryParamView struct {
	ID          string    `json:"id" label:"参数编号"`
	AppID       string    `json:"appid" label:"适用范围"`
	Mapping     string    `json:"mapping,omitempty" label:"所属服务或资源栈"`
	Key         string    `json:"key" label:"参数名"`
	Value       string    `json:"value,omitempty" label:"参数值"`
	Sensitive   bool      `json:"sensitive" label:"是否敏感"`
	HasValue    bool      `json:"hasValue" label:"是否已设置"`
	Description string    `json:"description,omitempty" label:"说明"`
	UpdatedBy   string    `json:"updatedBy,omitempty" label:"更新人"`
	UpdatedAt   time.Time `json:"updatedAt" label:"更新时间"`
}

type DeliveryParamPage struct {
	Items     []DeliveryParamView `json:"items" required:"true"`
	Total     int                 `json:"total"`
	Truncated bool                `json:"truncated"`
}

func (it DeliveryParamView) redacted() DeliveryParamView {
	it.HasValue = it.Value != ""
	it.Sensitive = it.Sensitive || recordformat.Protected(it.Value)
	if it.Sensitive {
		it.Value = ""
	}
	return it
}

// RevealParamRequest requests audited plaintext reveal of a sensitive parameter (G04).
type RevealParamRequest struct {
	Reason string `json:"reason,omitempty" label:"查看原因" maxLength:"255"`
}

// RevealParamResponse returns the decrypted secret value to someone who manages the environment.
type RevealParamResponse struct {
	ID    string `json:"id" label:"参数编号"`
	Key   string `json:"key" label:"参数名"`
	Value string `json:"value" label:"参数明文"`
}

// ParamHistoryItem represents one immutable change event in delivery_param_history (G04).
type ParamHistoryItem struct {
	ID          string    `json:"id" label:"历史记录编号"`
	EnvID       string    `json:"envId" label:"环境编号"`
	Category    string    `json:"category" label:"参数类别"`
	Scope       string    `json:"scope" label:"适用范围"`
	ServiceName string    `json:"serviceName,omitempty" label:"服务名称"`
	ParamKey    string    `json:"paramKey" label:"参数名"`
	Action      string    `json:"action" label:"变更动作"`
	OldValue    string    `json:"oldValue,omitempty" label:"变更前"`
	NewValue    string    `json:"newValue,omitempty" label:"变更后"`
	Sensitive   bool      `json:"sensitive" label:"是否敏感"`
	Description string    `json:"description,omitempty" label:"说明"`
	ActorID     string    `json:"actorId,omitempty" label:"操作人编号"`
	ActorName   string    `json:"actorName,omitempty" label:"操作人"`
	CreatedAt   time.Time `json:"createdAt" label:"变更时间"`
}

type ParamHistoryPage struct {
	Items      []ParamHistoryItem `json:"items" required:"true"`
	NextCursor string             `json:"nextCursor,omitempty" label:"下一页游标"`
}

// API serves canonical /api/v1/environments/{environment}/delivery/params/* routes (P5-24 G04 & K02).
type API struct {
	ControlDB     *sql.DB
	CredentialKey string
	Routes        *httpx.RouteRegistry

	EnvDB       func(ctx context.Context, project string) (*sql.DB, error)
	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
}

// RegisterRoutes mounts all G04 delivery parameter & history /api/v1 routes.
func (a API) RegisterRoutes(m *http.ServeMux) {
	if a.Routes == nil {
		return
	}
	reg := func(spec httpx.RouteSpec, h http.HandlerFunc) {
		spec.Scope, spec.Tag = httpx.ScopeEnvironment, "delivery"
		httpx.RegisterAPI(m, a.Routes, spec, h)
	}

	register := func(kind, path, name, label string, input, batch any) {
		base := "/environments/{environment}/delivery/params/" + path
		resource := "Delivery" + name + "Param"
		write := a.parameterWrite(kind, false)
		item := a.parameterByID(kind, label)
		reg(httpx.RouteSpec{
			Method: http.MethodGet, Pattern: base, Response: DeliveryParamPage{},
			Permission: perm.PermDeliveryParamRead, OperationID: "list" + resource + "s", Summary: "查询工程" + label + "列表",
		}, a.parameterList(kind))
		reg(httpx.RouteSpec{
			Method: http.MethodPost, Pattern: base, Request: input, Response: DeliveryParamView{}, Idempotent: true,
			Permission: perm.PermDeliveryParamWrite, OperationID: "create" + resource, Summary: "新增工程" + label,
		}, write)
		reg(httpx.RouteSpec{
			Method: http.MethodPut, Pattern: base + "/{id}", Request: input, Response: DeliveryParamView{},
			Permission: perm.PermDeliveryParamWrite, OperationID: "update" + resource, Summary: "修改工程" + label,
		}, write)
		reg(httpx.RouteSpec{
			Method: http.MethodDelete, Pattern: base + "/{id}", Response: struct {
				Deleted bool   `json:"deleted"`
				ID      string `json:"id"`
			}{},
			Permission: perm.PermDeliveryParamWrite, OperationID: "delete" + resource, Summary: "删除工程" + label,
		}, item)
		reg(httpx.RouteSpec{
			Method: http.MethodPost, Pattern: base + "/import", Request: batch, Response: struct {
				Imported int `json:"imported"`
			}{}, Idempotent: true,
			Permission: perm.PermDeliveryParamWrite, OperationID: "import" + resource + "s", Summary: "批量导入工程" + label,
		}, a.parameterWrite(kind, true))
		reg(httpx.RouteSpec{
			Method: http.MethodPost, Pattern: base + "/{id}/reveal", Request: RevealParamRequest{}, RequestOptional: true, Response: RevealParamResponse{},
			Permission: perm.PermDeliveryParamReveal, OperationID: "reveal" + resource, Summary: "查看加密" + label + "明文并记录审计",
		}, item)
	}
	register(scopeGlobal, "global", "Global", "环境参数", GlobalParamInput{}, GlobalParamImportRequest{})
	register(scopeService, "services", "Service", "服务参数", ServiceParamInput{}, ServiceParamImportRequest{})

	// Unified parameter history
	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: "/environments/{environment}/delivery/params/history", Response: ParamHistoryPage{},
		Permission: perm.PermDeliveryParamRead, OperationID: "listDeliveryParamHistory", Summary: "查询工程参数变更历史",
	}, a.handleListHistory)
}

func (a API) openEnv(w http.ResponseWriter, r *http.Request, project string) (*sql.DB, bool) {
	db, err := a.EnvDB(r.Context(), project)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "环境不存在或不可访问")
		return nil, false
	}
	return db, true
}

// Fetch one extra row so the UI can report a truncated list.
const paramListMax = 5000

var paramListFetch = strconv.Itoa(paramListMax + 1)

func (a API) sealValue(owner, plain string) (string, error) {
	if strings.TrimSpace(a.CredentialKey) == "" {
		return "", httpx.Rejection("加密参数需要本地凭据密钥")
	}
	raw, err := keyring.SealCredential(a.CredentialKey, owner, plain)
	if err != nil {
		return "", err
	}
	return recordformat.ParameterPrefix + base64.RawStdEncoding.EncodeToString(raw), nil
}

func (a API) openValue(owner, stored string, sensitive bool) (string, error) {
	if !sensitive {
		return stored, nil
	}
	payload, ok := strings.CutPrefix(stored, recordformat.ParameterPrefix)
	if !ok {
		return "", httpx.Rejection("参数密文格式无效")
	}
	raw, err := base64.RawStdEncoding.DecodeString(payload)
	if err != nil {
		return "", httpx.Rejection("参数密文格式无效")
	}
	plain, err := keyring.OpenCredential(a.CredentialKey, owner, raw)
	if err != nil {
		return "", httpx.Rejection("无法读取加密参数")
	}
	return plain, nil
}

func (a API) parameterList(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
			return
		}
		project := r.PathValue("environment")
		db, ok := a.openEnv(w, r, project)
		if !ok {
			return
		}

		query := r.URL.Query()
		owner := "appid"
		if kind == scopeService {
			owner = "mapping"
		}
		args := []any{project, kind}
		where := " WHERE appid IN ($1,'ALL') AND parameter_type=$2"
		if filter := strings.TrimSpace(query.Get(owner)); filter != "" {
			if kind == scopeGlobal && strings.EqualFold(filter, "ALL") {
				filter = "ALL"
			}
			where += " AND " + owner + "=$3"
			args = append(args, filter)
		}
		if q := strings.TrimSpace(query.Get("q")); q != "" {
			args = append(args, "%"+q+"%")
			match := fmt.Sprintf(" ILIKE $%d", len(args))
			where += " AND (key_name" + match + " OR description" + match
			if kind == scopeService {
				where += " OR mapping" + match
			}
			where += ")"
		}
		rows, err := db.QueryContext(r.Context(), `SELECT id,appid,mapping,key_name,key_value,sensitive,description,updated_by,updated_at
 FROM delivery_parameters`+where+" ORDER BY "+owner+", key_name, id LIMIT "+paramListFetch, args...)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer rows.Close()
		items := make([]DeliveryParamView, 0)
		for rows.Next() {
			var it DeliveryParamView
			if err := rows.Scan(&it.ID, &it.AppID, &it.Mapping, &it.Key, &it.Value, &it.Sensitive, &it.Description, &it.UpdatedBy, &it.UpdatedAt); err != nil {
				httpx.InternalError(w, err)
				return
			}
			items = append(items, it.redacted())
		}
		if err := rows.Err(); err != nil {
			httpx.InternalError(w, err)
			return
		}
		truncated := len(items) > paramListMax
		if truncated {
			items = items[:paramListMax]
		}
		httpx.WriteJSON(w, http.StatusOK, DeliveryParamPage{Items: items, Total: len(items), Truncated: truncated})
	}
}

// parameterByID handles only the registered delete and reveal endpoints.
func (a API) parameterByID(kind, label string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reveal := r.Method != http.MethodDelete
		role := "operator"
		if reveal {
			role = "admin"
		}
		actor, ok := a.ProjectAuth(w, r, role)
		if !ok {
			return
		}
		var req RevealParamRequest
		if reveal && r.Body != nil && r.ContentLength != 0 && !httpx.DecodeLimit(w, r, &req, 64<<10) {
			return
		}
		project := r.PathValue("environment")
		id := strings.TrimSpace(r.PathValue("id"))
		db, ok := a.openEnv(w, r, project)
		if !ok {
			return
		}

		const columns = `appid,mapping,key_name,key_value,sensitive`
		const from = ` FROM delivery_parameters WHERE id=$1 AND parameter_type=$2 AND appid IN ($3,'ALL')`
		stmt := "DELETE" + from + " RETURNING " + columns
		if reveal {
			stmt = "SELECT " + columns + from
		}
		var p ServiceParamInput
		var sensitive bool
		err := db.QueryRowContext(r.Context(), stmt, id, kind, project).Scan(&p.AppID, &p.Mapping, &p.Key, &p.Value, &sensitive)
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, label+"不存在")
			return
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		sensitive = sensitive || recordformat.Protected(p.Value)
		if reveal {
			plain, err := a.openValue(SecretOwner(kind, p.AppID, p.Mapping, p.Key), p.Value, sensitive)
			if err != nil {
				httpx.Fail(w, http.StatusUnprocessableEntity, httpx.PublicMessage(w, err, "无法读取"+label+"明文"))
				return
			}
			a.recordEvent(r.Context(), project, actor, "delivery.param.reveal", parameterOwner(p.AppID, p.Mapping, p.Key), map[string]any{"category": kind, "id": id, "reason": strings.TrimSpace(req.Reason)})
			httpx.WriteJSON(w, http.StatusOK, RevealParamResponse{ID: id, Key: p.Key, Value: plain})
			return
		}
		a.recordEvent(r.Context(), project, actor, "delivery.param."+kind+".delete", parameterOwner(p.AppID, p.Mapping, p.Key), map[string]any{"id": id}, ParamHistoryItem{
			Category: kind, Scope: p.AppID, ServiceName: p.Mapping, ParamKey: p.Key,
			Action: "delete", OldValue: p.Value, Sensitive: sensitive,
		})
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	}
}

func (a API) handleListHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("environment")
	pg, ok := httpx.ReadCursorParams(w, r, 50, 200)
	if !ok {
		return
	}
	filters := r.URL.Query()
	category, key, svc := strings.TrimSpace(filters.Get("category")), strings.TrimSpace(filters.Get("key")), strings.TrimSpace(filters.Get("serviceName"))
	type histCursor struct {
		At    time.Time `json:"at"`
		ID    string    `json:"id"`
		Scope [5]string `json:"scope"`
	}
	scope := [5]string{project, category, key, svc, pg.Query}
	where := "WHERE environment_id=$1"
	args := []any{project}
	if category != "" {
		args = append(args, category)
		where += fmt.Sprintf(" AND category=$%d", len(args))
	}
	if key != "" {
		args = append(args, key)
		where += fmt.Sprintf(" AND param_key=$%d", len(args))
	}
	if svc != "" {
		args = append(args, svc)
		where += fmt.Sprintf(" AND service_name=$%d", len(args))
	}
	if pg.Query != "" {
		args = append(args, "%"+pg.Query+"%")
		where += fmt.Sprintf(" AND (param_key ILIKE $%[1]d OR service_name ILIKE $%[1]d OR actor_name ILIKE $%[1]d)", len(args))
	}
	if pg.Before != "" {
		var cur histCursor
		if len(pg.Before) > 32768 || httpx.DecodeCursor(pg.Before, &cur) != nil || cur.At.IsZero() || cur.ID == "" || strings.ContainsRune(cur.ID, 0) || cur.Scope != scope || httpx.EncodeCursor(cur) != pg.Before {
			httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "参数历史翻页游标无效，请重新查询", map[string]any{"field": "before"})
			return
		}
		args = append(args, cur.At, cur.ID)
		where += fmt.Sprintf(" AND (created_at, id) < ($%d, $%d)", len(args)-1, len(args))
	}
	args = append(args, pg.Limit+1)
	rows, err := a.ControlDB.QueryContext(r.Context(), `SELECT id, environment_id, category, scope, service_name, param_key, action,
 old_value, new_value, sensitive, description, actor_id, actor_name, created_at
 FROM delivery_param_history `+where+` ORDER BY created_at DESC, id DESC LIMIT $`+fmt.Sprintf("%d", len(args)), args...)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := make([]ParamHistoryItem, 0)
	for rows.Next() {
		var it ParamHistoryItem
		if err := rows.Scan(&it.ID, &it.EnvID, &it.Category, &it.Scope, &it.ServiceName, &it.ParamKey, &it.Action,
			&it.OldValue, &it.NewValue, &it.Sensitive, &it.Description, &it.ActorID, &it.ActorName, &it.CreatedAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		it.redact()
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	next := ""
	if len(items) > pg.Limit {
		items = items[:pg.Limit]
		last := items[len(items)-1]
		next = httpx.EncodeCursor(histCursor{At: last.CreatedAt, ID: last.ID, Scope: scope})
	}
	httpx.WriteJSON(w, http.StatusOK, ParamHistoryPage{Items: items, NextCursor: next})
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "delivery_parameter_status", Operations: map[string]openapi.OperationOverride{
		"POST /environments/{environment}/delivery/params/global":   {SuccessStatus: "201"},
		"POST /environments/{environment}/delivery/params/services": {SuccessStatus: "201"},
	}})
}
