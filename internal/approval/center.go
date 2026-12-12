package approval

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "approval_center",
		Schemas: map[string]any{
			"ApprovalItem": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"type":           map[string]any{"type": "string"},
					"id":             map[string]any{"type": "string"},
					"title":          map[string]any{"type": "string"},
					"summary":        map[string]any{"type": "string"},
					"status":         map[string]any{"type": "string"},
					"canDecide":      map[string]any{"type": "boolean"},
					"planKind":       map[string]any{"type": "string"},
					"planRef":        map[string]any{"type": "string"},
					"planDigest":     map[string]any{"type": "string"},
					"approvedDigest": map[string]any{"type": "string"},
					"planImmutable":  map[string]any{"type": "boolean"},
					"planSummary":    map[string]any{"type": "object"},
				},
			},
		},
	})
}

const (
	RiskCollectFile    = "file.collect"
	RiskTemplateScript = "template.script"
	RiskStackCommand   = "stack.command"

	ApprovalTypeRisk            = "operation_risk"
	ApprovalTypeChange          = "change"
	ApprovalTypeCheckpoint      = "checkpoint"
	ApprovalTypeResourceRequest = "resource_request"
)

// AllHighRiskOperations lists the 6 high-risk operations governed by approval policies (方案 7.3).
var AllHighRiskOperations = []struct {
	Code        string `json:"code"`
	LegacyCode  string `json:"legacyCode"`
	Label       string `json:"label"`
	Description string `json:"description"`
}{
	{Code: "file.dispatch", LegacyCode: RiskSendFile, Label: "文件分发", Description: "向目标主机批量分发文件"},
	{Code: "file.collect", LegacyCode: RiskPushFile, Label: "文件收集", Description: "从目标主机批量拉取收集文件"},
	{Code: "command.run", LegacyCode: RiskRunScript, Label: "命令执行", Description: "在目标主机执行运维脚本或命令"},
	{Code: "template.script", LegacyCode: RiskTemplateScript, Label: "模板脚本步骤", Description: "部署模板或交付工程中的脚本执行步骤"},
	{Code: "stack.command", LegacyCode: RiskStackCommand, Label: "堆栈运维命令", Description: "部署堆栈上执行的运维命令"},
	{Code: RiskClearInstallation, LegacyCode: RiskClearInstallation, Label: "清理安装历史", Description: "清理平台历史安装记录"},
}

// CenterSchema adds approval_policies, approval_notification_channels, and approval_notifications,
// and refines the high-risk order CHECK constraint so applicants can revoke their own pending/approved
// unconsumed orders while approved/rejected decisions strictly enforce separation of duties (Migration v108).
const CenterSchema = `
CREATE TABLE IF NOT EXISTS approval_policies(
 project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 operation text NOT NULL,
 enabled boolean NOT NULL DEFAULT false,
 ttl_hours integer NOT NULL DEFAULT 24 CHECK (ttl_hours >= 1 AND ttl_hours <= 168),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(project_id, operation)
);

CREATE TABLE IF NOT EXISTS approval_notification_channels(
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 kind text NOT NULL CHECK (kind IN ('in_app','webhook','email')),
 name text NOT NULL DEFAULT '',
 target text NOT NULL DEFAULT '',
 enabled boolean NOT NULL DEFAULT true,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS approval_notif_channels_env ON approval_notification_channels(project_id, enabled);

CREATE TABLE IF NOT EXISTS approval_notifications(
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 approval_type text NOT NULL CHECK (approval_type IN ('operation_risk','change','checkpoint','resource_request')),
 approval_id text NOT NULL,
 recipient_id text NOT NULL DEFAULT '',
 event text NOT NULL,
 title text NOT NULL,
 message text NOT NULL DEFAULT '',
 read_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS approval_notifications_inbox ON approval_notifications(project_id, recipient_id, read_at, created_at DESC);

DO $$
DECLARE c record;
BEGIN
 FOR c IN
  SELECT conname FROM pg_constraint
  WHERE conrelid = '` + store.LegacyTablePrefix + `operation_risk_orders'::regclass
    AND contype = 'c'
    AND pg_get_constraintdef(oid) LIKE '%decided_by <> requester%'
 LOOP
  EXECUTE format('ALTER TABLE ` + store.LegacyTablePrefix + `operation_risk_orders DROP CONSTRAINT %I', c.conname);
 END LOOP;
END $$;

ALTER TABLE ` + store.LegacyTablePrefix + `operation_risk_orders
 DROP CONSTRAINT IF EXISTS hiops_risk_orders_sod_check;
ALTER TABLE ` + store.LegacyTablePrefix + `operation_risk_orders
 ADD CONSTRAINT hiops_risk_orders_sod_check
 CHECK (decided_by IS NULL OR status = 'revoked' OR decided_by <> requester);
`

// ApprovalItem is the unified view returned by the Approval Center across all 4 approval domains (方案 6.11).
type ApprovalItem struct {
	Type           string          `json:"type"`
	ID             string          `json:"id"`
	Title          string          `json:"title"`
	Summary        string          `json:"summary"`
	Target         string          `json:"target"`
	Operation      string          `json:"operation,omitempty"`
	Status         string          `json:"status"`
	RawStatus      string          `json:"rawStatus"`
	ActionNeeded   string          `json:"actionNeeded"` // "decide", "accept", "none"
	CanDecide      bool            `json:"canDecide"`
	CanRevoke      bool            `json:"canRevoke"`
	Requester      string          `json:"requester"`
	RequesterName  string          `json:"requesterName"`
	Reason         string          `json:"reason"`
	DecidedBy      string          `json:"decidedBy,omitempty"`
	DecisionReason string          `json:"decisionReason,omitempty"`
	DecidedAt      *time.Time      `json:"decidedAt,omitempty"`
	ExpiresAt      *time.Time      `json:"expiresAt,omitempty"`
	ConsumedAt     *time.Time      `json:"consumedAt,omitempty"`
	Revision       int             `json:"revision,omitempty"`
	PlanKind       string          `json:"planKind,omitempty"`
	PlanRef        string          `json:"planRef,omitempty"`
	PlanDigest     string          `json:"planDigest,omitempty"`
	ApprovedDigest string          `json:"approvedDigest,omitempty"`
	PlanImmutable  bool            `json:"planImmutable,omitempty"`
	PlanSummary    json.RawMessage `json:"planSummary,omitempty"`
	CreatedAt      time.Time       `json:"createdAt"`
	UpdatedAt      time.Time       `json:"updatedAt"`
}

type ApprovalPolicyView struct {
	Operation   string     `json:"operation"`
	LegacyCode  string     `json:"legacyCode"`
	Label       string     `json:"label"`
	Description string     `json:"description"`
	Enabled     bool       `json:"enabled"`
	TTLHours    int        `json:"ttlHours"`
	UpdatedBy   string     `json:"updatedBy,omitempty"`
	UpdatedAt   *time.Time `json:"updatedAt,omitempty"`
}

type ApprovalNotificationView struct {
	ID           string     `json:"id"`
	ApprovalType string     `json:"approvalType"`
	ApprovalID   string     `json:"approvalId"`
	RecipientID  string     `json:"recipientId"`
	Event        string     `json:"event"`
	Title        string     `json:"title"`
	Message      string     `json:"message"`
	ReadAt       *time.Time `json:"readAt,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
}

type ApprovalChannelView struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	Name            string `json:"name"`
	Target          string `json:"target"`
	Enabled         bool   `json:"enabled"`
	HasSecret       bool   `json:"hasSecret,omitempty"`
	Secret          string `json:"secret,omitempty"`
	GeneratedSecret string `json:"generatedSecret,omitempty"`
}

func (s *Service) registerApprovalCenterRoutes(m *http.ServeMux) {
	readCreateOrDecide := []string{perm.PermApprovalRequestCreate, perm.PermApprovalRequestDecide}
	decideActions := []string{perm.PermApprovalRequestDecide, perm.PermReleaseChangeAccept, perm.PermApprovalRequestCreate}

	s.registerEnvAlias(m, "GET", "/approvals", "", readCreateOrDecide, s.handleListApprovals)
	s.registerEnvAlias(m, "GET", "/approvals/summary", "", readCreateOrDecide, s.handleApprovalSummary)
	s.registerEnvAlias(m, "POST", "/approvals/operation-risk", perm.PermApprovalRequestCreate, nil, s.handleCreateRiskApproval)
	s.registerEnvAlias(m, "GET", "/approvals/notifications", "", readCreateOrDecide, s.handleListApprovalNotifications)
	s.registerEnvAlias(m, "POST", "/approvals/notifications/{id}/read", "", readCreateOrDecide, s.handleMarkNotificationRead)
	s.registerEnvAlias(m, "GET", "/approvals/{type}/{id}", "", readCreateOrDecide, s.handleGetApprovalDetail)
	s.registerEnvAlias(m, "POST", "/approvals/{type}/{id}/decision", "", decideActions, s.handleApprovalDecision)

	s.registerEnvAlias(m, "GET", "/approval-policies", perm.PermEnvSettingsRead, nil, s.handleListApprovalPolicies)
	s.registerEnvAlias(m, "PUT", "/approval-policies/{operation}", perm.PermEnvPolicyWrite, nil, s.handleUpdateApprovalPolicy)
	s.registerEnvAlias(m, "GET", "/approval-channels", perm.PermEnvSettingsRead, nil, s.handleListApprovalChannels)
	s.registerEnvAlias(m, "PUT", "/approval-channels", perm.PermEnvPolicyWrite, nil, s.handleSaveApprovalChannels)
	s.registerEnvAlias(m, "GET", "/approval-channels/deliveries", "", []string{perm.PermEnvSettingsRead, perm.PermApprovalRequestDecide}, s.handleListWebhookDeliveries)
}

func normalizeHighRiskOp(op string) (canonical, legacy string) {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "file.dispatch", RiskSendFile, "sendfile":
		return "file.dispatch", RiskSendFile
	case RiskCollectFile, RiskPushFile, "pushfile", "basicom.collectfile":
		return RiskCollectFile, RiskPushFile
	case "command.run", RiskRunScript, "runscript":
		return "command.run", RiskRunScript
	case RiskTemplateScript:
		return RiskTemplateScript, RiskTemplateScript
	case RiskStackCommand:
		return RiskStackCommand, RiskStackCommand
	case RiskClearInstallation:
		return RiskClearInstallation, RiskClearInstallation
	default:
		return "", ""
	}
}

// HighRiskApprovalRequiredTx reports whether operation requires approval in project (方案 7.3).
func HighRiskApprovalRequiredTx(ctx context.Context, tx *sql.Tx, project, operation string) (bool, int, error) {
	canon, leg := normalizeHighRiskOp(operation)
	if canon == "" {
		return false, 24, nil
	}
	var enabled bool
	var ttl int
	err := tx.QueryRowContext(ctx, `
SELECT enabled, ttl_hours FROM approval_policies
WHERE project_id=$1 AND operation IN ($2,$3)
ORDER BY (operation=$2) DESC LIMIT 1`, project, canon, leg).Scan(&enabled, &ttl)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 24, nil
	}
	if err != nil {
		return false, 24, err
	}
	return enabled, ttl, nil
}

// CheckAndConsumeHighRiskOrderTx verifies high-risk policy for operation in project; if enabled,
// atomically consumes one valid, unexpired, approved order belonging to actorID (方案 6.7/7.3).
func CheckAndConsumeHighRiskOrderTx(ctx context.Context, tx *sql.Tx, project, actorID, operation, resource, orderID string) (string, error) {
	required, _, err := HighRiskApprovalRequiredTx(ctx, tx, project, operation)
	if err != nil {
		return "", err
	}
	if !required {
		return "", nil
	}
	canon, leg := normalizeHighRiskOp(operation)
	orderID = strings.TrimSpace(orderID)
	if orderID == "" {
		return "", &httpx.ReleaseError{Status: http.StatusForbidden, Message: "当前环境已开启高危操作审批，请先提交审批并选择已获批准的申请单"}
	}
	var consumed string
	err = tx.QueryRowContext(ctx, `
UPDATE approval_risk_orders
SET consumed_at=clock_timestamp()
WHERE project_id=$1 AND id=$2 AND requester=$3
  AND operation IN ($4,$5)
  AND ($6='' OR resource=$6)
  AND status='approved' AND consumed_at IS NULL AND expires_at > clock_timestamp()
RETURNING id`, project, orderID, actorID, canon, leg, strings.TrimSpace(resource)).Scan(&consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &httpx.ReleaseError{Status: http.StatusForbidden, Message: "所选高危操作审批单不存在、未批准、已过期、已被核销或与当前操作/申请人不匹配"}
	}
	return consumed, err
}

func (s *Service) canActorDecide(ctx context.Context, userID, envID string) bool {
	dec, err := iam.Evaluate(ctx, s.DB, iam.AuthzRequest{
		SubjectType: perm.SubjectUser,
		SubjectID:   userID,
		Permission:  perm.PermApprovalRequestDecide,
		ScopeType:   perm.ScopeEnvironment,
		EnvID:       envID,
	})
	return err == nil && dec.Allowed
}

func (s *Service) canActorAcceptChange(ctx context.Context, userID, envID string) bool {
	dec, err := iam.Evaluate(ctx, s.DB, iam.AuthzRequest{
		SubjectType: perm.SubjectUser,
		SubjectID:   userID,
		Permission:  perm.PermReleaseChangeAccept,
		ScopeType:   perm.ScopeEnvironment,
		EnvID:       envID,
	})
	return err == nil && dec.Allowed
}

func (s *Service) loadAllApprovals(ctx context.Context, project, actorID string, canDecide, canAccept bool) ([]ApprovalItem, error) {
	items := []ApprovalItem{}
	now := time.Now()

	// 1. High-risk operations
	rRows, err := s.DB.QueryContext(ctx, `
SELECT o.id, o.operation, o.resource, o.requester, COALESCE(u.name, o.requester), o.reason,
 o.status, COALESCE(o.decided_by,''), COALESCE(o.decision_reason,''), o.decided_at,
 o.expires_at, o.consumed_at, o.created_at
FROM approval_risk_orders o
LEFT JOIN iam_users u ON u.id=o.requester
WHERE o.project_id=$1
ORDER BY o.created_at DESC, o.id LIMIT 300`, project)
	if err != nil {
		return nil, err
	}
	for rRows.Next() {
		var it ApprovalItem
		var op, res, rawStatus string
		var decidedAt, consumedAt sql.NullTime
		var expiresAt time.Time
		if err := rRows.Scan(&it.ID, &op, &res, &it.Requester, &it.RequesterName, &it.Reason,
			&rawStatus, &it.DecidedBy, &it.DecisionReason, &decidedAt, &expiresAt, &consumedAt, &it.CreatedAt); err != nil {
			rRows.Close()
			return nil, err
		}
		it.Type = ApprovalTypeRisk
		it.Operation = op
		it.Title = "高危操作：" + riskOperationLabel(op)
		it.Summary = res
		it.Target = res
		it.RawStatus = rawStatus
		it.UpdatedAt = it.CreatedAt
		exp := expiresAt
		it.ExpiresAt = &exp
		if decidedAt.Valid {
			t := decidedAt.Time
			it.DecidedAt = &t
			it.UpdatedAt = t
		}
		if consumedAt.Valid {
			t := consumedAt.Time
			it.ConsumedAt = &t
		}
		switch rawStatus {
		case "pending":
			if !expiresAt.After(now) {
				it.Status = "expired"
				it.ActionNeeded = "none"
			} else {
				it.Status = "pending"
				it.ActionNeeded = "decide"
				it.CanDecide = canDecide && actorID != it.Requester
				it.CanRevoke = actorID == it.Requester
			}
		case "approved":
			if !consumedAt.Valid && !expiresAt.After(now) {
				it.Status = "expired"
			} else {
				it.Status = "approved"
				it.CanRevoke = !consumedAt.Valid && (actorID == it.Requester || (canDecide && actorID != it.Requester))
			}
			it.ActionNeeded = "none"
		case "rejected":
			it.Status = "rejected"
			it.ActionNeeded = "none"
		case "revoked":
			it.Status = "revoked"
			it.ActionNeeded = "none"
		}
		items = append(items, it)
	}
	if err := rRows.Err(); err != nil {
		rRows.Close()
		return nil, err
	}
	if err := rRows.Close(); err != nil {
		return nil, err
	}

	// 2. Changes & Plan Approval Envelopes (submitted -> approve/reject; review -> accept; P5-13 / Issue 38)
	cRows, err := s.DB.QueryContext(ctx, `
SELECT p.id, p.requester, COALESCE(u.name, p.requester), p.state, p.revision,
 COALESCE(p.spec->>'name',''), COALESCE(p.spec->>'application',''), COALESCE(p.spec->>'environment',''),
 COALESCE(p.spec->>'rationale',''), p.created_at, p.updated_at,
 COALESCE((SELECT actor FROM release_change_decisions d WHERE d.plan_id=p.id AND d.action IN ('approve','reject','accept') ORDER BY d.revision DESC LIMIT 1),''),
 COALESCE((SELECT reason FROM release_change_decisions d WHERE d.plan_id=p.id AND d.action IN ('approve','reject','accept') ORDER BY d.revision DESC LIMIT 1),''),
 (SELECT created_at FROM release_change_decisions d WHERE d.plan_id=p.id AND d.action IN ('approve','reject','accept') ORDER BY d.revision DESC LIMIT 1),
 COALESCE(p.plan_kind,''), COALESCE(p.plan_ref,''), COALESCE(p.plan_digest,''), COALESCE(p.approved_digest,''), COALESCE(p.plan_summary,'{}'::jsonb)
FROM release_change_plans p
LEFT JOIN iam_users u ON u.id=p.requester
WHERE p.project_id=$1
ORDER BY p.updated_at DESC, p.id LIMIT 300`, project)
	if err != nil {
		return nil, err
	}
	for cRows.Next() {
		var it ApprovalItem
		var name, app, env, rawState string
		var decidedAt sql.NullTime
		var planSummaryRaw []byte
		if err := cRows.Scan(&it.ID, &it.Requester, &it.RequesterName, &rawState, &it.Revision,
			&name, &app, &env, &it.Reason, &it.CreatedAt, &it.UpdatedAt, &it.DecidedBy, &it.DecisionReason, &decidedAt,
			&it.PlanKind, &it.PlanRef, &it.PlanDigest, &it.ApprovedDigest, &planSummaryRaw); err != nil {
			cRows.Close()
			return nil, err
		}
		it.Type = ApprovalTypeChange
		if it.PlanKind != "" {
			it.Title = "计划审批（" + approvalPlanKindLabel(it.PlanKind) + "）：" + name
			shortDig := it.PlanDigest
			if len(shortDig) > 12 {
				shortDig = shortDig[:12]
			}
			it.Summary = approvalPlanKindLabel(it.PlanKind) + " · " + it.PlanRef
			if shortDig != "" {
				it.Summary += " · 摘要 " + shortDig
			}
		} else {
			it.Title = "变更单：" + name
			it.Summary = app + " / " + env
		}
		if len(planSummaryRaw) > 0 && string(planSummaryRaw) != "{}" {
			it.PlanSummary = json.RawMessage(planSummaryRaw)
		}
		it.Target = app
		if it.Target == "" {
			it.Target = it.PlanRef
		}
		it.RawStatus = rawState
		if decidedAt.Valid {
			t := decidedAt.Time
			it.DecidedAt = &t
		}
		switch rawState {
		case "submitted":
			it.Status = "pending"
			it.ActionNeeded = "decide"
			it.CanDecide = canDecide && actorID != it.Requester
		case "review":
			it.Status = "pending"
			it.ActionNeeded = "accept"
			it.CanDecide = canAccept && actorID != it.Requester
			it.PlanImmutable = true
		case "approved", "running", "paused", "accepted":
			it.Status = "approved"
			it.ActionNeeded = "none"
			it.PlanImmutable = true
		case "rejected", "failed":
			it.Status = "rejected"
			it.ActionNeeded = "none"
		case "cancelled":
			it.Status = "revoked"
			it.ActionNeeded = "none"
		}
		items = append(items, it)
	}
	if err := cRows.Err(); err != nil {
		cRows.Close()
		return nil, err
	}
	if err := cRows.Close(); err != nil {
		return nil, err
	}
	// Enrich delivery_plan approval items with live plan item breakdown when plan_summary is empty.
	for i := range items {
		if items[i].Type == ApprovalTypeChange && items[i].PlanKind == "delivery_plan" && items[i].PlanRef != "" && len(items[i].PlanSummary) == 0 {
			if summary := s.loadDeliveryPlanSummary(ctx, project, items[i].PlanRef); len(summary) > 0 {
				items[i].PlanSummary = summary
			}
		}
	}

	// 3. Workflow checkpoints (flow_steps WHERE kind='checkpoint')
	fRows, err := s.DB.QueryContext(ctx, `
SELECT s.run_id, s.key, s.state, s.reason, r.owner_id, COALESCE(u.name, r.owner_id),
 COALESCE(t.name, r.template), r.state, r.created_at,
 COALESCE((SELECT actor FROM flow_events e WHERE e.project_id=s.project_id AND e.run_id=s.run_id AND e.step=s.key AND e.action IN ('approve','reject') ORDER BY e.seq DESC LIMIT 1),''),
 COALESCE((SELECT reason FROM flow_events e WHERE e.project_id=s.project_id AND e.run_id=s.run_id AND e.step=s.key AND e.action IN ('approve','reject') ORDER BY e.seq DESC LIMIT 1),''),
 (SELECT at FROM flow_events e WHERE e.project_id=s.project_id AND e.run_id=s.run_id AND e.step=s.key AND e.action IN ('approve','reject') ORDER BY e.seq DESC LIMIT 1)
FROM flow_steps s
JOIN flow_runs r ON (r.project_id, r.id) = (s.project_id, s.run_id)
LEFT JOIN flow_templates t ON (t.project_id, t.id) = (r.project_id, r.template)
LEFT JOIN iam_users u ON u.id=r.owner_id
WHERE s.project_id=$1 AND s.kind='checkpoint' AND s.state IN ('waiting','succeeded','failed')
ORDER BY r.created_at DESC, s.run_id, s.key LIMIT 300`, project)
	if err != nil {
		return nil, err
	}
	for fRows.Next() {
		var it ApprovalItem
		var runID, stepKey, stepState, stepReason, tmplName, runState string
		var decidedAt sql.NullTime
		if err := fRows.Scan(&runID, &stepKey, &stepState, &stepReason, &it.Requester, &it.RequesterName,
			&tmplName, &runState, &it.CreatedAt, &it.DecidedBy, &it.DecisionReason, &decidedAt); err != nil {
			fRows.Close()
			return nil, err
		}
		it.Type = ApprovalTypeCheckpoint
		it.ID = runID + ":" + stepKey
		it.Title = "编排检查点：" + tmplName + " / " + stepKey
		it.Summary = "运行 " + runID
		it.Target = runID
		it.Reason = stepReason
		it.RawStatus = stepState
		it.UpdatedAt = it.CreatedAt
		if decidedAt.Valid {
			t := decidedAt.Time
			it.DecidedAt = &t
			it.UpdatedAt = t
		}
		switch stepState {
		case "waiting":
			if runState == "running" {
				it.Status = "pending"
				it.ActionNeeded = "decide"
				it.CanDecide = canDecide && actorID != it.Requester
			} else {
				it.Status = "revoked"
				it.ActionNeeded = "none"
			}
		case "succeeded":
			it.Status = "approved"
			it.ActionNeeded = "none"
		case "failed":
			it.Status = "rejected"
			it.ActionNeeded = "none"
		}
		items = append(items, it)
	}
	if err := fRows.Err(); err != nil {
		fRows.Close()
		return nil, err
	}
	if err := fRows.Close(); err != nil {
		return nil, err
	}

	// 4. Resource requests (inventory_requests)
	iRows, err := s.DB.QueryContext(ctx, `
SELECT r.id, r.asset_id, COALESCE(NULLIF(r.asset_name,''), a.name, r.asset_id), r.requester, COALESCE(u.name, r.requester),
 r.purpose, r.state, r.revision, r.actor, r.reason, r.created_at, r.updated_at
FROM approval_resource_requests r
LEFT JOIN cmdb_inventory_assets a ON (a.project_id, a.id) = (r.project_id, r.asset_id)
LEFT JOIN iam_users u ON u.id=r.requester
WHERE r.project_id=$1
ORDER BY r.updated_at DESC, r.id LIMIT 300`, project)
	if err != nil {
		return nil, err
	}
	for iRows.Next() {
		var it ApprovalItem
		var assetID, assetName, rawState, lastActor, lastReason string
		if err := iRows.Scan(&it.ID, &assetID, &assetName, &it.Requester, &it.RequesterName,
			&it.Reason, &rawState, &it.Revision, &lastActor, &lastReason, &it.CreatedAt, &it.UpdatedAt); err != nil {
			iRows.Close()
			return nil, err
		}
		it.Type = ApprovalTypeResourceRequest
		it.Title = "资源申请：" + assetName
		it.Summary = assetID
		it.Target = assetID
		it.RawStatus = rawState
		if rawState != "requested" {
			it.DecidedBy = lastActor
			it.DecisionReason = lastReason
			t := it.UpdatedAt
			it.DecidedAt = &t
		}
		switch rawState {
		case "requested":
			it.Status = "pending"
			it.ActionNeeded = "decide"
			it.CanDecide = canDecide && actorID != it.Requester
			it.CanRevoke = actorID == it.Requester || canDecide
		case "assigned", "returned":
			it.Status = "approved"
			it.ActionNeeded = "none"
		case "rejected":
			it.Status = "rejected"
			it.ActionNeeded = "none"
		case "withdrawn":
			it.Status = "revoked"
			it.ActionNeeded = "none"
		}
		items = append(items, it)
	}
	if err := iRows.Err(); err != nil {
		iRows.Close()
		return nil, err
	}
	if err := iRows.Close(); err != nil {
		return nil, err
	}

	sort.Slice(items, func(i, j int) bool {
		if !items[i].UpdatedAt.Equal(items[j].UpdatedAt) {
			return items[i].UpdatedAt.After(items[j].UpdatedAt)
		}
		return items[i].ID > items[j].ID
	})
	return items, nil
}

func riskOperationLabel(op string) string {
	canon, _ := normalizeHighRiskOp(op)
	for _, def := range AllHighRiskOperations {
		if def.Code == canon || def.LegacyCode == op {
			return def.Label
		}
	}
	return op
}

func (s *Service) handleListApprovals(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	project := r.PathValue("project")
	canDecide := s.canActorDecide(r.Context(), actor.ID, project)
	canAccept := s.canActorAcceptChange(r.Context(), actor.ID, project)
	all, err := s.loadAllApprovals(r.Context(), project, actor.ID, canDecide, canAccept)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	tab := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("tab")))
	if tab == "" {
		switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope"))) {
		case "mine":
			tab = "pending"
		case "submitted":
			tab = "mine"
		case "all":
			tab = "all"
		}
	}
	typeFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("type")))
	statusFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))

	pendingForMe := 0
	filtered := []ApprovalItem{}
	for _, it := range all {
		if it.Status == "pending" && it.CanDecide {
			pendingForMe++
		}
		// Non-approvers only see their own submitted requests.
		if !canDecide && !canAccept && it.Requester != actor.ID {
			continue
		}
		if typeFilter != "" && it.Type != typeFilter {
			continue
		}
		if statusFilter != "" && it.Status != statusFilter {
			continue
		}
		switch tab {
		case "pending":
			if it.Status != "pending" || !it.CanDecide {
				continue
			}
		case "mine":
			if it.Requester != actor.ID {
				continue
			}
		case "done":
			if it.Status == "pending" {
				continue
			}
		}
		if q != "" && !strings.Contains(strings.ToLower(it.Title+" "+it.Summary+" "+it.Reason+" "+it.RequesterName+" "+it.ID), q) {
			continue
		}
		filtered = append(filtered, it)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items":        filtered,
		"pendingCount": pendingForMe,
	})
}

func (s *Service) handleApprovalSummary(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	project := r.PathValue("project")
	canDecide := s.canActorDecide(r.Context(), actor.ID, project)
	canAccept := s.canActorAcceptChange(r.Context(), actor.ID, project)
	all, err := s.loadAllApprovals(r.Context(), project, actor.ID, canDecide, canAccept)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	pendingForMe, myPending := 0, 0
	byType := map[string]int{
		ApprovalTypeRisk:            0,
		ApprovalTypeChange:          0,
		ApprovalTypeCheckpoint:      0,
		ApprovalTypeResourceRequest: 0,
	}
	for _, it := range all {
		if it.Status == "pending" {
			if it.CanDecide {
				pendingForMe++
				byType[it.Type]++
			}
			if it.Requester == actor.ID {
				myPending++
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"pendingForMe": pendingForMe,
		"myPending":    myPending,
		"byType":       byType,
	})
}

func (s *Service) handleGetApprovalDetail(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	project := r.PathValue("project")
	aType := strings.TrimSpace(r.PathValue("type"))
	id := strings.TrimSpace(r.PathValue("id"))
	canDecide := s.canActorDecide(r.Context(), actor.ID, project)
	canAccept := s.canActorAcceptChange(r.Context(), actor.ID, project)
	all, err := s.loadAllApprovals(r.Context(), project, actor.ID, canDecide, canAccept)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	for _, it := range all {
		if it.Type == aType && it.ID == id {
			if !canDecide && !canAccept && it.Requester != actor.ID {
				httpx.Fail(w, http.StatusForbidden, "无权查看他人的审批申请")
				return
			}
			httpx.WriteJSON(w, http.StatusOK, it)
			return
		}
	}
	httpx.Fail(w, http.StatusNotFound, "审批单不存在")
}

func (s *Service) handleCreateRiskApproval(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in struct {
		Operation string `json:"operation"`
		Resource  string `json:"resource"`
		RuleID    int    `json:"ruleId"`
		Reason    string `json:"reason"`
		TTLHours  int    `json:"ttlHours"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.Reason = strings.TrimSpace(in.Reason)
	canon, _ := normalizeHighRiskOp(in.Operation)
	project := r.PathValue("project")
	if canon == "" || (canon == RiskClearInstallation && project != s.LegacyProject) ||
		!riskReference.MatchString(in.Resource) || in.RuleID < 0 || in.Reason == "" || len(in.Reason) > 500 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "高危操作审批申请参数无效")
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	_, policyTTL, err := HighRiskApprovalRequiredTx(r.Context(), tx, project, canon)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	ttl := policyTTL
	if in.TTLHours >= 1 && in.TTLHours <= 168 {
		ttl = in.TTLHours
	}
	if ttl < 1 {
		ttl = 24
	}
	id := store.UID()
	var expiresAt time.Time
	err = tx.QueryRowContext(r.Context(), `
INSERT INTO approval_risk_orders
 (id,project_id,requester,operation,resource,rule_id,reason,expires_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,clock_timestamp()+($8 * interval '1 hour'))
RETURNING expires_at`, id, project, actor.ID, canon, in.Resource, in.RuleID, in.Reason, ttl).Scan(&expiresAt)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := audit.Record(r.Context(), tx, project, actor.ID, "approval.operation_risk.create", id); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := s.notifyApproversTx(r.Context(), tx, project, ApprovalTypeRisk, id, actor.ID,
		"approval.submitted", "待审批高危操作："+riskOperationLabel(canon), actor.Name+" 申请对 "+in.Resource+" 执行 "+riskOperationLabel(canon)); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := s.enqueueWebhookDeliveriesTx(r.Context(), tx, project, ApprovalTypeRisk, id,
		"approval.submitted", "待审批高危操作："+riskOperationLabel(canon), in.Reason); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"id":            id,
		"processNumber": id,
		"type":          ApprovalTypeRisk,
		"operation":     canon,
		"status":        "pending",
		"expiresAt":     expiresAt,
	})
}

func (s *Service) handleApprovalDecision(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	project := r.PathValue("project")
	aType := strings.TrimSpace(r.PathValue("type"))
	id := strings.TrimSpace(r.PathValue("id"))
	var in struct {
		Action   string `json:"action"` // approve | reject | accept | revoke
		Reason   string `json:"reason"`
		Revision int    `json:"revision"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.Action = strings.ToLower(strings.TrimSpace(in.Action))
	in.Reason = strings.TrimSpace(in.Reason)
	if !slices.Contains([]string{"approve", "reject", "accept", "revoke"}, in.Action) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "审批决定动作无效（仅支持 approve/reject/accept/revoke）")
		return
	}
	// Mandatory decision reason (方案 6.11: 决定必须写意见)
	if in.Reason == "" || len(in.Reason) > 500 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "审批决定必须填写意见说明（1 至 500 字符）")
		return
	}

	canDecide := s.canActorDecide(r.Context(), actor.ID, project)
	canAccept := s.canActorAcceptChange(r.Context(), actor.ID, project)

	switch in.Action {
	case "approve", "reject":
		if !canDecide {
			httpx.Fail(w, http.StatusForbidden, "当前角色缺少审批决定权限（approval.request:decide）")
			return
		}
	case "accept":
		if aType != ApprovalTypeChange {
			httpx.Fail(w, http.StatusUnprocessableEntity, "仅变更单支持验收操作")
			return
		}
		if !canAccept {
			httpx.Fail(w, http.StatusForbidden, "当前角色缺少变更验收权限（release.change:accept）")
			return
		}
	}

	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	var requester, nextStatus, notifTitle string
	switch aType {
	case ApprovalTypeRisk:
		requester, nextStatus, err = s.decideRiskInTx(r.Context(), tx, project, id, actor.ID, canDecide, in.Action, in.Reason)
		notifTitle = "高危操作审批结果：" + nextStatus
	case ApprovalTypeChange:
		requester, nextStatus, err = s.decideChangeInTx(r.Context(), tx, project, id, actor.ID, in.Action, in.Reason, in.Revision)
		notifTitle = "变更单审批结果：" + nextStatus
	case ApprovalTypeCheckpoint:
		requester, nextStatus, err = s.decideCheckpointInTx(r.Context(), tx, project, id, actor.ID, in.Action, in.Reason)
		notifTitle = "编排检查点审批结果：" + nextStatus
	case ApprovalTypeResourceRequest:
		requester, nextStatus, err = s.decideResourceRequestInTx(r.Context(), tx, project, id, actor.ID, canDecide, in.Action, in.Reason, in.Revision)
		notifTitle = "资源申请审批结果：" + nextStatus
	default:
		httpx.Fail(w, http.StatusNotFound, "未知审批类型")
		return
	}
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if requester != "" && requester != actor.ID {
		if err := insertNotificationTx(r.Context(), tx, project, aType, id, requester, "approval."+in.Action, notifTitle, in.Reason); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	if err := s.enqueueWebhookDeliveriesTx(r.Context(), tx, project, aType, id, "approval."+in.Action, notifTitle, in.Reason); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"type":   aType,
		"id":     id,
		"action": in.Action,
		"status": nextStatus,
	})
}

func (s *Service) decideRiskInTx(ctx context.Context, tx *sql.Tx, project, id, actorID string, canDecide bool, action, reason string) (string, string, error) {
	var requester, curStatus string
	var expiresAt time.Time
	var consumedAt sql.NullTime
	err := tx.QueryRowContext(ctx, `
SELECT requester, status, expires_at, consumed_at
FROM approval_risk_orders
WHERE project_id=$1 AND id=$2 FOR UPDATE`, project, id).Scan(&requester, &curStatus, &expiresAt, &consumedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", &httpx.ReleaseError{Status: http.StatusNotFound, Message: "高危操作审批单不存在"}
	}
	if err != nil {
		return "", "", err
	}
	if consumedAt.Valid {
		return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "该审批单已被核销，不能再变更状态"}
	}
	if !expiresAt.After(time.Now()) {
		return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "该审批单已过有效期"}
	}
	var targetStatus string
	switch action {
	case "approve", "reject":
		if actorID == requester {
			return "", "", &httpx.ReleaseError{Status: http.StatusForbidden, Message: "申请人与审批人不能为同一人"}
		}
		if curStatus != "pending" {
			return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "当前状态不允许审批"}
		}
		targetStatus = "approved"
		if action == "reject" {
			targetStatus = "rejected"
		}
	case "revoke":
		if actorID != requester && !canDecide {
			return "", "", &httpx.ReleaseError{Status: http.StatusForbidden, Message: "仅申请人或审批人可撤销未核销的高危审批单"}
		}
		if curStatus != "pending" && curStatus != "approved" {
			return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "当前状态不允许撤销"}
		}
		targetStatus = "revoked"
	default:
		return "", "", &httpx.ReleaseError{Status: http.StatusUnprocessableEntity, Message: "高危操作不支持此决定动作"}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE approval_risk_orders
SET status=$1, decided_by=$2, decision_reason=$3, decided_at=clock_timestamp()
WHERE project_id=$4 AND id=$5`, targetStatus, actorID, reason, project, id); err != nil {
		return "", "", err
	}
	if err := audit.Record(ctx, tx, project, actorID, "approval.operation_risk."+action, id); err != nil {
		return "", "", err
	}
	return requester, targetStatus, nil
}

func (s *Service) decideChangeInTx(ctx context.Context, tx *sql.Tx, project, id, actorID, action, reason string, expectedRev int) (string, string, error) {
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return "", "", err
	}
	var requester, state, planKind, planRef, planDigest, approvedDigest string
	var rev int
	err := tx.QueryRowContext(ctx, `SELECT requester, state, revision, coalesce(plan_kind,''), coalesce(plan_ref,''), coalesce(plan_digest,''), coalesce(approved_digest,'')
FROM release_change_plans WHERE project_id=$1 AND id=$2 FOR UPDATE`, project, id).
		Scan(&requester, &state, &rev, &planKind, &planRef, &planDigest, &approvedDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", &httpx.ReleaseError{Status: http.StatusNotFound, Message: "变更单不存在"}
	}
	if err != nil {
		return "", "", err
	}
	if expectedRev > 0 && expectedRev != rev {
		return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "变更单已被其他操作者修改，请刷新"}
	}
	var nextState string
	switch action {
	case "approve", "reject":
		if actorID == requester {
			return "", "", &httpx.ReleaseError{Status: http.StatusForbidden, Message: "申请人与审批人不能为同一人"}
		}
		if state != "submitted" {
			return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "仅已提交状态的变更单可以批准或驳回"}
		}
		nextState = "approved"
		if action == "reject" {
			nextState = "rejected"
		}
	case "accept":
		if actorID == requester {
			return "", "", &httpx.ReleaseError{Status: http.StatusForbidden, Message: "申请人与验收人不能为同一人"}
		}
		if state != "review" {
			return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "仅待验收状态的变更单可以验收"}
		}
		nextState = "accepted"
	default:
		return "", "", &httpx.ReleaseError{Status: http.StatusUnprocessableEntity, Message: "变更单不支持此决定动作"}
	}
	nextApprovedDigest := approvedDigest
	if action == "approve" && planDigest != "" {
		if planKind == "delivery_plan" && planRef != "" {
			var curDigest string
			if err := tx.QueryRowContext(ctx, `SELECT coalesce(plan_digest,'') FROM delivery_v2_projects WHERE env_id=$1 AND id=$2`, project, planRef).Scan(&curDigest); err == nil && curDigest != "" && curDigest != planDigest {
				return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "交付计划在提交审批后已发生变化（摘要不匹配），请重新生成变更单后再审批"}
			}
			_, _ = tx.ExecContext(ctx, `UPDATE delivery_v2_projects
 SET plan_frozen=true, approved_change_id=$3, approved_by=$4, approved_at=now(),
  status=CASE WHEN status='planned' THEN 'approved' ELSE status END, updated_at=now()
 WHERE env_id=$1 AND id=$2`, project, planRef, id, actorID)
		}
		nextApprovedDigest = planDigest
	}
	nextRev := rev + 1
	if _, err := tx.ExecContext(ctx, `UPDATE release_change_plans SET state=$3, revision=$4, approved_digest=$5, updated_at=now() WHERE project_id=$1 AND id=$2`, project, id, nextState, nextRev, nextApprovedDigest); err != nil {
		return "", "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO release_change_decisions(plan_id,actor,action,reason,revision) VALUES($1,$2,$3,$4,$5)`, id, actorID, action, reason, nextRev); err != nil {
		return "", "", err
	}
	if err := audit.Record(ctx, tx, project, actorID, "change."+action, id); err != nil {
		return "", "", err
	}
	return requester, nextState, nil
}

func approvalPlanKindLabel(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "delivery_plan":
		return "交付计划"
	case "release":
		return "软件发布"
	case "workflow_run":
		return "编排运行"
	case "ops_job":
		return "运维作业"
	default:
		return kind
	}
}

func (s *Service) loadDeliveryPlanSummary(ctx context.Context, envID, projectID string) json.RawMessage {
	var name, product, scenario, targetVer, digest string
	var frozen bool
	if err := s.DB.QueryRowContext(ctx, `SELECT name, product, scenario, target_version, plan_digest, plan_frozen
FROM delivery_v2_projects WHERE env_id=$1 AND id=$2`, envID, projectID).Scan(&name, &product, &scenario, &targetVer, &digest, &frozen); err != nil {
		return nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT service_name, target_key, action, from_version, to_version, replicas
FROM delivery_v2_plan_items WHERE project_id=$1 ORDER BY seq ASC LIMIT 100`, projectID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var svc, tgt, act, fromV, toV string
		var rep int
		if rows.Scan(&svc, &tgt, &act, &fromV, &toV, &rep) == nil {
			items = append(items, map[string]any{
				"serviceName": svc,
				"targetKey":   tgt,
				"action":      act,
				"fromVersion": fromV,
				"toVersion":   toV,
				"replicas":    rep,
			})
		}
	}
	if rows.Err() != nil {
		return nil
	}
	raw, _ := json.Marshal(map[string]any{
		"projectName":   name,
		"product":       product,
		"scenario":      scenario,
		"targetVersion": targetVer,
		"planDigest":    digest,
		"frozen":        frozen,
		"items":         items,
	})
	return raw
}

func (s *Service) decideCheckpointInTx(ctx context.Context, tx *sql.Tx, project, compositeID, actorID, action, reason string) (string, string, error) {
	runID, stepKey, ok := strings.Cut(compositeID, ":")
	if !ok || runID == "" || stepKey == "" {
		return "", "", &httpx.ReleaseError{Status: http.StatusNotFound, Message: "编排检查点标识无效"}
	}
	if s.DecideCheckpoint == nil {
		return "", "", &httpx.ReleaseError{Status: http.StatusInternalServerError, Message: "编排检查点审批处理器未配置"}
	}
	return s.DecideCheckpoint(ctx, tx, project, runID, stepKey, actorID, action, reason)
}

func (s *Service) decideResourceRequestInTx(ctx context.Context, tx *sql.Tx, project, id, actorID string, canDecide bool, action, reason string, expectedRev int) (string, string, error) {
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return "", "", err
	}
	var oldState, requester string
	var rev int
	err := tx.QueryRowContext(ctx, `SELECT state, requester, revision FROM approval_resource_requests WHERE project_id=$1 AND id=$2 FOR UPDATE`, project, id).
		Scan(&oldState, &requester, &rev)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", &httpx.ReleaseError{Status: http.StatusNotFound, Message: "资源申请单不存在"}
	}
	if err != nil {
		return "", "", err
	}
	if expectedRev > 0 && expectedRev != rev {
		return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "资源申请单已被修改，请刷新"}
	}
	var nextState, histAction string
	switch action {
	case "approve", "reject":
		if actorID == requester {
			return "", "", &httpx.ReleaseError{Status: http.StatusForbidden, Message: "申请人与审批人不能为同一人"}
		}
		if oldState != "requested" {
			return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "仅待审批的资源申请可以批准或驳回"}
		}
		if action == "approve" {
			nextState = "assigned"
			histAction = "request.assign"
		} else {
			nextState = "rejected"
			histAction = "request.reject"
		}
	case "revoke":
		if actorID != requester && !canDecide {
			return "", "", &httpx.ReleaseError{Status: http.StatusForbidden, Message: "仅申请人或审批人可以撤回资源申请"}
		}
		if oldState != "requested" {
			return "", "", &httpx.ReleaseError{Status: http.StatusConflict, Message: "仅待审批的资源申请可以撤回"}
		}
		nextState = "withdrawn"
		histAction = "request.withdraw"
	default:
		return "", "", &httpx.ReleaseError{Status: http.StatusUnprocessableEntity, Message: "资源申请不支持此决定动作"}
	}
	nextRev := rev + 1
	if _, err := tx.ExecContext(ctx, `UPDATE approval_resource_requests SET state=$3, actor=$4, reason=$5, revision=$6, updated_at=now() WHERE project_id=$1 AND id=$2`, project, id, nextState, actorID, reason, nextRev); err != nil {
		return "", "", err
	}
	if err := audit.RecordEnv(ctx, tx, audit.Event{
		ProjectID:    project,
		ActorID:      actorID,
		Action:       histAction,
		ResourceType: "approval",
		ResourceID:   id,
		Outcome:      "success",
		Detail:       map[string]any{"reason": reason, "revision": nextRev},
	}); err != nil {
		return "", "", err
	}
	return requester, nextState, nil
}

func (s *Service) handleListApprovalPolicies(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	existing := map[string]ApprovalPolicyView{}

	rows, err := s.DB.QueryContext(r.Context(), `SELECT operation, enabled, ttl_hours, updated_by, updated_at FROM approval_policies WHERE project_id=$1`, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	for rows.Next() {
		var op, by string
		var en bool
		var ttl int
		var at time.Time
		if err := rows.Scan(&op, &en, &ttl, &by, &at); err != nil {
			rows.Close()
			httpx.InternalError(w, err)
			return
		}
		canon, _ := normalizeHighRiskOp(op)
		if canon != "" {
			ts := at
			existing[canon] = ApprovalPolicyView{Operation: canon, Enabled: en, TTLHours: ttl, UpdatedBy: by, UpdatedAt: &ts}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		httpx.InternalError(w, err)
		return
	}
	rows.Close()

	out := make([]ApprovalPolicyView, 0, len(AllHighRiskOperations))
	for _, def := range AllHighRiskOperations {
		item := ApprovalPolicyView{
			Operation:   def.Code,
			LegacyCode:  def.LegacyCode,
			Label:       def.Label,
			Description: def.Description,
			Enabled:     false,
			TTLHours:    24,
		}
		if saved, ok := existing[def.Code]; ok {
			item.Enabled = saved.Enabled
			item.TTLHours = saved.TTLHours
			item.UpdatedBy = saved.UpdatedBy
			item.UpdatedAt = saved.UpdatedAt
		}
		out = append(out, item)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Service) handleUpdateApprovalPolicy(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	canon, _ := normalizeHighRiskOp(r.PathValue("operation"))
	if canon == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "未知高危操作类型")
		return
	}
	var in struct {
		Enabled  bool `json:"enabled"`
		TTLHours int  `json:"ttlHours"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	if in.TTLHours == 0 {
		in.TTLHours = 24
	}
	if in.TTLHours < 1 || in.TTLHours > 168 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "审批有效期须为 1 至 168 小时")
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `
INSERT INTO approval_policies(project_id,operation,enabled,ttl_hours,updated_by,updated_at)
VALUES($1,$2,$3,$4,$5,now())
ON CONFLICT(project_id,operation) DO UPDATE SET enabled=EXCLUDED.enabled, ttl_hours=EXCLUDED.ttl_hours, updated_by=EXCLUDED.updated_by, updated_at=now()`,
		project, canon, in.Enabled, in.TTLHours, actor.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := audit.Record(r.Context(), tx, project, actor.ID, "approval.policy.update", canon); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"operation": canon,
		"enabled":   in.Enabled,
		"ttlHours":  in.TTLHours,
	})
}

func (s *Service) handleListApprovalNotifications(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	project := r.PathValue("project")
	unreadOnly := r.URL.Query().Get("unread") == "true" || r.URL.Query().Get("unread") == "1"
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT id, approval_type, approval_id, recipient_id, event, title, message, read_at, created_at
FROM approval_notifications
WHERE project_id=$1 AND recipient_id=$2 AND ($3=false OR read_at IS NULL)
ORDER BY created_at DESC, id LIMIT 100`, project, actor.ID, unreadOnly)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []ApprovalNotificationView{}
	for rows.Next() {
		var v ApprovalNotificationView
		var readAt sql.NullTime
		if err := rows.Scan(&v.ID, &v.ApprovalType, &v.ApprovalID, &v.RecipientID, &v.Event, &v.Title, &v.Message, &readAt, &v.CreatedAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if readAt.Valid {
			t := readAt.Time
			v.ReadAt = &t
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Service) handleMarkNotificationRead(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	project := r.PathValue("project")
	id := strings.TrimSpace(r.PathValue("id"))
	res, err := s.DB.ExecContext(r.Context(), `
UPDATE approval_notifications SET read_at=clock_timestamp()
WHERE project_id=$1 AND id=$2 AND recipient_id=$3`, project, id, actor.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "通知不存在")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"read": true})
}

func (s *Service) handleListApprovalChannels(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	project := r.PathValue("project")
	unmasked := s.canReadUnmaskedWebhookTarget(r, project, actor)
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT id, kind, name, target, enabled, (secret_enc IS NOT NULL AND octet_length(secret_enc) > 0)
FROM approval_notification_channels WHERE project_id=$1 ORDER BY kind, name`, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []ApprovalChannelView{}
	for rows.Next() {
		var v ApprovalChannelView
		if err := rows.Scan(&v.ID, &v.Kind, &v.Name, &v.Target, &v.Enabled, &v.HasSecret); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if v.Kind == "webhook" && !unmasked {
			v.Target = maskWebhookTargetURL(v.Target)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Service) handleSaveApprovalChannels(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	var in struct {
		Items []ApprovalChannelView `json:"items"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	for i := range in.Items {
		it := &in.Items[i]
		it.Kind = strings.ToLower(strings.TrimSpace(it.Kind))
		it.Name = strings.TrimSpace(it.Name)
		it.Target = strings.TrimSpace(it.Target)
		it.Secret = strings.TrimSpace(it.Secret)
		if !slices.Contains([]string{"in_app", "webhook", "email"}, it.Kind) {
			httpx.Fail(w, http.StatusUnprocessableEntity, "通知渠道类型仅支持 in_app/webhook/email")
			return
		}
		if it.Kind == "webhook" {
			if it.Enabled && it.Target == "" {
				httpx.Fail(w, http.StatusUnprocessableEntity, "启用的 Webhook 渠道必须填写目标地址")
				return
			}
			if it.Target != "" {
				if err := s.validateWebhookURL(r.Context(), it.Target); err != nil {
					httpx.Fail(w, http.StatusUnprocessableEntity, "Webhook 地址未通过出站安全校验: "+err.Error())
					return
				}
			}
			if len(it.Secret) > 512 {
				httpx.Fail(w, http.StatusUnprocessableEntity, "Webhook 签名密钥长度不能超过 512 字符")
				return
			}
		}
		if it.ID == "" {
			it.ID = "ach-" + store.UID()[:12]
		}
	}
	masterKey, err := effectiveApprovalCredentialKey(s.CredentialKey)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	// Preserve existing encrypted webhook secrets when updating channels without rotating secret.
	existingSecrets := map[string][]byte{}
	prevRows, err := tx.QueryContext(r.Context(), `SELECT id, secret_enc FROM approval_notification_channels WHERE project_id=$1 AND secret_enc IS NOT NULL`, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	for prevRows.Next() {
		var cid string
		var enc []byte
		if err := prevRows.Scan(&cid, &enc); err != nil {
			prevRows.Close()
			httpx.InternalError(w, err)
			return
		}
		if len(enc) > 0 {
			existingSecrets[cid] = enc
		}
	}
	if err := prevRows.Err(); err != nil {
		prevRows.Close()
		httpx.InternalError(w, err)
		return
	}
	prevRows.Close()

	if _, err := tx.ExecContext(r.Context(), `DELETE FROM approval_notification_channels WHERE project_id=$1`, project); err != nil {
		httpx.InternalError(w, err)
		return
	}
	for i := range in.Items {
		it := &in.Items[i]
		it.GeneratedSecret = ""
		var secretEnc []byte
		if it.Kind == "webhook" {
			if it.Secret != "" {
				secretEnc, err = keyring.SealCredential(masterKey, webhookChannelSecretOwner(it.ID), it.Secret)
				if err != nil {
					httpx.InternalError(w, err)
					return
				}
			} else if prev, ok := existingSecrets[it.ID]; ok && len(prev) > 0 {
				secretEnc = prev
			} else {
				generated, gerr := generateWebhookSecret()
				if gerr != nil {
					httpx.InternalError(w, gerr)
					return
				}
				secretEnc, err = keyring.SealCredential(masterKey, webhookChannelSecretOwner(it.ID), generated)
				if err != nil {
					httpx.InternalError(w, err)
					return
				}
				// Display auto-generated secret ONCE in the creation response so the receiver can configure HMAC verification (Audit §4.1a).
				it.GeneratedSecret = generated
			}
			it.HasSecret = len(secretEnc) > 0
			it.Secret = ""
		} else {
			it.HasSecret = false
			it.Secret = ""
		}
		if _, err := tx.ExecContext(r.Context(), `
INSERT INTO approval_notification_channels(id,project_id,kind,name,target,enabled,secret_enc,updated_by,updated_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,now())`, it.ID, project, it.Kind, it.Name, it.Target, it.Enabled, secretEnc, actor.ID); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	if err := audit.Record(r.Context(), tx, project, actor.ID, "approval.channels.update", project); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": in.Items})
}

func insertNotificationTx(ctx context.Context, tx *sql.Tx, project, aType, aID, recipientID, event, title, message string) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO approval_notifications(id,project_id,approval_type,approval_id,recipient_id,event,title,message)
VALUES($1,$2,$3,$4,$5,$6,$7,$8)`,
		"anot-"+store.UID()[:16], project, aType, aID, recipientID, event, title, message)
	return err
}

func (s *Service) notifyApproversTx(ctx context.Context, tx *sql.Tx, project, aType, aID, requesterID, event, title, message string) error {
	rows, err := tx.QueryContext(ctx, `
SELECT DISTINCT uid FROM (
 SELECT user_id AS uid FROM iam_memberships WHERE project_id=$1 AND role='admin'
 UNION
 SELECT b.subject_id AS uid FROM iam_bindings b JOIN iam_role_permissions rp ON rp.role_id=b.role_id
 WHERE b.scope_env_id=$1 AND b.subject_type='user' AND rp.permission=$2
 UNION
 SELECT gm.user_id AS uid FROM iam_bindings b JOIN iam_role_permissions rp ON rp.role_id=b.role_id
 JOIN iam_group_members gm ON gm.group_id=b.subject_id
 WHERE b.scope_env_id=$1 AND b.subject_type='group' AND rp.permission=$2
) t WHERE uid<>$3`, project, perm.PermApprovalRequestDecide, requesterID)
	if err != nil {
		return err
	}
	var recipients []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			rows.Close()
			return err
		}
		if u != "" {
			recipients = append(recipients, u)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, rid := range recipients {
		if err := insertNotificationTx(ctx, tx, project, aType, aID, rid, event, title, message); err != nil {
			return err
		}
	}
	return nil
}
