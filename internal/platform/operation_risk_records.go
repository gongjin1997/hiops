package platform

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

const riskOrderPath = "/operation-risk"

var riskReference = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

type riskOrderInput struct {
	Operation string `json:"operation"`
	Resource  string `json:"resource"`
	RuleID    int    `json:"ruleId"`
	Reason    string `json:"reason"`
}

type riskDecision struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func (s *Server) registerRiskOrders(m *http.ServeMux) {
	registerEnvironmentAlias(m, "PUT", riskOrderPath+"/policy/{operation}", s.setRiskPolicy)
	registerEnvironmentAlias(m, "GET", riskOrderPath, s.listRiskOrders)
	registerEnvironmentAlias(m, "POST", riskOrderPath, s.requestRiskOrder)
	registerEnvironmentAlias(m, "POST", riskOrderPath+"/{order}/decision", s.decideRiskOrder)
}

func (s *Server) requestRiskOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	var input riskOrderInput
	if !decode(w, r, &input) {
		return
	}
	input.Reason = strings.TrimSpace(input.Reason)
	input.Operation = canonicalRiskOperation(input.Operation)
	if input.Operation == "" || (input.Operation == riskClearInstallation && r.PathValue("project") != s.legacyProject()) || !riskReference.MatchString(input.Resource) ||
		input.RuleID < 0 || input.RuleID > 2147483647 || input.Reason == "" || len(input.Reason) > 500 {
		fail(w, 422, "风控申请信息无效")
		return
	}
	project := r.PathValue("project")
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = riskProjectSession(r, tx, actor.ID, project, "operator"); err != nil {
		changeHTTP(w, err)
		return
	}
	id := uid()
	_, err = tx.ExecContext(r.Context(), `INSERT INTO liveops_operation_risk_orders
 (id,project_id,requester,operation,resource,rule_id,reason,expires_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,clock_timestamp()+interval '24 hours')`,
		id, project, actor.ID, input.Operation, input.Resource, input.RuleID, input.Reason)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 201, portalInput{"processNumber": id, "status": "pending"})
}

func (s *Server) listRiskOrders(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	role, err := riskProjectSession(r, tx, actor.ID, project, "operator")
	if err != nil {
		changeHTTP(w, err)
		return
	}
	orders, err := projectRows(r.Context(), tx, `SELECT id AS "processNumber",operation,resource,rule_id AS "ruleId",requester,reason,
 status,decided_by AS "decidedBy",decision_reason AS "decisionReason",decided_at AS "decidedAt",expires_at AS "expiresAt",
 consumed_at AS "consumedAt",created_at AS "createdAt" FROM liveops_operation_risk_orders
 WHERE project_id=$1 AND ($2 OR requester=$3) ORDER BY created_at DESC,id LIMIT 200`, project, role == "admin", actor.ID)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 200, portalInput{"orders": orders})
}

func (s *Server) decideRiskOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	var input riskDecision
	if !decode(w, r, &input) {
		return
	}
	input.Reason = strings.TrimSpace(input.Reason)
	if (input.Status != "approved" && input.Status != "rejected" && input.Status != "revoked") || input.Reason == "" || len(input.Reason) > 500 {
		fail(w, 422, "风控审批决定无效")
		return
	}
	project, order := r.PathValue("project"), r.PathValue("order")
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
	var id string
	err = tx.QueryRowContext(r.Context(), `UPDATE liveops_operation_risk_orders
 SET status=$1,decided_by=$2,decision_reason=$3,decided_at=clock_timestamp()
 WHERE project_id=$4 AND id=$5 AND requester<>$2 AND expires_at>clock_timestamp() AND consumed_at IS NULL
 AND ((status='pending' AND $1 IN ('approved','rejected')) OR (status='approved' AND $1='revoked')) RETURNING id`,
		input.Status, actor.ID, input.Reason, project, order).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 409, "审批状态已变更，或当前账号不能审批此申请")
		return
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 200, portalInput{"processNumber": id, "status": input.Status})
}

// Use the membership locked in the same transaction as the risk operation.
func riskProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	if _, _, err := lockLocalSession(r, tx, actor, false); err != nil {
		return "", err
	}
	var role string
	err := tx.QueryRowContext(r.Context(), "SELECT role FROM memberships WHERE project_id=$1 AND user_id=$2 FOR SHARE",
		project, actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &releaseError{404, "环境不存在"}
	}
	if err != nil {
		return "", err
	}
	if ranks[role] < ranks[minRole] {
		return "", &releaseError{403, "当前角色无此操作权限"}
	}
	return role, nil
}
