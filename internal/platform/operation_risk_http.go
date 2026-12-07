package platform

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
)

const legacyRiskAPI = "/liveops/system/api/orc"
const riskClearInstallation = "platform.installation.clear"
const riskSendFile = "basicom.sendfile"
const riskPushFile = "basicom.pushfile"
const riskRunScript = "basicom.runscript"

const riskLegacyFileMethod = "com.huawei.it.roma.liveops.operateFile"
const riskLegacyScriptMethod = "com.huawei.it.roma.liveops.operateScript"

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
	switch strings.ToLower(op) {
	case riskClearInstallation:
		return riskClearInstallation
	case riskSendFile, "sendfile", "/basicom/sendfile/start", "/liveops/foundation/api/basicom/sendfile/start":
		return riskSendFile
	case riskPushFile, "pushfile", "/basicom/pushfile/start", "/liveops/foundation/api/basicom/pushfile/start":
		return riskPushFile
	case riskRunScript, "runscript", "/basicom/runscript/start", "/liveops/foundation/api/basicom/runscript/start":
		return riskRunScript
	}
	return ""
}

func riskInvocation(name string) string {
	switch {
	case strings.EqualFold(name, riskLegacyFileMethod):
		return riskLegacyFileMethod
	case strings.EqualFold(name, riskLegacyScriptMethod):
		return riskLegacyScriptMethod
	default:
		return canonicalRiskOperation(name)
	}
}

func riskOperations(invocation string) []string {
	switch invocation {
	case riskLegacyFileMethod:
		return []string{riskSendFile}
	case riskLegacyScriptMethod:
		return []string{riskPushFile, riskRunScript}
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

func (s *Server) riskEnvironment(r *http.Request, actor, op string) (string, error) {
	if op == riskClearInstallation {
		return s.legacyProject(), nil
	}
	env, err := s.businessEnvironment(r, actor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &releaseError{404, "当前环境不存在"}
	}
	return env.ID, err
}

func (s *Server) registerLegacyRisk(m *http.ServeMux) {
	m.HandleFunc("POST "+legacyRiskAPI+"/initialization", s.riskInitialize)
	m.HandleFunc("POST "+legacyRiskAPI+"/orc-number-check", s.riskCheckNumber)
	s.registerRiskOrders(m)
}

func riskResponse(w http.ResponseWriter, status int, data any, cause string, escape bool) {
	w.Header().Set("Cache-Control", "no-store")
	meta := portalInput{"escape": escape}
	if cause != "" {
		meta["cause"] = cause
	}
	payload := portalInput{"data": data, "meta": meta}
	if status >= 400 && cause != "" {
		payload["errors"] = []portalInput{{"detail": cause}}
	}
	writeJSON(w, status, payload)
}

func riskFailure(w http.ResponseWriter, err error) {
	var rejected *releaseError
	if errors.As(err, &rejected) {
		riskResponse(w, rejected.status, nil, rejected.message, false)
		return
	}
	internalError(w, err)
}

func (s *Server) riskCookie(w http.ResponseWriter, name, value string) {
	for _, path := range []string{"/liveops", "/liveops-dev"} {
		http.SetCookie(w, &http.Cookie{
			Name: name, Value: value, Path: path, MaxAge: 120, HttpOnly: name == "x-orc-token",
			Secure: s.options.SecureCookie, SameSite: http.SameSiteStrictMode,
		})
	}
}

func (s *Server) riskInitialize(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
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
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = riskProjectSession(r, tx, actor.ID, project, "operator"); err != nil {
		riskFailure(w, err)
		return
	}
	enabled, err := enabledRiskOperations(r, tx, project, in.InvokingMethod)
	if err != nil {
		internalError(w, err)
		return
	}
	if len(enabled) == 0 {
		riskResponse(w, 200, nil, "此操作在当前环境无需审批", true)
		return
	}
	args := []any{actor.ID, project, pq.Array(enabled), in.ObjectList[0]}
	const available = `FROM liveops_operation_risk_orders WHERE requester=$1 AND project_id=$2 AND operation=ANY($3::text[]) AND resource=$4
 AND status='approved' AND consumed_at IS NULL AND expires_at>clock_timestamp()`
	orders, err := projectRows(r.Context(), tx, `SELECT id AS "processNumber",rule_id AS "ruleId",reason,expires_at AS "flowNumberEndTime" `+
		available+` ORDER BY created_at DESC,id LIMIT 100`, args...)
	if err != nil {
		internalError(w, err)
		return
	}
	rules, err := projectRows(r.Context(), tx, `SELECT DISTINCT rule_id AS "ruleId",'本地审批' AS "ruleCnName",
 'Local approval' AS "ruleEnName",'本地审批' AS "cnName",'Local approval' AS "enName" `+available+` ORDER BY "ruleId"`, args...)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		internalError(w, err)
		return
	}
	reminder := `["当前环境已开启本地风控审批，请选择已批准的本地审批单并确认提交。"]`
	if len(orders) == 0 {
		reminder = `["当前环境已开启本地风控审批，当前账号暂无可用批准单，请先提交申请并等待其他管理员批准。"]`
	}
	s.riskCookie(w, "orc-api-code", in.InvokingMethod)
	riskResponse(w, 200, portalInput{"operation": in.InvokingMethod, "orders": orders,
		"attributes": portalInput{"enableRegistry": 1, "record": 1, "registryVO": portalInput{"value": reminder}, "dataObject": portalInput{
			"flowInfo": rules, "batchCheckInfo": portalInput{"result": "Success", "messageCn": "当前操作需本地审批", "messageEn": "Local approval required"},
			"policyLabel": []int{}, "isValidateObject": 1, "isType": 1,
		}},
	}, "", false)
}

func (s *Server) riskCheckNumber(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	var body riskEnvelope
	if !decodeRiskEnvelope(w, r, &body) {
		return
	}
	in := body.Data.Attributes
	api, apiErr := r.Cookie("orc-api-code")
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
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = riskProjectSession(r, tx, actor.ID, project, "operator"); err != nil {
		riskFailure(w, err)
		return
	}
	enabled, err := enabledRiskOperations(r, tx, project, api.Value)
	if err != nil {
		internalError(w, err)
		return
	}
	if len(enabled) == 0 {
		riskResponse(w, 403, nil, "此操作在当前环境未启用风控审批", false)
		return
	}
	var order string
	err = tx.QueryRowContext(r.Context(), `SELECT id FROM liveops_operation_risk_orders
 WHERE id=$1 AND project_id=$2 AND requester=$3 AND operation=ANY($4::text[]) AND resource=$5 AND rule_id=$6 AND status='approved'
 AND consumed_at IS NULL AND expires_at>clock_timestamp() FOR UPDATE`,
		in.ProcessNumber, project, actor.ID, pq.Array(enabled), in.ResourcesObjects[0], rule).Scan(&order)
	if errors.Is(err, sql.ErrNoRows) {
		riskResponse(w, 403, nil, "申请未批准、已过期，或与当前操作不匹配", false)
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	session, _ := r.Cookie(sessionCookieName)
	token := uid() + uid()
	var until time.Time
	err = tx.QueryRowContext(r.Context(), `INSERT INTO liveops_operation_risk_grants(token_hash,order_id,session_hash,expires_at)
 SELECT $1,id,$2,LEAST(expires_at,clock_timestamp()+interval '2 minutes') FROM liveops_operation_risk_orders WHERE id=$3
 ON CONFLICT(order_id) DO UPDATE SET token_hash=excluded.token_hash,session_hash=excluded.session_hash,expires_at=excluded.expires_at
 WHERE liveops_operation_risk_grants.expires_at<=clock_timestamp() RETURNING expires_at`,
		tokenDigest(token), tokenDigest(session.Value), order).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		riskResponse(w, 409, nil, "已签发一份有效风控凭据", false)
		return
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		internalError(w, err)
		return
	}
	s.riskCookie(w, "x-orc-token", token)
	w.Header().Set("X-ORC-Token", token)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, portalInput{"data": "Success", "meta": portalInput{
		"escape": false, "workOrderInfo": portalInput{"flowNumberEndTime": until},
	}})
}

const riskPolicyAdvisoryKey = `hashtextextended($1 || '/' || $2, 905136250)`

func riskPolicy(r *http.Request, tx *sql.Tx, project, operation string) (bool, error) {
	return readRiskPolicy(r.Context(), tx, project, operation)
}

func readRiskPolicy(ctx context.Context, tx *sql.Tx, project, operation string) (bool, error) {
	// A shared lock also covers the first policy insertion for this operation.
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock_shared("+riskPolicyAdvisoryKey+")", project, operation); err != nil {
		return false, err
	}
	var enabled bool
	err := tx.QueryRowContext(ctx, `SELECT enabled FROM liveops_operation_risk_policies
 WHERE project_id=$1 AND operation=$2 FOR SHARE`, project, operation).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return enabled, err
}

func (s *Server) setRiskPolicy(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	project, op := r.PathValue("project"), r.PathValue("operation")
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &body) {
		return
	}
	op = canonicalRiskOperation(op)
	if op == "" || (op == riskClearInstallation && project != s.legacyProject()) || body.Enabled == nil {
		fail(w, 422, "风控策略无效")
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = riskProjectSession(r, tx, actor.ID, project, "admin"); err != nil {
		changeHTTP(w, err)
		return
	}
	if _, err = tx.ExecContext(r.Context(), "SELECT pg_advisory_xact_lock("+riskPolicyAdvisoryKey+")", project, op); err != nil {
		internalError(w, err)
		return
	}
	_, err = tx.ExecContext(r.Context(), `INSERT INTO liveops_operation_risk_policies(project_id,operation,enabled,updated_by) VALUES($1,$2,$3,$4)
 ON CONFLICT(project_id,operation) DO UPDATE SET enabled=excluded.enabled,updated_by=excluded.updated_by,updated_at=clock_timestamp()`,
		project, op, *body.Enabled, actor.ID)
	if err == nil {
		err = accountEvent(r.Context(), tx, actor.ID, actor.ID, "operation.risk.policy."+project+"."+op+"."+strconv.FormatBool(*body.Enabled))
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 200, portalInput{"operation": op, "enabled": *body.Enabled})
}

func checkOperationRisk(r *http.Request, tx *sql.Tx, actor, project, operation, resource string) error {
	_, err := consumeOperationRisk(r, tx, actor, project, operation, resource)
	return err
}

func consumeOperationRisk(r *http.Request, tx *sql.Tx, actor, project, operation, resource string) (string, error) {
	enabled, err := riskPolicy(r, tx, project, operation)
	if err != nil || !enabled {
		return "", err
	}
	api, apiErr := r.Cookie("orc-api-code")
	session, sessionErr := r.Cookie(sessionCookieName)
	token := r.Header.Get("X-ORC-Token")
	if token == "" {
		if cookie, e := r.Cookie("x-orc-token"); e == nil {
			token = cookie.Value
		}
	}
	number := r.Header.Get("fourNum")
	rule, ruleErr := strconv.Atoi(r.Header.Get("fourNumType"))
	if apiErr != nil || !slices.Contains(riskOperations(api.Value), operation) || sessionErr != nil || !riskReference.MatchString(token) ||
		!riskReference.MatchString(number) || ruleErr != nil || rule < 0 || rule > 2147483647 {
		return "", &releaseError{403, "此操作需要已批准的风控编号和有效凭据"}
	}
	var consumed string
	err = tx.QueryRowContext(r.Context(), `UPDATE liveops_operation_risk_orders o SET consumed_at=clock_timestamp()
 FROM liveops_operation_risk_grants g WHERE g.token_hash=$1 AND g.session_hash=$2 AND g.expires_at>clock_timestamp()
 AND o.id=g.order_id AND o.id=$3 AND o.project_id=$4 AND o.requester=$5 AND o.operation=$6 AND o.resource=$7
 AND o.rule_id=$8 AND o.status='approved' AND o.expires_at>clock_timestamp() AND o.consumed_at IS NULL RETURNING o.id`,
		tokenDigest(token), tokenDigest(session.Value), number, project, actor, operation, resource, rule).Scan(&consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &releaseError{403, "风控凭据无效、已过期或已使用"}
	}
	return consumed, err
}
