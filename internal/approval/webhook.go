package approval

const (

	// KindApprovalWebhook is the unified scheduler kind for approval webhook deliveries (P4-16).
	KindApprovalWebhook = "approval.webhook"
)

// WebhookReconcileSchema extends approval_webhook_deliveries.status to allow 'reconcile'
// ("待核对") when a worker crashes after starting an outbound request (方案 3.8, P4-16).
const WebhookReconcileSchema = `
DO $$
DECLARE
  cname text;
BEGIN
  FOR cname IN
    SELECT conname FROM pg_constraint
    WHERE conrelid = to_regclass('approval_webhook_deliveries')
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%status%'
  LOOP
    EXECUTE format('ALTER TABLE approval_webhook_deliveries DROP CONSTRAINT IF EXISTS %I', cname);
  END LOOP;
END $$;
ALTER TABLE approval_webhook_deliveries
  ADD CONSTRAINT approval_webhook_deliveries_status_check
  CHECK (status IN ('pending', 'delivered', 'failed', 'reconcile'));
`

// WebhookDeliverySchema adds encrypted HMAC signing secret storage to approval
// notification channels and creates a dedicated asynchronous delivery ledger
// separate from the approval_notifications in-app inbox (P4-11 audit fix, 方案 6.11).
const WebhookDeliverySchema = `
ALTER TABLE approval_notification_channels ADD COLUMN IF NOT EXISTS secret_enc bytea;

CREATE TABLE IF NOT EXISTS approval_webhook_deliveries(
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 channel_id text NOT NULL DEFAULT '',
 approval_type text NOT NULL CHECK (approval_type IN ('operation_risk','change','checkpoint','resource_request')),
 approval_id text NOT NULL,
 event text NOT NULL,
 target_url text NOT NULL,
 secret_enc bytea,
 payload jsonb NOT NULL DEFAULT '{}'::jsonb,
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','delivered','failed')),
 attempts integer NOT NULL DEFAULT 0,
 max_attempts integer NOT NULL DEFAULT 5,
 next_attempt_at timestamptz NOT NULL DEFAULT now(),
 last_status_code integer NOT NULL DEFAULT 0,
 last_error text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 delivered_at timestamptz
);
CREATE INDEX IF NOT EXISTS approval_webhook_deliveries_due
 ON approval_webhook_deliveries(status, next_attempt_at)
 WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS approval_webhook_deliveries_project
 ON approval_webhook_deliveries(project_id, created_at DESC);
`
