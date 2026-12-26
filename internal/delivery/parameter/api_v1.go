package parameter

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"hiops/internal/openapi"
	"hiops/internal/recordformat"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/audit"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	hiopsstore "hiops/internal/store"
)

const redactedSecretLabel = "已设置"

var (
	specCPUPattern    = regexp.MustCompile(`^([1-9][0-9]*m|[1-9][0-9]*(\.[0-9]+)?|0\.[0-9]*[1-9][0-9]*)$`)
	specMemoryPattern = regexp.MustCompile(`^([1-9][0-9]*(\.[0-9]+)?|0\.[0-9]*[1-9][0-9]*)(Mi|Gi)$`)
)

// ValidateAppScope enforces K02: parameter appid must match the current environment (or its active app alias) or "ALL".
func ValidateAppScope(env, headerApp, app string) (string, bool) {
	trimmed := strings.TrimSpace(app)
	if trimmed == "" {
		return "", false
	}
	if strings.EqualFold(trimmed, "ALL") {
		return "ALL", true
	}
	env = strings.TrimSpace(env)
	headerApp = strings.TrimSpace(headerApp)
	if env == "" && headerApp == "" {
		return trimmed, true
	}
	if (env != "" && trimmed == env) || (headerApp != "" && trimmed == headerApp) {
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
	Sensitive   bool   `json:"sensitive,omitempty" label:"是否敏感"`
}

// GlobalParamImportRequest batch-imports environment parameters (G04).
type GlobalParamImportRequest struct {
	Items []GlobalParamInput `json:"items" label:"环境参数列表" required:"true"`
}

// GlobalParamView is one environment parameter returned by /delivery/params/global.
type GlobalParamView struct {
	ID          string    `json:"id" label:"参数编号"`
	AppID       string    `json:"appid" label:"适用范围"`
	Key         string    `json:"key" label:"参数名"`
	Value       string    `json:"value,omitempty" label:"参数值"`
	Sensitive   bool      `json:"sensitive" label:"是否敏感"`
	HasValue    bool      `json:"hasValue" label:"是否已设置"`
	Description string    `json:"description,omitempty" label:"说明"`
	UpdatedBy   string    `json:"updatedBy,omitempty" label:"更新人"`
	UpdatedAt   time.Time `json:"updatedAt" label:"更新时间"`
}

// ServiceParamInput creates or updates a service-scoped parameter (G04/K02).
type ServiceParamInput struct {
	AppID       string `json:"appid,omitempty" label:"适用范围" maxLength:"64"`
	Mapping     string `json:"mapping" label:"所属服务或资源栈" required:"true" minLength:"1" maxLength:"64"`
	Key         string `json:"key" label:"参数名" required:"true" minLength:"1" maxLength:"64"`
	Value       string `json:"value" label:"参数值" maxLength:"8192"`
	Description string `json:"description,omitempty" label:"说明" maxLength:"255"`
	Sensitive   bool   `json:"sensitive,omitempty" label:"是否敏感"`
}

// ServiceParamImportRequest batch-imports service parameters (G04).
type ServiceParamImportRequest struct {
	Items []ServiceParamInput `json:"items" label:"服务参数列表" required:"true"`
}

// ServiceParamView is one service parameter returned by /delivery/params/services.
type ServiceParamView struct {
	ID          string    `json:"id" label:"参数编号"`
	AppID       string    `json:"appid" label:"适用范围"`
	Mapping     string    `json:"mapping" label:"所属服务或资源栈"`
	Key         string    `json:"key" label:"参数名"`
	Value       string    `json:"value,omitempty" label:"参数值"`
	Sensitive   bool      `json:"sensitive" label:"是否敏感"`
	HasValue    bool      `json:"hasValue" label:"是否已设置"`
	Description string    `json:"description,omitempty" label:"说明"`
	UpdatedBy   string    `json:"updatedBy,omitempty" label:"更新人"`
	UpdatedAt   time.Time `json:"updatedAt" label:"更新时间"`
}

// SpecParamInput creates or updates a service specification parameter (G04/K02).
type SpecParamInput struct {
	ServiceName   string `json:"serviceName" label:"服务名称" required:"true" minLength:"1" maxLength:"64"`
	AppID         string `json:"appId,omitempty" label:"适用范围" maxLength:"64"`
	TemplateMatch string `json:"templateMatch" label:"模板匹配" required:"true" minLength:"1" maxLength:"64"`
	ParameterName string `json:"parameterName" label:"规格参数名" required:"true" minLength:"1" maxLength:"64"`
	CPUApply      string `json:"cpuApply" label:"CPU 申请" required:"true" maxLength:"64"`
	CPULimit      string `json:"cpuLimit" label:"CPU 限制" required:"true" maxLength:"64"`
	MemoryApply   string `json:"memoryApply" label:"内存申请" required:"true" maxLength:"64"`
	MemoryLimit   string `json:"memoryLimit" label:"内存限制" required:"true" maxLength:"64"`
	NodeApply     int64  `json:"nodeApply" label:"实例数" required:"true" minimum:"1"`
	Description   string `json:"description,omitempty" label:"说明" maxLength:"255"`
}

// SpecParamView is one service specification record returned by /delivery/params/specs.
type SpecParamView struct {
	ID            string    `json:"id" label:"规格编号"`
	ServiceName   string    `json:"serviceName" label:"服务名称"`
	AppID         string    `json:"appId" label:"适用范围"`
	TemplateMatch string    `json:"templateMatch" label:"模板匹配"`
	ParameterName string    `json:"parameterName" label:"规格参数名"`
	CPUApply      string    `json:"cpuApply" label:"CPU 申请"`
	CPULimit      string    `json:"cpuLimit" label:"CPU 限制"`
	MemoryApply   string    `json:"memoryApply" label:"内存申请"`
	MemoryLimit   string    `json:"memoryLimit" label:"内存限制"`
	NodeApply     int64     `json:"nodeApply" label:"实例数"`
	Description   string    `json:"description,omitempty" label:"说明"`
	UpdatedBy     string    `json:"updatedBy,omitempty" label:"更新人"`
	UpdatedAt     time.Time `json:"updatedAt" label:"更新时间"`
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

// API serves canonical /api/v1/environments/{project}/delivery/params/* routes (P5-24 G04 & K02).
type API struct {
	ControlDB     *sql.DB
	CredentialKey string
	Routes        *httpx.RouteRegistry

	EnvDB       func(ctx context.Context, project string) (*sql.DB, func(), error)
	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
}

// RegisterRoutes mounts all G04 delivery parameter & history /api/v1 routes.
func (a API) RegisterRoutes(m *http.ServeMux) {
	if a.Routes == nil {
		return
	}
	reg := func(spec httpx.RouteSpec, h http.HandlerFunc) {
		httpx.RegisterAPI(m, a.Routes, spec, h)
	}

	// Environment (global) parameters
	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: "/environments/{project}/delivery/params/global", Response: struct {
			Items     []GlobalParamView `json:"items"`
			Total     int               `json:"total"`
			Truncated bool              `json:"truncated"`
		}{},
		Permission: perm.PermDeliveryParamRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "listDeliveryGlobalParams", Summary: "查询工程环境参数列表",
	}, a.handleListGlobal)
	reg(httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/environments/{project}/delivery/params/global",
		Permission: perm.PermDeliveryParamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "delivery", OperationID: "createDeliveryGlobalParam", Summary: "新增或更新工程环境参数",
		Request: GlobalParamInput{}, Response: GlobalParamView{},
	}, a.handleCreateGlobal)
	reg(httpx.RouteSpec{
		Method: http.MethodPut, Pattern: "/environments/{project}/delivery/params/global/{id}",
		Permission: perm.PermDeliveryParamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "updateDeliveryGlobalParam", Summary: "修改工程环境参数",
		Request: GlobalParamInput{}, Response: GlobalParamView{},
	}, a.handleUpdateGlobal)
	reg(httpx.RouteSpec{
		Method: http.MethodDelete, Pattern: "/environments/{project}/delivery/params/global/{id}", Response: struct {
			Deleted bool   `json:"deleted"`
			Id      string `json:"id"`
		}{},
		Permission: perm.PermDeliveryParamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "deleteDeliveryGlobalParam", Summary: "删除工程环境参数",
	}, a.handleDeleteGlobal)
	reg(httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/environments/{project}/delivery/params/global/import", Response: struct {
			Imported int `json:"imported"`
		}{},
		Permission: perm.PermDeliveryParamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "delivery", OperationID: "importDeliveryGlobalParams", Summary: "批量导入工程环境参数",
		Request: GlobalParamImportRequest{},
	}, a.handleImportGlobal)
	reg(httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/environments/{project}/delivery/params/global/{id}/reveal",
		Permission: perm.PermDeliveryParamReveal, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "revealDeliveryGlobalParam", Summary: "查看加密环境参数明文并记录审计",
		Request: RevealParamRequest{}, Response: RevealParamResponse{},
	}, a.handleRevealGlobal)

	// Service parameters
	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: "/environments/{project}/delivery/params/services", Response: struct {
			Items     []ServiceParamView `json:"items"`
			Total     int                `json:"total"`
			Truncated bool               `json:"truncated"`
		}{},
		Permission: perm.PermDeliveryParamRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "listDeliveryServiceParams", Summary: "查询工程服务参数列表",
	}, a.handleListService)
	reg(httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/environments/{project}/delivery/params/services",
		Permission: perm.PermDeliveryParamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "delivery", OperationID: "createDeliveryServiceParam", Summary: "新增工程服务参数",
		Request: ServiceParamInput{}, Response: ServiceParamView{},
	}, a.handleCreateService)
	reg(httpx.RouteSpec{
		Method: http.MethodPut, Pattern: "/environments/{project}/delivery/params/services/{id}",
		Permission: perm.PermDeliveryParamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "updateDeliveryServiceParam", Summary: "修改工程服务参数",
		Request: ServiceParamInput{}, Response: ServiceParamView{},
	}, a.handleUpdateService)
	reg(httpx.RouteSpec{
		Method: http.MethodDelete, Pattern: "/environments/{project}/delivery/params/services/{id}", Response: struct {
			Deleted bool   `json:"deleted"`
			Id      string `json:"id"`
		}{},
		Permission: perm.PermDeliveryParamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "deleteDeliveryServiceParam", Summary: "删除工程服务参数",
	}, a.handleDeleteService)
	reg(httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/environments/{project}/delivery/params/services/import", Response: struct {
			Imported int `json:"imported"`
		}{},
		Permission: perm.PermDeliveryParamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "delivery", OperationID: "importDeliveryServiceParams", Summary: "批量导入工程服务参数",
		Request: ServiceParamImportRequest{},
	}, a.handleImportService)
	reg(httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/environments/{project}/delivery/params/services/{id}/reveal",
		Permission: perm.PermDeliveryParamReveal, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "revealDeliveryServiceParam", Summary: "查看加密服务参数明文并记录审计",
		Request: RevealParamRequest{}, Response: RevealParamResponse{},
	}, a.handleRevealService)

	// Specification parameters
	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: "/environments/{project}/delivery/params/specs", Response: struct {
			Items     []SpecParamView `json:"items"`
			Total     int             `json:"total"`
			Truncated bool            `json:"truncated"`
		}{},
		Permission: perm.PermDeliveryParamRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "listDeliverySpecParams", Summary: "查询工程规格参数列表",
	}, a.handleListSpecs)
	reg(httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/environments/{project}/delivery/params/specs",
		Permission: perm.PermDeliveryParamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "delivery", OperationID: "createDeliverySpecParam", Summary: "新增工程规格参数",
		Request: SpecParamInput{}, Response: SpecParamView{},
	}, a.handleCreateSpec)
	reg(httpx.RouteSpec{
		Method: http.MethodPut, Pattern: "/environments/{project}/delivery/params/specs/{id}",
		Permission: perm.PermDeliveryParamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "updateDeliverySpecParam", Summary: "修改工程规格参数",
		Request: SpecParamInput{}, Response: SpecParamView{},
	}, a.handleUpdateSpec)
	reg(httpx.RouteSpec{
		Method: http.MethodDelete, Pattern: "/environments/{project}/delivery/params/specs/{id}", Response: struct {
			Deleted bool   `json:"deleted"`
			Id      string `json:"id"`
		}{},
		Permission: perm.PermDeliveryParamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "deleteDeliverySpecParam", Summary: "删除工程规格参数",
	}, a.handleDeleteSpec)

	// Unified parameter history
	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: "/environments/{project}/delivery/params/history", Response: struct {
			Items []ParamHistoryItem `json:"items"`
			Next  string             `json:"next"`
			Total int                `json:"total"`
		}{},
		Permission: perm.PermDeliveryParamRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "delivery", OperationID: "listDeliveryParamHistory", Summary: "查询工程参数变更历史",
	}, a.handleListHistory)
}

func (a API) openEnv(w http.ResponseWriter, r *http.Request, project string) (*sql.DB, func(), bool) {
	if a.EnvDB == nil {
		return a.ControlDB, func() {}, true
	}
	db, cleanup, err := a.EnvDB(r.Context(), project)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "环境不存在或不可访问")
		return nil, nil, false
	}
	return db, cleanup, true
}

// D-02: the parameter pages read the whole list and page it in the browser,
// so the old 500-row cap silently hid rows. The cap is now well above any real
// environment, and a list that still hits it says so.
const paramListMax = 5000

var paramListFetch = strconv.Itoa(paramListMax + 1)

func capParamList[T any](items []T) ([]T, bool) {
	if len(items) > paramListMax {
		return items[:paramListMax], true
	}
	return items, false
}

func (a API) recordHistory(ctx context.Context, item ParamHistoryItem) {
	if a.ControlDB == nil {
		return
	}
	if item.ID == "" {
		item.ID = hiopsstore.UID()
	}
	if item.Sensitive {
		if item.OldValue != "" {
			item.OldValue = redactedSecretLabel
		}
		if item.NewValue != "" {
			item.NewValue = redactedSecretLabel
		}
	}
	// D-02: the change itself has committed by now; a lost history row is
	// logged instead of silently dropped (values never reach the log).
	if _, err := a.ControlDB.ExecContext(ctx, `INSERT INTO delivery_param_history(
 id, env_id, category, scope, service_name, param_key, action, old_value, new_value, sensitive, description, actor_id, actor_name, created_at
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,now())`,
		item.ID, item.EnvID, item.Category, item.Scope, item.ServiceName, item.ParamKey,
		item.Action, item.OldValue, item.NewValue, item.Sensitive, item.Description, item.ActorID, item.ActorName); err != nil {
		log.Printf("delivery param history not recorded: env=%s category=%s key=%s (type=%T)", item.EnvID, item.Category, item.ParamKey, err)
	}
}

func (a API) recordAudit(ctx context.Context, project string, actor httpx.Actor, action, resourceID string, detail map[string]any) {
	if a.ControlDB == nil {
		return
	}
	actorName := strings.TrimSpace(actor.Name)
	if actorName == "" {
		actorName = actor.Username
	}
	_ = audit.RecordEnv(ctx, a.ControlDB, audit.Event{
		ProjectID:    project,
		ActorType:    actor.SubjectType,
		ActorID:      actor.ID,
		ActorName:    actorName,
		Action:       action,
		ResourceType: "delivery.param",
		ResourceID:   resourceID,
		Outcome:      "success",
		Detail:       detail,
	})
}

func actorDisplayName(actor httpx.Actor) string {
	if s := strings.TrimSpace(actor.Name); s != "" {
		return s
	}
	if s := strings.TrimSpace(actor.Username); s != "" {
		return s
	}
	return actor.ID
}

func (a API) sealValue(owner, plain string) (string, error) {
	if strings.TrimSpace(a.CredentialKey) == "" {
		return "", httpx.Rejection("加密参数需要本地凭据密钥")
	}
	raw, err := keyring.SealCredential(a.CredentialKey, owner, plain)
	if err != nil {
		return "", err
	}
	return wire.ProtectedGlobalPrefix + base64.RawStdEncoding.EncodeToString(raw), nil
}

func (a API) openValue(owner, stored, encryptTag string) (string, error) {
	clear, problem := wire.VisibleParameterValue(stored, encryptTag, owner, a.CredentialKey, true)
	if problem != "" {
		return "", httpx.Rejection(problem)
	}
	return clear, nil
}

func isSensitiveStored(stored, encryptTag string) bool {
	return encryptTag == "1" || encryptTag == "true" || recordformat.Protected(stored)
}

func (a API) handleListGlobal(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	appidFilter := strings.TrimSpace(r.URL.Query().Get("appid"))
	where := "WHERE parameter_type='global' AND version_tag='last' AND appid IN ($1, 'ALL')"
	args := []any{project}
	if appidFilter != "" {
		if strings.EqualFold(appidFilter, "ALL") {
			appidFilter = "ALL"
		}
		args = append(args, appidFilter)
		where += fmt.Sprintf(" AND appid=$%d", len(args))
	}
	if q != "" {
		args = append(args, "%"+q+"%")
		where += fmt.Sprintf(" AND (key_name ILIKE $%d OR description ILIKE $%d)", len(args), len(args))
	}
	rows, err := db.QueryContext(r.Context(), `SELECT id, coalesce(appid,''), key_name, coalesce(key_value,''), coalesce(encrypt_tag,''),
 coalesce(description,''), coalesce(last_updated_by,''), coalesce(last_updated_time, created_time, now())
 FROM delivery_parameter_versions `+where+` ORDER BY appid, key_name, id LIMIT `+paramListFetch, args...)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := make([]GlobalParamView, 0)
	for rows.Next() {
		var it GlobalParamView
		var rawVal, encTag string
		if err := rows.Scan(&it.ID, &it.AppID, &it.Key, &rawVal, &encTag, &it.Description, &it.UpdatedBy, &it.UpdatedAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		it.Sensitive = isSensitiveStored(rawVal, encTag)
		it.HasValue = rawVal != ""
		if !it.Sensitive {
			it.Value = rawVal
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	items, truncated := capParamList(items)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items), "truncated": truncated})
}

func validateGlobalInput(project string, in *GlobalParamInput) *httpx.FieldErrors {
	var fe httpx.FieldErrors
	in.Key = strings.TrimSpace(in.Key)
	in.Description = strings.TrimSpace(in.Description)
	if strings.TrimSpace(in.AppID) == "" {
		in.AppID = project
	}
	normApp, ok := ValidateAppScope(project, "", in.AppID)
	if !ok {
		fe.Add("appid", "应用不属于本环境")
	} else {
		in.AppID = normApp
	}
	if in.Key == "" {
		fe.Add("key", "参数名不能为空")
	} else if !wire.RuleVariable.MatchString(in.Key) {
		fe.Add("key", "参数名须为 1 到 64 位英文、数字、点、下划线或短横线")
	}
	if utf8.RuneCountInString(in.Description) > 255 {
		fe.Add("description", "说明长度不能超过 255 个字符")
	}
	return &fe
}

func (a API) upsertGlobalTx(ctx context.Context, tx *sql.Tx, project string, actor httpx.Actor, targetID string, in GlobalParamInput) (GlobalParamView, string, string, error) {
	if err := preparation.Lock(ctx, tx, "parameters"); err != nil {
		return GlobalParamView{}, "", "", err
	}
	var existingID, priorVal, priorTag string
	var err error
	if targetID != "" {
		err = tx.QueryRowContext(ctx, `SELECT id, coalesce(key_value,''), coalesce(encrypt_tag,'')
 FROM delivery_parameter_versions WHERE id=$1 AND parameter_type='global' AND version_tag='last'`, targetID).Scan(&existingID, &priorVal, &priorTag)
		if errors.Is(err, sql.ErrNoRows) {
			return GlobalParamView{}, "", "", sql.ErrNoRows
		}
		if err != nil {
			return GlobalParamView{}, "", "", err
		}
	} else {
		err = tx.QueryRowContext(ctx, `SELECT id, coalesce(key_value,''), coalesce(encrypt_tag,'')
 FROM delivery_parameter_versions WHERE parameter_type='global' AND version_tag='last' AND appid=$1 AND key_name=$2
 ORDER BY last_updated_time DESC NULLS LAST, id LIMIT 1`, in.AppID, in.Key).Scan(&existingID, &priorVal, &priorTag)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return GlobalParamView{}, "", "", err
		}
	}
	exists := existingID != ""
	wasSens := isSensitiveStored(priorVal, priorTag)
	storedVal := in.Value
	if in.Sensitive {
		if storedVal == "" && exists && wasSens {
			storedVal = priorVal
		} else if storedVal != "" {
			sealed, err := a.sealValue(in.AppID+"/"+in.Key, storedVal)
			if err != nil {
				return GlobalParamView{}, "", "", err
			}
			storedVal = sealed
		}
	}
	id := existingID
	if !exists {
		id, err = wire.NewID()
		if err != nil {
			return GlobalParamView{}, "", "", err
		}
	}
	params := wire.Object{"appid": in.AppID, "keyName": in.Key, "keyValue": storedVal, "description": in.Description}
	if err := putParameter(ctx, tx, "global", id, params, actor.ID, exists, false); err != nil {
		return GlobalParamView{}, "", "", err
	}
	tag := "0"
	if in.Sensitive {
		tag = "1"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_parameter_versions SET encrypt_tag=$2 WHERE id=$1`, id, tag); err != nil {
		return GlobalParamView{}, "", "", err
	}
	action := "create"
	if exists {
		action = "update"
	}
	oldHist := priorVal
	if wasSens && priorVal != "" {
		oldHist = redactedSecretLabel
	}
	view := GlobalParamView{
		ID:          id,
		AppID:       in.AppID,
		Key:         in.Key,
		Sensitive:   in.Sensitive,
		HasValue:    storedVal != "",
		Description: in.Description,
		UpdatedBy:   actor.ID,
		UpdatedAt:   time.Now().UTC(),
	}
	if !in.Sensitive {
		view.Value = storedVal
	}
	return view, action, oldHist, nil
}

func (a API) handleCreateGlobal(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	var in GlobalParamInput
	if !httpx.DecodeLimit(w, r, &in, 256<<10) {
		return
	}
	if fe := validateGlobalInput(project, &in); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	view, action, oldHist, err := a.upsertGlobalTx(r.Context(), tx, project, actor, "", in)
	if err != nil {
		httpx.FailField(w, "value", httpx.PublicMessage(w, err, "保存环境参数失败，请检查参数值"))
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	newHist := in.Value
	if in.Sensitive && view.HasValue {
		newHist = redactedSecretLabel
	}
	a.recordHistory(r.Context(), ParamHistoryItem{
		EnvID: project, Category: "global", Scope: in.AppID, ParamKey: in.Key,
		Action: action, OldValue: oldHist, NewValue: newHist, Sensitive: in.Sensitive,
		Description: in.Description, ActorID: actor.ID, ActorName: actorDisplayName(actor),
	})
	a.recordAudit(r.Context(), project, actor, "delivery.param.global."+action, in.AppID+"/"+in.Key, map[string]any{"sensitive": in.Sensitive})
	httpx.WriteJSON(w, http.StatusCreated, view)
}

func (a API) handleUpdateGlobal(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	id := strings.TrimSpace(r.PathValue("id"))
	var in GlobalParamInput
	if !httpx.DecodeLimit(w, r, &in, 256<<10) {
		return
	}
	if fe := validateGlobalInput(project, &in); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	view, action, oldHist, err := a.upsertGlobalTx(r.Context(), tx, project, actor, id, in)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "环境参数不存在")
		return
	}
	if err != nil {
		httpx.FailField(w, "value", httpx.PublicMessage(w, err, "更新环境参数失败，请检查参数值"))
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	newHist := in.Value
	if in.Sensitive && view.HasValue {
		newHist = redactedSecretLabel
	}
	a.recordHistory(r.Context(), ParamHistoryItem{
		EnvID: project, Category: "global", Scope: in.AppID, ParamKey: in.Key,
		Action: action, OldValue: oldHist, NewValue: newHist, Sensitive: in.Sensitive,
		Description: in.Description, ActorID: actor.ID, ActorName: actorDisplayName(actor),
	})
	a.recordAudit(r.Context(), project, actor, "delivery.param.global.update", in.AppID+"/"+in.Key, map[string]any{"id": id})
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (a API) handleDeleteGlobal(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	id := strings.TrimSpace(r.PathValue("id"))
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	var appID, key, rawVal, encTag string
	err := db.QueryRowContext(r.Context(), `DELETE FROM delivery_parameter_versions
 WHERE id=$1 AND parameter_type='global' AND version_tag='last'
 RETURNING coalesce(appid,''), key_name, coalesce(key_value,''), coalesce(encrypt_tag,'')`, id).Scan(&appID, &key, &rawVal, &encTag)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "环境参数不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	sens := isSensitiveStored(rawVal, encTag)
	oldHist := rawVal
	if sens && rawVal != "" {
		oldHist = redactedSecretLabel
	}
	a.recordHistory(r.Context(), ParamHistoryItem{
		EnvID: project, Category: "global", Scope: appID, ParamKey: key,
		Action: "delete", OldValue: oldHist, Sensitive: sens,
		ActorID: actor.ID, ActorName: actorDisplayName(actor),
	})
	a.recordAudit(r.Context(), project, actor, "delivery.param.global.delete", appID+"/"+key, map[string]any{"id": id})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (a API) handleImportGlobal(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	var req GlobalParamImportRequest
	if !httpx.DecodeLimit(w, r, &req, 4<<20) {
		return
	}
	var fe httpx.FieldErrors
	if len(req.Items) == 0 {
		fe.Add("items", "导入参数列表不能为空")
	}
	for i := range req.Items {
		sub := validateGlobalInput(project, &req.Items[i])
		if recordformat.Protected(req.Items[i].Value) {
			sub.Add("value", "参数值不能以系统保留的加密前缀开头，请填写原始值")
		}
		for _, itemErr := range sub.List() {
			fe.Add(fmt.Sprintf("items[%d].%s", i, itemErr.Field), itemErr.Message)
		}
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	histRows := make([]ParamHistoryItem, 0, len(req.Items))
	for _, item := range req.Items {
		view, _, oldHist, err := a.upsertGlobalTx(r.Context(), tx, project, actor, "", item)
		if err != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, httpx.PublicMessage(w, err, "环境参数导入失败，请检查参数及重复项"))
			return
		}
		newHist := item.Value
		if item.Sensitive && view.HasValue {
			newHist = redactedSecretLabel
		}
		histRows = append(histRows, ParamHistoryItem{
			EnvID: project, Category: "global", Scope: item.AppID, ParamKey: item.Key,
			Action: "import", OldValue: oldHist, NewValue: newHist, Sensitive: item.Sensitive,
			Description: item.Description, ActorID: actor.ID, ActorName: actorDisplayName(actor),
		})
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	for _, h := range histRows {
		a.recordHistory(r.Context(), h)
	}
	a.recordAudit(r.Context(), project, actor, "delivery.param.global.import", project, map[string]any{"count": len(req.Items)})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"imported": len(req.Items)})
}

func (a API) handleRevealGlobal(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	id := strings.TrimSpace(r.PathValue("id"))
	var req RevealParamRequest
	if r.Body != nil && r.ContentLength != 0 {
		_ = httpx.DecodeLimit(w, r, &req, 64<<10)
	}
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	var appID, key, rawVal, encTag string
	err := db.QueryRowContext(r.Context(), `SELECT coalesce(appid,''), key_name, coalesce(key_value,''), coalesce(encrypt_tag,'')
 FROM delivery_parameter_versions WHERE id=$1 AND parameter_type='global' AND version_tag='last'`, id).Scan(&appID, &key, &rawVal, &encTag)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "环境参数不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	plain, err := a.openValue(appID+"/"+key, rawVal, encTag)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, httpx.PublicMessage(w, err, "无法读取环境参数明文"))
		return
	}
	a.recordAudit(r.Context(), project, actor, "delivery.param.reveal", appID+"/"+key, map[string]any{"category": "global", "id": id, "reason": strings.TrimSpace(req.Reason)})
	httpx.WriteJSON(w, http.StatusOK, RevealParamResponse{ID: id, Key: key, Value: plain})
}

func (a API) handleListService(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	mapping := strings.TrimSpace(r.URL.Query().Get("mapping"))
	where := "WHERE parameter_type='service' AND version_tag='last'"
	var args []any
	if mapping != "" {
		args = append(args, mapping)
		where += fmt.Sprintf(" AND mapping=$%d", len(args))
	}
	if q != "" {
		args = append(args, "%"+q+"%")
		where += fmt.Sprintf(" AND (key_name ILIKE $%d OR mapping ILIKE $%d OR description ILIKE $%d)", len(args), len(args), len(args))
	}
	rows, err := db.QueryContext(r.Context(), `SELECT id, coalesce(appid,''), coalesce(mapping,''), key_name, coalesce(key_value,''), coalesce(encrypt_tag,''),
 coalesce(description,''), coalesce(last_updated_by,''), coalesce(last_updated_time, created_time, now())
 FROM delivery_parameter_versions `+where+` ORDER BY mapping, key_name, id LIMIT `+paramListFetch, args...)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := make([]ServiceParamView, 0)
	for rows.Next() {
		var it ServiceParamView
		var rawVal, encTag string
		if err := rows.Scan(&it.ID, &it.AppID, &it.Mapping, &it.Key, &rawVal, &encTag, &it.Description, &it.UpdatedBy, &it.UpdatedAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		it.Sensitive = isSensitiveStored(rawVal, encTag)
		it.HasValue = rawVal != ""
		if !it.Sensitive {
			it.Value = rawVal
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	items, truncated := capParamList(items)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items), "truncated": truncated})
}

func validateServiceInput(project string, in *ServiceParamInput) *httpx.FieldErrors {
	var fe httpx.FieldErrors
	in.Mapping = strings.TrimSpace(in.Mapping)
	in.Key = strings.TrimSpace(in.Key)
	in.Description = strings.TrimSpace(in.Description)
	if strings.TrimSpace(in.AppID) == "" {
		in.AppID = project
	}
	normApp, ok := ValidateAppScope(project, "", in.AppID)
	if !ok {
		fe.Add("appid", "应用不属于本环境")
	} else {
		in.AppID = normApp
	}
	if in.Mapping == "" {
		fe.Add("mapping", "所属服务或资源栈不能为空")
	} else if !wire.CJKIdentifier.MatchString(in.Mapping) {
		fe.Add("mapping", "所属服务格式不正确")
	}
	if in.Key == "" {
		fe.Add("key", "参数名不能为空")
	} else if !wire.CJKIdentifier.MatchString(in.Key) {
		fe.Add("key", "参数名格式不正确")
	}
	if utf8.RuneCountInString(in.Description) > 255 {
		fe.Add("description", "说明长度不能超过 255 个字符")
	}
	return &fe
}

func (a API) upsertServiceTx(ctx context.Context, tx *sql.Tx, actor httpx.Actor, targetID string, in ServiceParamInput) (ServiceParamView, string, string, error) {
	if err := preparation.Lock(ctx, tx, "parameters"); err != nil {
		return ServiceParamView{}, "", "", err
	}
	var existingID, priorVal, priorTag string
	var err error
	if targetID != "" {
		err = tx.QueryRowContext(ctx, `SELECT id, coalesce(key_value,''), coalesce(encrypt_tag,'')
 FROM delivery_parameter_versions WHERE id=$1 AND parameter_type='service' AND version_tag='last'`, targetID).Scan(&existingID, &priorVal, &priorTag)
		if errors.Is(err, sql.ErrNoRows) {
			return ServiceParamView{}, "", "", sql.ErrNoRows
		}
		if err != nil {
			return ServiceParamView{}, "", "", err
		}
	} else {
		err = tx.QueryRowContext(ctx, `SELECT id, coalesce(key_value,''), coalesce(encrypt_tag,'')
 FROM delivery_parameter_versions WHERE parameter_type='service' AND version_tag='last' AND mapping=$1 AND key_name=$2
 ORDER BY last_updated_time DESC NULLS LAST, id LIMIT 1`, in.Mapping, in.Key).Scan(&existingID, &priorVal, &priorTag)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return ServiceParamView{}, "", "", err
		}
	}
	exists := existingID != ""
	wasSens := isSensitiveStored(priorVal, priorTag)
	storedVal := in.Value
	if in.Sensitive {
		if storedVal == "" && exists && wasSens {
			storedVal = priorVal
		} else if storedVal != "" {
			sealed, err := a.sealValue(in.Mapping+"/"+in.Key, storedVal)
			if err != nil {
				return ServiceParamView{}, "", "", err
			}
			storedVal = sealed
		}
	}
	id := existingID
	if !exists {
		id, err = wire.NewID()
		if err != nil {
			return ServiceParamView{}, "", "", err
		}
	}
	params := wire.Object{"appid": in.AppID, "mapping": in.Mapping, "keyName": in.Key, "keyValue": storedVal, "description": in.Description}
	if err := putParameter(ctx, tx, "service", id, params, actor.ID, exists, false); err != nil {
		return ServiceParamView{}, "", "", err
	}
	tag := "0"
	if in.Sensitive {
		tag = "1"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_parameter_versions SET encrypt_tag=$2 WHERE id=$1`, id, tag); err != nil {
		return ServiceParamView{}, "", "", err
	}
	action := "create"
	if exists {
		action = "update"
	}
	oldHist := priorVal
	if wasSens && priorVal != "" {
		oldHist = redactedSecretLabel
	}
	view := ServiceParamView{
		ID:          id,
		AppID:       in.AppID,
		Mapping:     in.Mapping,
		Key:         in.Key,
		Sensitive:   in.Sensitive,
		HasValue:    storedVal != "",
		Description: in.Description,
		UpdatedBy:   actor.ID,
		UpdatedAt:   time.Now().UTC(),
	}
	if !in.Sensitive {
		view.Value = storedVal
	}
	return view, action, oldHist, nil
}

func (a API) handleCreateService(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	var in ServiceParamInput
	if !httpx.DecodeLimit(w, r, &in, 256<<10) {
		return
	}
	if fe := validateServiceInput(project, &in); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	view, action, oldHist, err := a.upsertServiceTx(r.Context(), tx, actor, "", in)
	if err != nil {
		httpx.FailField(w, "value", httpx.PublicMessage(w, err, "保存服务参数失败，请检查参数值"))
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	newHist := in.Value
	if in.Sensitive && view.HasValue {
		newHist = redactedSecretLabel
	}
	a.recordHistory(r.Context(), ParamHistoryItem{
		EnvID: project, Category: "service", Scope: in.AppID, ServiceName: in.Mapping, ParamKey: in.Key,
		Action: action, OldValue: oldHist, NewValue: newHist, Sensitive: in.Sensitive,
		Description: in.Description, ActorID: actor.ID, ActorName: actorDisplayName(actor),
	})
	a.recordAudit(r.Context(), project, actor, "delivery.param.service."+action, in.Mapping+"/"+in.Key, map[string]any{"sensitive": in.Sensitive})
	httpx.WriteJSON(w, http.StatusCreated, view)
}

func (a API) handleUpdateService(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	id := strings.TrimSpace(r.PathValue("id"))
	var in ServiceParamInput
	if !httpx.DecodeLimit(w, r, &in, 256<<10) {
		return
	}
	if fe := validateServiceInput(project, &in); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	view, action, oldHist, err := a.upsertServiceTx(r.Context(), tx, actor, id, in)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "服务参数不存在")
		return
	}
	if err != nil {
		httpx.FailField(w, "value", httpx.PublicMessage(w, err, "更新服务参数失败，请检查参数值"))
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	newHist := in.Value
	if in.Sensitive && view.HasValue {
		newHist = redactedSecretLabel
	}
	a.recordHistory(r.Context(), ParamHistoryItem{
		EnvID: project, Category: "service", Scope: in.AppID, ServiceName: in.Mapping, ParamKey: in.Key,
		Action: action, OldValue: oldHist, NewValue: newHist, Sensitive: in.Sensitive,
		Description: in.Description, ActorID: actor.ID, ActorName: actorDisplayName(actor),
	})
	a.recordAudit(r.Context(), project, actor, "delivery.param.service.update", in.Mapping+"/"+in.Key, map[string]any{"id": id})
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (a API) handleDeleteService(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	id := strings.TrimSpace(r.PathValue("id"))
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	var appID, mapping, key, rawVal, encTag string
	err := db.QueryRowContext(r.Context(), `DELETE FROM delivery_parameter_versions
 WHERE id=$1 AND parameter_type='service' AND version_tag='last'
 RETURNING coalesce(appid,''), coalesce(mapping,''), key_name, coalesce(key_value,''), coalesce(encrypt_tag,'')`, id).Scan(&appID, &mapping, &key, &rawVal, &encTag)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "服务参数不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	sens := isSensitiveStored(rawVal, encTag)
	oldHist := rawVal
	if sens && rawVal != "" {
		oldHist = redactedSecretLabel
	}
	a.recordHistory(r.Context(), ParamHistoryItem{
		EnvID: project, Category: "service", Scope: appID, ServiceName: mapping, ParamKey: key,
		Action: "delete", OldValue: oldHist, Sensitive: sens,
		ActorID: actor.ID, ActorName: actorDisplayName(actor),
	})
	a.recordAudit(r.Context(), project, actor, "delivery.param.service.delete", mapping+"/"+key, map[string]any{"id": id})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (a API) handleImportService(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	var req ServiceParamImportRequest
	if !httpx.DecodeLimit(w, r, &req, 4<<20) {
		return
	}
	var fe httpx.FieldErrors
	if len(req.Items) == 0 {
		fe.Add("items", "导入参数列表不能为空")
	}
	for i := range req.Items {
		sub := validateServiceInput(project, &req.Items[i])
		if recordformat.Protected(req.Items[i].Value) {
			sub.Add("value", "参数值不能以系统保留的加密前缀开头，请填写原始值")
		}
		for _, itemErr := range sub.List() {
			fe.Add(fmt.Sprintf("items[%d].%s", i, itemErr.Field), itemErr.Message)
		}
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	histRows := make([]ParamHistoryItem, 0, len(req.Items))
	for _, item := range req.Items {
		view, _, oldHist, err := a.upsertServiceTx(r.Context(), tx, actor, "", item)
		if err != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, httpx.PublicMessage(w, err, "服务参数导入失败，请检查参数及重复项"))
			return
		}
		newHist := item.Value
		if item.Sensitive && view.HasValue {
			newHist = redactedSecretLabel
		}
		histRows = append(histRows, ParamHistoryItem{
			EnvID: project, Category: "service", Scope: item.AppID, ServiceName: item.Mapping, ParamKey: item.Key,
			Action: "import", OldValue: oldHist, NewValue: newHist, Sensitive: item.Sensitive,
			Description: item.Description, ActorID: actor.ID, ActorName: actorDisplayName(actor),
		})
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	for _, h := range histRows {
		a.recordHistory(r.Context(), h)
	}
	a.recordAudit(r.Context(), project, actor, "delivery.param.service.import", project, map[string]any{"count": len(req.Items)})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"imported": len(req.Items)})
}

func (a API) handleRevealService(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	id := strings.TrimSpace(r.PathValue("id"))
	var req RevealParamRequest
	if r.Body != nil && r.ContentLength != 0 {
		_ = httpx.DecodeLimit(w, r, &req, 64<<10)
	}
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	var mapping, key, rawVal, encTag string
	err := db.QueryRowContext(r.Context(), `SELECT coalesce(mapping,''), key_name, coalesce(key_value,''), coalesce(encrypt_tag,'')
 FROM delivery_parameter_versions WHERE id=$1 AND parameter_type='service' AND version_tag='last'`, id).Scan(&mapping, &key, &rawVal, &encTag)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "服务参数不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	plain, err := a.openValue(mapping+"/"+key, rawVal, encTag)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, httpx.PublicMessage(w, err, "无法读取服务参数明文"))
		return
	}
	a.recordAudit(r.Context(), project, actor, "delivery.param.reveal", mapping+"/"+key, map[string]any{"category": "service", "id": id, "reason": strings.TrimSpace(req.Reason)})
	httpx.WriteJSON(w, http.StatusOK, RevealParamResponse{ID: id, Key: key, Value: plain})
}

func validateSpecInput(project string, in *SpecParamInput) *httpx.FieldErrors {
	var fe httpx.FieldErrors
	in.ServiceName = strings.TrimSpace(in.ServiceName)
	in.TemplateMatch = strings.TrimSpace(in.TemplateMatch)
	in.ParameterName = strings.TrimSpace(in.ParameterName)
	in.CPUApply = strings.TrimSpace(in.CPUApply)
	in.CPULimit = strings.TrimSpace(in.CPULimit)
	in.MemoryApply = strings.TrimSpace(in.MemoryApply)
	in.MemoryLimit = strings.TrimSpace(in.MemoryLimit)
	in.Description = strings.TrimSpace(in.Description)
	if strings.TrimSpace(in.AppID) == "" {
		in.AppID = project
	}
	normApp, ok := ValidateAppScope(project, "", in.AppID)
	if !ok {
		fe.Add("appId", "应用不属于本环境")
	} else {
		in.AppID = normApp
	}
	if in.ServiceName == "" {
		fe.Add("serviceName", "服务名称不能为空")
	}
	if in.TemplateMatch == "" {
		fe.Add("templateMatch", "模板匹配不能为空")
	}
	if in.ParameterName == "" {
		fe.Add("parameterName", "规格参数名不能为空")
	}
	if !specCPUPattern.MatchString(in.CPUApply) {
		fe.Add("cpuApply", "CPU 申请值格式不正确（须为核数或带单位 m 的毫核整数）")
	}
	if !specCPUPattern.MatchString(in.CPULimit) {
		fe.Add("cpuLimit", "CPU 限制值格式不正确（须为核数或带单位 m 的毫核整数）")
	}
	if !specMemoryPattern.MatchString(in.MemoryApply) {
		fe.Add("memoryApply", "内存申请值格式不正确（须为数字加单位 Mi 或 Gi）")
	}
	if !specMemoryPattern.MatchString(in.MemoryLimit) {
		fe.Add("memoryLimit", "内存限制值格式不正确（须为数字加单位 Mi 或 Gi）")
	}
	if in.NodeApply < 1 {
		fe.Add("nodeApply", "实例数必须大于等于 1")
	}
	return &fe
}

func (a API) handleListSpecs(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	svc := strings.TrimSpace(r.URL.Query().Get("serviceName"))
	where := "WHERE 1=1"
	var args []any
	if svc != "" {
		args = append(args, svc)
		where += fmt.Sprintf(" AND service_name=$%d", len(args))
	}
	if q != "" {
		args = append(args, "%"+q+"%")
		where += fmt.Sprintf(" AND (service_name ILIKE $%d OR template_match ILIKE $%d OR parameter_name ILIKE $%d)", len(args), len(args), len(args))
	}
	rows, err := db.QueryContext(r.Context(), `SELECT id, service_name, coalesce(app_id,''), coalesce(template_match,''), coalesce(parameter_name,''),
 coalesce(cpu_apply,''), coalesce(cpu_limit,''), coalesce(memory_apply,''), coalesce(memory_limit,''), coalesce(node_apply,1),
 coalesce(description,''), coalesce(last_updated_by,''), coalesce(last_updated_time, created_time, now())
 FROM `+specification.Table+` `+where+` ORDER BY service_name, parameter_name, id LIMIT `+paramListFetch, args...)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := make([]SpecParamView, 0)
	for rows.Next() {
		var it SpecParamView
		if err := rows.Scan(&it.ID, &it.ServiceName, &it.AppID, &it.TemplateMatch, &it.ParameterName,
			&it.CPUApply, &it.CPULimit, &it.MemoryApply, &it.MemoryLimit, &it.NodeApply,
			&it.Description, &it.UpdatedBy, &it.UpdatedAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	items, truncated := capParamList(items)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items), "truncated": truncated})
}

func (a API) handleCreateSpec(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	var in SpecParamInput
	if !httpx.DecodeLimit(w, r, &in, 256<<10) {
		return
	}
	if fe := validateSpecInput(project, &in); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	id, err := wire.NewID()
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var view SpecParamView
	err = db.QueryRowContext(r.Context(), `INSERT INTO `+specification.Table+`(
 id, service_name, app_id, template_match, parameter_name, cpu_apply, cpu_limit, memory_apply, memory_limit, node_apply,
 description, created_by, created_time, last_updated_by, last_updated_time
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,clock_timestamp(),$12,clock_timestamp())
RETURNING id, service_name, coalesce(app_id,''), coalesce(template_match,''), coalesce(parameter_name,''),
 coalesce(cpu_apply,''), coalesce(cpu_limit,''), coalesce(memory_apply,''), coalesce(memory_limit,''), coalesce(node_apply,1),
 coalesce(description,''), coalesce(last_updated_by,''), coalesce(last_updated_time, now())`,
		id, in.ServiceName, in.AppID, in.TemplateMatch, in.ParameterName,
		in.CPUApply, in.CPULimit, in.MemoryApply, in.MemoryLimit, in.NodeApply,
		in.Description, actor.ID).
		Scan(&view.ID, &view.ServiceName, &view.AppID, &view.TemplateMatch, &view.ParameterName,
			&view.CPUApply, &view.CPULimit, &view.MemoryApply, &view.MemoryLimit, &view.NodeApply,
			&view.Description, &view.UpdatedBy, &view.UpdatedAt)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	summary := fmt.Sprintf("CPU %s/%s · 内存 %s/%s · 实例 %d", in.CPUApply, in.CPULimit, in.MemoryApply, in.MemoryLimit, in.NodeApply)
	a.recordHistory(r.Context(), ParamHistoryItem{
		EnvID: project, Category: "spec", Scope: in.AppID, ServiceName: in.ServiceName, ParamKey: in.ParameterName,
		Action: "create", NewValue: summary, Description: in.Description,
		ActorID: actor.ID, ActorName: actorDisplayName(actor),
	})
	a.recordAudit(r.Context(), project, actor, "delivery.param.spec.create", in.ServiceName+"/"+in.ParameterName, map[string]any{"id": view.ID})
	httpx.WriteJSON(w, http.StatusCreated, view)
}

func (a API) handleUpdateSpec(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	id := strings.TrimSpace(r.PathValue("id"))
	var in SpecParamInput
	if !httpx.DecodeLimit(w, r, &in, 256<<10) {
		return
	}
	if fe := validateSpecInput(project, &in); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	var oldCPU, oldCPULim, oldMem, oldMemLim string
	var oldNodes int64
	if err := db.QueryRowContext(r.Context(), `SELECT coalesce(cpu_apply,''), coalesce(cpu_limit,''), coalesce(memory_apply,''), coalesce(memory_limit,''), coalesce(node_apply,1)
 FROM `+specification.Table+` WHERE id=$1`, id).Scan(&oldCPU, &oldCPULim, &oldMem, &oldMemLim, &oldNodes); errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "规格参数不存在")
		return
	} else if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var view SpecParamView
	err := db.QueryRowContext(r.Context(), `UPDATE `+specification.Table+`
 SET service_name=$2, app_id=$3, template_match=$4, parameter_name=$5, cpu_apply=$6, cpu_limit=$7,
     memory_apply=$8, memory_limit=$9, node_apply=$10, description=$11, last_updated_by=$12, last_updated_time=clock_timestamp()
 WHERE id=$1
 RETURNING id, service_name, coalesce(app_id,''), coalesce(template_match,''), coalesce(parameter_name,''),
  coalesce(cpu_apply,''), coalesce(cpu_limit,''), coalesce(memory_apply,''), coalesce(memory_limit,''), coalesce(node_apply,1),
  coalesce(description,''), coalesce(last_updated_by,''), coalesce(last_updated_time, now())`,
		id, in.ServiceName, in.AppID, in.TemplateMatch, in.ParameterName,
		in.CPUApply, in.CPULimit, in.MemoryApply, in.MemoryLimit, in.NodeApply,
		in.Description, actor.ID).
		Scan(&view.ID, &view.ServiceName, &view.AppID, &view.TemplateMatch, &view.ParameterName,
			&view.CPUApply, &view.CPULimit, &view.MemoryApply, &view.MemoryLimit, &view.NodeApply,
			&view.Description, &view.UpdatedBy, &view.UpdatedAt)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	oldSummary := fmt.Sprintf("CPU %s/%s · 内存 %s/%s · 实例 %d", oldCPU, oldCPULim, oldMem, oldMemLim, oldNodes)
	newSummary := fmt.Sprintf("CPU %s/%s · 内存 %s/%s · 实例 %d", in.CPUApply, in.CPULimit, in.MemoryApply, in.MemoryLimit, in.NodeApply)
	a.recordHistory(r.Context(), ParamHistoryItem{
		EnvID: project, Category: "spec", Scope: in.AppID, ServiceName: in.ServiceName, ParamKey: in.ParameterName,
		Action: "update", OldValue: oldSummary, NewValue: newSummary, Description: in.Description,
		ActorID: actor.ID, ActorName: actorDisplayName(actor),
	})
	a.recordAudit(r.Context(), project, actor, "delivery.param.spec.update", in.ServiceName+"/"+in.ParameterName, map[string]any{"id": view.ID})
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (a API) handleDeleteSpec(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	id := strings.TrimSpace(r.PathValue("id"))
	db, cleanup, ok := a.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()
	var svcName, appID, paramName string
	err := db.QueryRowContext(r.Context(), `DELETE FROM `+specification.Table+` WHERE id=$1
 RETURNING service_name, coalesce(app_id,''), coalesce(parameter_name,'')`, id).Scan(&svcName, &appID, &paramName)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "规格参数不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	a.recordHistory(r.Context(), ParamHistoryItem{
		EnvID: project, Category: "spec", Scope: appID, ServiceName: svcName, ParamKey: paramName,
		Action: "delete", ActorID: actor.ID, ActorName: actorDisplayName(actor),
	})
	a.recordAudit(r.Context(), project, actor, "delivery.param.spec.delete", svcName+"/"+paramName, map[string]any{"id": id})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (a API) handleListHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	category := strings.TrimSpace(r.URL.Query().Get("category"))
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	svc := strings.TrimSpace(r.URL.Query().Get("serviceName"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	pg, ok := httpx.ReadCursorParams(w, r, 50, 200)
	if !ok {
		return
	}
	cursorToken := pg.Before
	if cursorToken == "" {
		cursorToken = strings.TrimSpace(r.URL.Query().Get("cursor"))
	}

	type histCursor struct {
		At time.Time `json:"at"`
		ID string    `json:"id"`
	}
	where := "WHERE env_id=$1"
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
	if q != "" {
		args = append(args, "%"+q+"%")
		where += fmt.Sprintf(" AND (param_key ILIKE $%d OR service_name ILIKE $%d OR actor_name ILIKE $%d)", len(args), len(args), len(args))
	}
	if cursorToken != "" {
		var cur histCursor
		if err := httpx.DecodeCursor(cursorToken, &cur); err == nil && !cur.At.IsZero() && cur.ID != "" {
			args = append(args, cur.At, cur.ID)
			where += fmt.Sprintf(" AND (created_at, id) < ($%d, $%d)", len(args)-1, len(args))
		}
	}
	args = append(args, pg.Limit+1)
	rows, err := a.ControlDB.QueryContext(r.Context(), `SELECT id, env_id, category, scope, service_name, param_key, action,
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
		if it.Sensitive {
			if it.OldValue != "" {
				it.OldValue = redactedSecretLabel
			}
			if it.NewValue != "" {
				it.NewValue = redactedSecretLabel
			}
		}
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
		next = httpx.EncodeCursor(histCursor{At: last.CreatedAt, ID: last.ID})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "next": next, "total": len(items)})
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "delivery_parameter_status", Operations: map[string]openapi.OperationOverride{
		"POST /environments/{project}/delivery/params/global":   {SuccessStatus: "201"},
		"POST /environments/{project}/delivery/params/services": {SuccessStatus: "201"},
		"POST /environments/{project}/delivery/params/specs":    {SuccessStatus: "201"},
	}})
}
