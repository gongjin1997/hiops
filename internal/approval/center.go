package approval

import "hiops/internal/store"

const (
	RiskCollectFile    = "file.collect"
	RiskTemplateScript = "template.script"
	RiskStackCommand   = "stack.command"

	ApprovalTypeRisk            = "operation_risk"
	ApprovalTypeChange          = "change"
	ApprovalTypeCheckpoint      = "checkpoint"
	ApprovalTypeResourceRequest = "resource_request"
)

// AllHighRiskOperations lists the historical high-risk operation catalog retained until Z8 cleanup.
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

// CenterSchema adds approval_policies, approval_notification_channels, and approval_notifications (Migration v108).
// Retained until Z8 drops retired approval tables.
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
