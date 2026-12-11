package approval

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

const riskSessionCookieName = httpx.SessionCookieName

// Service owns high-risk operation policies, approval orders, and legacy verification endpoints.
type Service struct {
	DB                *sql.DB
	Routes            *httpx.RouteRegistry
	LegacyProject     string
	LegacyAPIV1Prefix string
	CredentialKey     string
	WebhookHTTP       *WebhookHTTPConfig
	SecureCookie      bool
	ActorAuth         func(http.ResponseWriter, *http.Request) (httpx.Actor, bool)
	ProjectAuth       func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	BusinessEnv       func(*http.Request, string) (string, error)
	LockLocalSession  func(*http.Request, *sql.Tx, string, bool) (string, bool, error)
	DecideCheckpoint  func(ctx context.Context, tx *sql.Tx, project, runID, stepKey, actorID, action, reason string) (string, string, error)
}

func (s *Service) registerEnvAlias(mux *http.ServeMux, method, suffix, perm string, anyOf []string, h http.HandlerFunc) {
	httpx.RegisterEnvAPI(mux, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     method,
		Pattern:    suffix,
		Permission: perm,
		AnyOf:      anyOf,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
	}, h)
}

const LegacyRiskAPI = httpx.LegacyPrefix + "/system/api/" + httpx.LegacyRiskAPISegment
const RiskClearInstallation = "platform.installation.clear"
const RiskSendFile = "basicom.sendfile"
const RiskPushFile = "basicom.pushfile"
const RiskRunScript = "basicom.runscript"

const RiskLegacyFileMethod = httpx.LegacyRiskFileMethod
const RiskLegacyScriptMethod = httpx.LegacyRiskScriptMethod

type riskAttributes struct {
	InvokingMethod   string      `json:"invokingMethod"`
	ObjectList       []string    `json:"objectList"`
	ResourcesObjects []string    `json:"resourcesObjects"`
	ProcessNumber    string      `json:"processNumber"`
	RulesID          json.Number `json:"rulesId"`
}

type riskEnvelope struct {
	Data struct {
		Attributes riskAttributes `json:"attributes"`
	} `json:"data"`
}

func canonicalRiskOperation(op string) string {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case RiskClearInstallation:
		return RiskClearInstallation
	case RiskSendFile, "file.dispatch", "sendfile", "/basicom/sendfile/start", httpx.LegacyPrefix + "/foundation/api/basicom/sendfile/start":
		return RiskSendFile
	case RiskPushFile, "pushfile", "/basicom/pushfile/start", httpx.LegacyPrefix + "/foundation/api/basicom/pushfile/start":
		return RiskPushFile
	case RiskRunScript, "command.run", "runscript", "/basicom/runscript/start", httpx.LegacyPrefix + "/foundation/api/basicom/runscript/start":
		return RiskRunScript
	case RiskCollectFile, "basicom.collectfile":
		return RiskCollectFile
	case RiskTemplateScript:
		return RiskTemplateScript
	case RiskStackCommand:
		return RiskStackCommand
	}
	return ""
}

func riskInvocation(name string) string {
	switch {
	case strings.EqualFold(name, RiskLegacyFileMethod):
		return RiskLegacyFileMethod
	case strings.EqualFold(name, RiskLegacyScriptMethod):
		return RiskLegacyScriptMethod
	default:
		return canonicalRiskOperation(name)
	}
}

func riskOperations(invocation string) []string {
	switch invocation {
	case RiskLegacyFileMethod:
		return []string{RiskSendFile}
	case RiskLegacyScriptMethod:
		return []string{RiskPushFile, RiskRunScript}
	}
	if operation := canonicalRiskOperation(invocation); operation != "" {
		return []string{operation}
	}
	return nil
}

func enabledRiskOperations(r *http.Request, tx *sql.Tx, project, invocation string) ([]string, error) {
	var enabled []string
	for _, operation := range riskOperations(invocation) {
		value, err := riskPolicy(r, tx, project, operation)
		if err != nil {
			return nil, err
		}
		if value {
			enabled = append(enabled, operation)
		}
	}
	return enabled, nil
}

func decodeRiskEnvelope(w http.ResponseWriter, r *http.Request, payload *riskEnvelope) bool {
	body := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := body.Decode(payload); err != nil || body.Decode(new(json.RawMessage)) != io.EOF {
		riskResponse(w, 400, nil, "风控请求内容无效", false)
		return false
	}
	return true
}

func (s *Service) riskEnvironment(r *http.Request, actor, op string) (string, error) {
	if op == RiskClearInstallation {
		return s.LegacyProject, nil
	}
	envID, err := s.BusinessEnv(r, actor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &httpx.ReleaseError{Status: 404, Message: "当前环境不存在"}
	}
	return envID, err
}

func (s *Service) RegisterRoutes(m *http.ServeMux) {
	riskLegacySpec := func(pattern string) httpx.RouteSpec {
		return httpx.RouteSpec{
			Method:             "POST",
			Pattern:            pattern,
			Scope:              httpx.ScopeEnvironment,
			LegacyActiveEnv:    true,
			PlatformPermission: perm.PermSystemUpgradeExecute,
			AnyOf: []string{
				perm.PermApprovalRequestCreate,
				perm.PermOpsDispatchExecute,
				perm.PermOpsCollectExecute,
				perm.PermOpsCommandExecute,
				perm.PermDeployStackExecute,
				perm.PermDeployStackOpsExec,
			},
		}
	}
	httpx.RegisterLegacy(m, s.Routes, riskLegacySpec(LegacyRiskAPI+"/initialization"), s.riskInitialize)
	httpx.RegisterLegacy(m, s.Routes, riskLegacySpec(LegacyRiskAPI+"/"+httpx.LegacyRiskCheckSegment), s.riskCheckNumber)
	s.registerRiskOrders(m)
	s.registerApprovalCenterRoutes(m)
}

func riskResponse(w http.ResponseWriter, status int, data any, cause string, escape bool) {
	w.Header().Set("Cache-Control", "no-store")
	meta := httpx.PortalInput{"escape": escape}
	if cause != "" {
		meta["cause"] = cause
	}
	payload := httpx.PortalInput{"data": data, "meta": meta}
	if status >= 400 && cause != "" {
		payload["errors"] = []httpx.PortalInput{{"detail": cause}}
	}
	httpx.WriteJSON(w, status, payload)
}

func riskFailure(w http.ResponseWriter, err error) {
	var rejected *httpx.ReleaseError
	if errors.As(err, &rejected) {
		riskResponse(w, rejected.Status, nil, rejected.Message, false)
		return
	}
	httpx.InternalError(w, err)
}

func (s *Service) riskCookie(w http.ResponseWriter, name, value string) {
	for _, path := range []string{httpx.LegacyPrefix, httpx.LegacyDevPrefix} {
		http.SetCookie(w, &http.Cookie{
			Name: name, Value: value, Path: path, MaxAge: 120, HttpOnly: name == httpx.LegacyRiskTokenCookie,
			Secure: s.SecureCookie, SameSite: http.SameSiteStrictMode,
		})
	}
}

func (s *Service) riskInitialize(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActorAuth(w, r)
	if !ok {
		return
	}
	var body riskEnvelope
	if !decodeRiskEnvelope(w, r, &body) {
		return
	}
	in := body.Data.Attributes
	in.InvokingMethod = riskInvocation(in.InvokingMethod)
	if in.InvokingMethod == "" || len(in.ObjectList) != 1 || !riskReference.MatchString(in.ObjectList[0]) {
		riskResponse(w, 422, nil, "风控操作或对象无效", false)
		return
	}
	project, err := s.riskEnvironment(r, actor.ID, in.InvokingMethod)
	if err != nil {
		riskFailure(w, err)
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = s.riskProjectSession(r, tx, actor.ID, project, "operator"); err != nil {
		riskFailure(w, err)
		return
	}
	enabled, err := enabledRiskOperations(r, tx, project, in.InvokingMethod)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if len(enabled) == 0 {
		riskResponse(w, 200, nil, "此操作在当前环境无需审批", true)
		return
	}
	args := []any{actor.ID, project, pq.Array(enabled), in.ObjectList[0]}
	const available = `FROM approval_risk_orders WHERE requester=$1 AND project_id=$2 AND operation=ANY($3::text[]) AND resource=$4
 AND status='approved' AND consumed_at IS NULL AND expires_at>clock_timestamp()`
	orders, err := store.ProjectRows(r.Context(), tx, `SELECT id AS "processNumber",rule_id AS "ruleId",reason,expires_at AS "flowNumberEndTime" `+
		available+` ORDER BY created_at DESC,id LIMIT 100`, args...)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rules, err := store.ProjectRows(r.Context(), tx, `SELECT DISTINCT rule_id AS "ruleId",'本地审批' AS "ruleCnName",
 'Local approval' AS "ruleEnName",'本地审批' AS "cnName",'Local approval' AS "enName" `+available+` ORDER BY "ruleId"`, args...)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	reminder := `["当前环境已开启本地风控审批，请选择已批准的本地审批单并确认提交。"]`
	if len(orders) == 0 {
		reminder = `["当前环境已开启本地风控审批，当前账号暂无可用批准单，请先提交申请并等待其他管理员批准。"]`
	}
	s.riskCookie(w, httpx.LegacyRiskAPICodeCookie, in.InvokingMethod)
	riskResponse(w, 200, httpx.PortalInput{"operation": in.InvokingMethod, "orders": orders,
		"attributes": httpx.PortalInput{"enableRegistry": 1, "record": 1, "registryVO": httpx.PortalInput{"value": reminder}, "dataObject": httpx.PortalInput{
			"flowInfo": rules, "batchCheckInfo": httpx.PortalInput{"result": "Success", "messageCn": "当前操作需本地审批", "messageEn": "Local approval required"},
			"policyLabel": []int{}, "isValidateObject": 1, "isType": 1,
		}},
	}, "", false)
}

func (s *Service) riskCheckNumber(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActorAuth(w, r)
	if !ok {
		return
	}
	var body riskEnvelope
	if !decodeRiskEnvelope(w, r, &body) {
		return
	}
	in := body.Data.Attributes
	api, apiErr := r.Cookie(httpx.LegacyRiskAPICodeCookie)
	rule, ruleErr := strconv.ParseInt(in.RulesID.String(), 10, 32)
	if apiErr != nil || riskInvocation(api.Value) != api.Value || api.Value == "" || len(in.ResourcesObjects) != 1 ||
		!riskReference.MatchString(in.ResourcesObjects[0]) || !riskReference.MatchString(in.ProcessNumber) ||
		ruleErr != nil || rule < 0 {
		riskResponse(w, 422, nil, "风控编号、规则或对象无效", false)
		return
	}
	project, err := s.riskEnvironment(r, actor.ID, api.Value)
	if err != nil {
		riskFailure(w, err)
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = s.riskProjectSession(r, tx, actor.ID, project, "operator"); err != nil {
		riskFailure(w, err)
		return
	}
	enabled, err := enabledRiskOperations(r, tx, project, api.Value)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if len(enabled) == 0 {
		riskResponse(w, 403, nil, "此操作在当前环境未启用风控审批", false)
		return
	}
	var order string
	err = tx.QueryRowContext(r.Context(), `SELECT id FROM approval_risk_orders
 WHERE id=$1 AND project_id=$2 AND requester=$3 AND operation=ANY($4::text[]) AND resource=$5 AND rule_id=$6 AND status='approved'
 AND consumed_at IS NULL AND expires_at>clock_timestamp() FOR UPDATE`, in.ProcessNumber, project, actor.ID, pq.Array(enabled), in.ResourcesObjects[0], rule).Scan(&order)
	if errors.Is(err, sql.ErrNoRows) {
		riskResponse(w, 403, nil, "申请未批准、已过期，或与当前操作不匹配", false)
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	session, _ := r.Cookie(riskSessionCookieName)
	token := store.UID() + store.UID()
	var until time.Time
	err = tx.QueryRowContext(r.Context(), `INSERT INTO approval_risk_grants(token_hash,order_id,session_hash,expires_at)
 SELECT $1,id,$2,LEAST(expires_at,clock_timestamp()+interval '2 minutes') FROM approval_risk_orders WHERE id=$3
 ON CONFLICT(order_id) DO UPDATE SET token_hash=excluded.token_hash,session_hash=excluded.session_hash,expires_at=excluded.expires_at
 WHERE approval_risk_grants.expires_at<=clock_timestamp() RETURNING expires_at`, store.TokenDigest(token), store.TokenDigest(session.Value), order).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		riskResponse(w, 409, nil, "已签发一份有效风控凭据", false)
		return
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	s.riskCookie(w, httpx.LegacyRiskTokenCookie, token)
	w.Header().Set(httpx.LegacyRiskTokenHeader, token)
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, 200, httpx.PortalInput{"data": "Success", "meta": httpx.PortalInput{
		"escape": false, "workOrderInfo": httpx.PortalInput{"flowNumberEndTime": until},
	}})
}

const riskPolicyAdvisoryKey = `hashtextextended($1 || '/' || $2, 905136250)`

func riskPolicy(r *http.Request, tx *sql.Tx, project, operation string) (bool, error) {
	return ReadRiskPolicy(r.Context(), tx, project, operation)
}

func ReadRiskPolicy(ctx context.Context, tx *sql.Tx, project, operation string) (bool, error) {
	// A shared lock also covers the first policy insertion for this operation.
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock_shared("+riskPolicyAdvisoryKey+")", project, operation); err != nil {
		return false, err
	}
	enabled, _, err := HighRiskApprovalRequiredTx(ctx, tx, project, operation)
	return enabled, err
}

func (s *Service) setRiskPolicy(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	project, op := r.PathValue("project"), r.PathValue("operation")
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !httpx.Decode(w, r, &body) {
		return
	}
	op = canonicalRiskOperation(op)
	if op == "" || (op == RiskClearInstallation && project != s.LegacyProject) || body.Enabled == nil {
		httpx.Fail(w, 422, "风控策略无效")
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = s.riskProjectSession(r, tx, actor.ID, project, "admin"); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if _, err = tx.ExecContext(r.Context(), "SELECT pg_advisory_xact_lock("+riskPolicyAdvisoryKey+")", project, op); err != nil {
		httpx.InternalError(w, err)
		return
	}
	canon, _ := normalizeHighRiskOp(op)
	if canon == "" {
		canon = op
	}
	_, err = tx.ExecContext(r.Context(), `INSERT INTO approval_policies(project_id,operation,enabled,ttl_hours,updated_by,updated_at) VALUES($1,$2,$3,24,$4,clock_timestamp())
 ON CONFLICT(project_id,operation) DO UPDATE SET enabled=excluded.enabled,updated_by=excluded.updated_by,updated_at=clock_timestamp()`,
		project, canon, *body.Enabled, actor.ID)
	if err == nil {
		err = audit.RecordAccountEvent(r.Context(), tx, actor.ID, actor.ID, "operation.risk.policy."+project+"."+op+"."+strconv.FormatBool(*body.Enabled))
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, httpx.PortalInput{"operation": op, "enabled": *body.Enabled})
}

func CheckOperationRisk(r *http.Request, tx *sql.Tx, actor, project, operation, resource string) error {
	_, err := ConsumeOperationRisk(r, tx, actor, project, operation, resource)
	return err
}

func ConsumeOperationRisk(r *http.Request, tx *sql.Tx, actor, project, operation, resource string) (string, error) {
	enabled, err := riskPolicy(r, tx, project, operation)
	if err != nil || !enabled {
		return "", err
	}
	// 1. Unified Approval Center flow (P4-11 / P4-09): X-Approval-Order-Id header.
	if orderID := strings.TrimSpace(r.Header.Get("X-Approval-Order-Id")); orderID != "" {
		return CheckAndConsumeHighRiskOrderTx(r.Context(), tx, project, actor, operation, resource, orderID)
	}
	// 2. Legacy risk grant flow (fourNum / fourNumType / risk cookies).
	canon, leg := normalizeHighRiskOp(operation)
	api, apiErr := r.Cookie(httpx.LegacyRiskAPICodeCookie)
	session, sessionErr := r.Cookie(riskSessionCookieName)
	token := r.Header.Get(httpx.LegacyRiskTokenHeader)
	if token == "" {
		if cookie, e := r.Cookie(httpx.LegacyRiskTokenCookie); e == nil {
			token = cookie.Value
		}
	}
	number := r.Header.Get("fourNum")
	rule, ruleErr := strconv.Atoi(r.Header.Get("fourNumType"))
	apiAllowed := apiErr == nil && (slices.Contains(riskOperations(api.Value), operation) || slices.Contains(riskOperations(api.Value), leg) || slices.Contains(riskOperations(api.Value), canon))
	if !apiAllowed || sessionErr != nil || !riskReference.MatchString(token) ||
		!riskReference.MatchString(number) || ruleErr != nil || rule < 0 || rule > 2147483647 {
		return "", &httpx.ReleaseError{Status: 403, Message: "此操作需要已批准的高危操作审批单或有效风控凭据"}
	}
	var consumed string
	err = tx.QueryRowContext(r.Context(), `UPDATE approval_risk_orders o SET consumed_at=clock_timestamp()
 FROM approval_risk_grants g WHERE g.token_hash=$1 AND g.session_hash=$2 AND g.expires_at>clock_timestamp()
 AND o.id=g.order_id AND o.id=$3 AND o.project_id=$4 AND o.requester=$5 AND o.operation IN ($6,$7) AND ($8='' OR o.resource=$8)
 AND o.rule_id=$9 AND o.status='approved' AND o.expires_at>clock_timestamp() AND o.consumed_at IS NULL RETURNING o.id`, store.TokenDigest(token), store.TokenDigest(session.Value), number, project, actor, canon, leg, resource, rule).Scan(&consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &httpx.ReleaseError{Status: 403, Message: "风控凭据无效、已过期或已使用"}
	}
	return consumed, err
}
