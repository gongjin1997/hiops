package approval

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/store"
)

const riskOrderPath = "/operation-risk"

var riskReference = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

type RiskOrderInput struct {
	Operation string `json:"operation"`
	Resource  string `json:"resource"`
	RuleID    int    `json:"ruleId"`
	Reason    string `json:"reason"`
}

type RiskDecision struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func (s *Service) registerRiskOrders(m *http.ServeMux) {
	s.registerEnvAlias(m, "PUT", riskOrderPath+"/policy/{operation}", iam.PermEnvPolicyWrite, nil, s.setRiskPolicy)
	s.registerEnvAlias(m, "GET", riskOrderPath, "", []string{iam.PermApprovalRequestCreate, iam.PermApprovalRequestDecide}, s.listRiskOrders)
	s.registerEnvAlias(m, "POST", riskOrderPath, iam.PermApprovalRequestCreate, nil, s.requestRiskOrder)
	s.registerEnvAlias(m, "POST", riskOrderPath+"/{order}/decision", iam.PermApprovalRequestDecide, nil, s.decideRiskOrder)
}

func (s *Service) requestRiskOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var input RiskOrderInput
	if !httpx.Decode(w, r, &input) {
		return
	}
	input.Reason = strings.TrimSpace(input.Reason)
	input.Operation = canonicalRiskOperation(input.Operation)
	if input.Operation == "" || (input.Operation == RiskClearInstallation && r.PathValue("project") != s.LegacyProject) || !riskReference.MatchString(input.Resource) ||
		input.RuleID < 0 || input.RuleID > 2147483647 || input.Reason == "" || len(input.Reason) > 500 {
		httpx.Fail(w, 422, "风控申请信息无效")
		return
	}
	project := r.PathValue("project")
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = s.riskProjectSession(r, tx, actor.ID, project, "operator"); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	id := store.UID()
	_, err = tx.ExecContext(r.Context(), `INSERT INTO `+store.LegacyTablePrefix+`operation_risk_orders
 (id,project_id,requester,operation,resource,rule_id,reason,expires_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,clock_timestamp()+interval '24 hours')`,
		id, project, actor.ID, input.Operation, input.Resource, input.RuleID, input.Reason)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 201, httpx.PortalInput{"processNumber": id, "status": "pending"})
}

func (s *Service) listRiskOrders(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	role, err := s.riskProjectSession(r, tx, actor.ID, project, "operator")
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	orders, err := store.ProjectRows(r.Context(), tx, `SELECT id AS "processNumber",operation,resource,rule_id AS "ruleId",requester,reason,
 status,decided_by AS "decidedBy",decision_reason AS "decisionReason",decided_at AS "decidedAt",expires_at AS "expiresAt",
 consumed_at AS "consumedAt",created_at AS "createdAt" FROM `+store.LegacyTablePrefix+`operation_risk_orders
 WHERE project_id=$1 AND ($2 OR requester=$3) ORDER BY created_at DESC,id LIMIT 200`, project, role == "admin", actor.ID)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, httpx.PortalInput{"orders": orders})
}

func (s *Service) decideRiskOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	var input RiskDecision
	if !httpx.Decode(w, r, &input) {
		return
	}
	input.Reason = strings.TrimSpace(input.Reason)
	if (input.Status != "approved" && input.Status != "rejected" && input.Status != "revoked") || input.Reason == "" || len(input.Reason) > 500 {
		httpx.Fail(w, 422, "风控审批决定无效")
		return
	}
	project, order := r.PathValue("project"), r.PathValue("order")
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
	var id string
	err = tx.QueryRowContext(r.Context(), `UPDATE `+store.LegacyTablePrefix+`operation_risk_orders
 SET status=$1,decided_by=$2,decision_reason=$3,decided_at=clock_timestamp()
 WHERE project_id=$4 AND id=$5 AND requester<>$2 AND expires_at>clock_timestamp() AND consumed_at IS NULL
 AND ((status='pending' AND $1 IN ('approved','rejected')) OR (status='approved' AND $1='revoked')) RETURNING id`,
		input.Status, actor.ID, input.Reason, project, order).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 409, "审批状态已变更，或当前账号不能审批此申请")
		return
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, httpx.PortalInput{"processNumber": id, "status": input.Status})
}

// RiskProjectSession verifies and locks the local session and project membership in tx.
func RiskProjectSession(r *http.Request, tx *sql.Tx, lockLocalSession func(*http.Request, *sql.Tx, string, bool) (string, bool, error), actor, project, minRole string) (string, error) {
	if _, _, err := lockLocalSession(r, tx, actor, false); err != nil {
		return "", err
	}
	var role string
	err := tx.QueryRowContext(r.Context(), "SELECT role FROM memberships WHERE project_id=$1 AND user_id=$2 FOR SHARE",
		project, actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(r.Context(), `
SELECT CASE WHEN b.scope_type='environment' THEN
  CASE r.code WHEN 'env_admin' THEN 'admin' WHEN 'env_operator' THEN 'operator' WHEN 'env_auditor' THEN 'auditor' ELSE 'viewer' END
 ELSE 'viewer' END AS eff_role
FROM iam_bindings b
JOIN iam_roles r ON r.id=b.role_id
WHERE b.scope_env_id=$1 AND b.scope_type IN ('environment','application','resource')
  AND ((b.subject_type='user' AND b.subject_id=$2)
    OR (b.subject_type='group' AND b.subject_id IN (SELECT group_id FROM iam_group_members WHERE user_id=$2)))
ORDER BY CASE WHEN b.scope_type='environment' AND r.code='env_admin' THEN 3
  WHEN b.scope_type='environment' AND r.code='env_operator' THEN 2
  WHEN b.scope_type='environment' AND r.code='env_auditor' THEN 1
  ELSE 0 END DESC LIMIT 1`, project, actor).Scan(&role)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", &httpx.ReleaseError{Status: 404, Message: "环境不存在"}
	}
	if err != nil {
		return "", err
	}
	if store.RoleRanks[role] < store.RoleRanks[minRole] {
		return "", &httpx.ReleaseError{Status: 403, Message: "当前角色无此操作权限"}
	}
	return role, nil
}

func (s *Service) riskProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	return RiskProjectSession(r, tx, s.LockLocalSession, actor, project, minRole)
}
