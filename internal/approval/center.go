package approval

import "hiops/internal/store"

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
  WHERE conrelid = '` + store.BootstrapTablePrefix + `operation_risk_orders'::regclass
    AND contype = 'c'
    AND pg_get_constraintdef(oid) LIKE '%decided_by <> requester%'
 LOOP
  EXECUTE format('ALTER TABLE ` + store.BootstrapTablePrefix + `operation_risk_orders DROP CONSTRAINT %I', c.conname);
 END LOOP;
END $$;

ALTER TABLE ` + store.BootstrapTablePrefix + `operation_risk_orders
 DROP CONSTRAINT IF EXISTS hiops_risk_orders_sod_check;
ALTER TABLE ` + store.BootstrapTablePrefix + `operation_risk_orders
 ADD CONSTRAINT hiops_risk_orders_sod_check
 CHECK (decided_by IS NULL OR status = 'revoked' OR decided_by <> requester);
`
