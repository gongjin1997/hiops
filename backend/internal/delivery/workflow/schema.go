package workflow

// Schema defines Migration v149: Track-2 backend-authoritative delivery projects,
// deterministic plan items, audited waivers, append-only SSE events, immutable
// acceptance reports (enforced by PostgreSQL trigger), and D2 delivery return packages.
const Schema = `
CREATE TABLE IF NOT EXISTS delivery_v2_projects (
 id text PRIMARY KEY,
 env_id text NOT NULL,
 name text NOT NULL,
 product text NOT NULL,
 scenario text NOT NULL CHECK (scenario IN ('deploy','upgrade','scaleOut','dialingTest','rollback')),
 target_version_id text NOT NULL DEFAULT '',
 target_version text NOT NULL DEFAULT '',
 status text NOT NULL CHECK (status IN ('draft','planned','approved','running','paused','pending_acceptance','accepted','failed','abandoned')),
 current_step text NOT NULL DEFAULT 'scene_confirm',
 selected_services jsonb NOT NULL DEFAULT '[]'::jsonb,
 force_reinstall_services jsonb NOT NULL DEFAULT '[]'::jsonb,
 pause_after_services jsonb NOT NULL DEFAULT '[]'::jsonb,
 plan_digest text NOT NULL DEFAULT '',
 plan_frozen boolean NOT NULL DEFAULT false,
 plan_json jsonb NOT NULL DEFAULT '{}'::jsonb,
 approved_change_id text NOT NULL DEFAULT '',
 approved_by text NOT NULL DEFAULT '',
 approved_at timestamptz,
 precheck_run_id text NOT NULL DEFAULT '',
 execution_run_id text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 finished_at timestamptz,
 UNIQUE (env_id, name)
);
CREATE INDEX IF NOT EXISTS delivery_v2_projects_env_idx ON delivery_v2_projects(env_id, created_at DESC, id);
CREATE INDEX IF NOT EXISTS delivery_v2_projects_product_idx ON delivery_v2_projects(product, target_version, created_at DESC);

CREATE TABLE IF NOT EXISTS delivery_v2_plan_items (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES delivery_v2_projects(id) ON DELETE CASCADE,
 env_id text NOT NULL,
 seq int NOT NULL DEFAULT 0,
 service_name text NOT NULL,
 target_key text NOT NULL,
 target_kind text NOT NULL DEFAULT 'host' CHECK (target_kind IN ('host','container','database','external')),
 action text NOT NULL CHECK (action IN ('install','upgrade','skip','scale_out','check','rollback')),
 from_version text NOT NULL DEFAULT '',
 to_version text NOT NULL DEFAULT '',
 to_version_id text NOT NULL DEFAULT '',
 tier text NOT NULL DEFAULT 'M3',
 depends_on jsonb NOT NULL DEFAULT '[]'::jsonb,
 deploy_mode text NOT NULL DEFAULT 'template',
 template_ref text NOT NULL DEFAULT '',
 artifact_ref text NOT NULL DEFAULT '',
 artifact_digest text NOT NULL DEFAULT '',
 replicas int NOT NULL DEFAULT 1,
 spec jsonb NOT NULL DEFAULT '{}'::jsonb,
 execution_status text NOT NULL DEFAULT 'pending',
 check_status text NOT NULL DEFAULT 'pending',
 check_details jsonb NOT NULL DEFAULT '{}'::jsonb,
 execution_id text NOT NULL DEFAULT '',
 execution_step_id text NOT NULL DEFAULT '',
 attempt_count int NOT NULL DEFAULT 0,
 waived boolean NOT NULL DEFAULT false,
 waive_reason text NOT NULL DEFAULT '',
 waived_by text NOT NULL DEFAULT '',
 waived_at timestamptz,
 last_error text NOT NULL DEFAULT '',
 duration_ms bigint NOT NULL DEFAULT 0,
 reason text NOT NULL DEFAULT '',
 started_at timestamptz,
 finished_at timestamptz,
 UNIQUE (project_id, service_name, target_key)
);
CREATE INDEX IF NOT EXISTS delivery_v2_plan_items_project_idx ON delivery_v2_plan_items(project_id, seq, id);

CREATE TABLE IF NOT EXISTS delivery_v2_step_waivers (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES delivery_v2_projects(id) ON DELETE CASCADE,
 env_id text NOT NULL,
 step_key text NOT NULL,
 plan_item_id text NOT NULL DEFAULT '',
 reason text NOT NULL,
 actor_id text NOT NULL,
 actor_name text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS delivery_v2_step_waivers_project_idx ON delivery_v2_step_waivers(project_id, created_at ASC);

CREATE TABLE IF NOT EXISTS delivery_v2_events (
 seq bigserial PRIMARY KEY,
 project_id text NOT NULL REFERENCES delivery_v2_projects(id) ON DELETE CASCADE,
 env_id text NOT NULL,
 event_type text NOT NULL,
 step_key text NOT NULL DEFAULT '',
 status text NOT NULL DEFAULT '',
 message text NOT NULL DEFAULT '',
 payload jsonb NOT NULL DEFAULT '{}'::jsonb,
 actor_id text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS delivery_v2_events_project_idx ON delivery_v2_events(project_id, seq ASC);

CREATE TABLE IF NOT EXISTS delivery_acceptance_reports (
 id text PRIMARY KEY,
 project_id text NOT NULL UNIQUE REFERENCES delivery_v2_projects(id) ON DELETE CASCADE,
 env_id text NOT NULL,
 product text NOT NULL,
 scenario text NOT NULL,
 version_id text NOT NULL DEFAULT '',
 version text NOT NULL DEFAULT '',
 manifest_digest text NOT NULL DEFAULT '',
 plan_digest text NOT NULL DEFAULT '',
 report_digest text NOT NULL,
 snapshot_json jsonb NOT NULL,
 executor text NOT NULL DEFAULT '',
 approver text NOT NULL DEFAULT '',
 accepted_by text NOT NULL DEFAULT '',
 accepted_at timestamptz NOT NULL DEFAULT now(),
 signed_by text NOT NULL DEFAULT '',
 signed_at timestamptz,
 signoff_note text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS delivery_acceptance_reports_env_idx ON delivery_acceptance_reports(env_id, accepted_at DESC);
CREATE INDEX IF NOT EXISTS delivery_acceptance_reports_product_idx ON delivery_acceptance_reports(product, version, accepted_at DESC);

CREATE OR REPLACE FUNCTION hiops_delivery_report_immutable() RETURNS trigger AS $$
BEGIN
 IF TG_OP = 'DELETE' THEN
  RAISE EXCEPTION '验收报告不可删除';
 END IF;
 IF NEW.snapshot_json IS DISTINCT FROM OLD.snapshot_json
  OR NEW.report_digest IS DISTINCT FROM OLD.report_digest
  OR NEW.version_id IS DISTINCT FROM OLD.version_id
  OR NEW.version IS DISTINCT FROM OLD.version
  OR NEW.manifest_digest IS DISTINCT FROM OLD.manifest_digest
  OR NEW.plan_digest IS DISTINCT FROM OLD.plan_digest
  OR NEW.accepted_by IS DISTINCT FROM OLD.accepted_by
  OR NEW.accepted_at IS DISTINCT FROM OLD.accepted_at THEN
  RAISE EXCEPTION '验收报告快照已固化，不可修改';
 END IF;
 IF OLD.signed_by <> '' AND (NEW.signed_by IS DISTINCT FROM OLD.signed_by OR NEW.signoff_note IS DISTINCT FROM OLD.signoff_note) THEN
  RAISE EXCEPTION '验收报告已完成客户签收，不可篡改';
 END IF;
 RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS delivery_acceptance_reports_immutable_trg ON delivery_acceptance_reports;
CREATE TRIGGER delivery_acceptance_reports_immutable_trg
 BEFORE UPDATE OR DELETE ON delivery_acceptance_reports
 FOR EACH ROW EXECUTE FUNCTION hiops_delivery_report_immutable();

CREATE TABLE IF NOT EXISTS delivery_return_packages (
 id text PRIMARY KEY,
 source_site text NOT NULL,
 env_id text NOT NULL DEFAULT '',
 project_id text NOT NULL DEFAULT '',
 product text NOT NULL,
 version text NOT NULL,
 scenario text NOT NULL,
 package_digest text NOT NULL,
 payload_json jsonb NOT NULL,
 direction text NOT NULL CHECK (direction IN ('exported','imported')),
 actor_id text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS delivery_return_packages_dir_idx ON delivery_return_packages(direction, created_at DESC, id);
`

// ParamSnapshotSchema (Migration v154, B05) adds frozen encrypted delivery parameter snapshots,
// binds delivery_v2_projects.param_snapshot_id, and scrubs legacy plaintext params/password from exec_steps.input_json.
const ParamSnapshotSchema = `
CREATE TABLE IF NOT EXISTS delivery_v2_param_snapshots (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES delivery_v2_projects(id) ON DELETE CASCADE,
 created_at timestamptz NOT NULL DEFAULT now(),
 digest text NOT NULL,
 values_enc text NOT NULL,
 redacted_json jsonb NOT NULL DEFAULT '[]'::jsonb
);
CREATE INDEX IF NOT EXISTS delivery_v2_param_snapshots_project_idx
 ON delivery_v2_param_snapshots(project_id, created_at DESC, id);

ALTER TABLE delivery_v2_projects
 ADD COLUMN IF NOT EXISTS param_snapshot_id text NOT NULL DEFAULT '';

UPDATE exec_steps
SET input_json = (input_json - 'params' - 'password')
WHERE jsonb_typeof(input_json) = 'object'
  AND (input_json ? 'params' OR input_json ? 'password');
`

// DropReturnPackagesSchema (Migration v160, P5-20 D2) removes the cross-site
// delivery return package table; cross-site reporting uses acceptance report exports.
const DropReturnPackagesSchema = `
DROP TABLE IF EXISTS delivery_return_packages;
`

// ReinstallAndRemoveSchema (Migration v165, B13) adds the reinstall marker column onto
// delivery_v2_plan_items, extends plan item action CHECK to include 'remove', and extends
// delivery_live_inventory_events.source_kind CHECK to include 'delivery_remove'.
const ReinstallAndRemoveSchema = `
ALTER TABLE delivery_v2_plan_items
  ADD COLUMN IF NOT EXISTS reinstall boolean NOT NULL DEFAULT false;

DO $$
DECLARE
  con_name text;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    WHERE c.conrelid = 'delivery_v2_plan_items'::regclass
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) ILIKE '%action%'
  LOOP
    EXECUTE format('ALTER TABLE delivery_v2_plan_items DROP CONSTRAINT IF EXISTS %I', con_name);
  END LOOP;
  ALTER TABLE delivery_v2_plan_items
    ADD CONSTRAINT delivery_v2_plan_items_action_chk
    CHECK (action IN ('install','upgrade','skip','scale_out','check','rollback','remove'));
END $$;

DO $$
DECLARE
  con_name text;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    WHERE c.conrelid = 'delivery_live_inventory_events'::regclass
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) ILIKE '%source_kind%'
  LOOP
    EXECUTE format('ALTER TABLE delivery_live_inventory_events DROP CONSTRAINT IF EXISTS %I', con_name);
  END LOOP;
  ALTER TABLE delivery_live_inventory_events
    ADD CONSTRAINT delivery_live_inventory_events_source_kind_chk
    CHECK (source_kind IN ('release','deploy_stack','ops_job','stack_ops','delivery_remove'));
END $$;
`

// DiffCategoriesSchema (Migration v167, B14) persists version diff change categories
// (e.g. ["SQL 内容", "制品"]) on delivery_v2_plan_items for plan preview display.
const DiffCategoriesSchema = `
ALTER TABLE delivery_v2_plan_items
  ADD COLUMN IF NOT EXISTS diff_categories jsonb NOT NULL DEFAULT '[]'::jsonb;
`

// VerifyRunSchema (Migration v169, B17) adds verify_run_id onto delivery_v2_projects and extends
// delivery_v2_projects.status CHECK to include 'verifying' and 'verify_failed' for async kernel verification.
const VerifyRunSchema = `
ALTER TABLE delivery_v2_projects
  ADD COLUMN IF NOT EXISTS verify_run_id text NOT NULL DEFAULT '';

DO $$
DECLARE
  con_name text;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    WHERE c.conrelid = 'delivery_v2_projects'::regclass
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) ILIKE '%status%'
  LOOP
    EXECUTE format('ALTER TABLE delivery_v2_projects DROP CONSTRAINT IF EXISTS %I', con_name);
  END LOOP;
  ALTER TABLE delivery_v2_projects
    ADD CONSTRAINT delivery_v2_projects_status_chk
    CHECK (status IN ('draft','planned','approved','running','paused','verifying','verify_failed','pending_acceptance','accepted','failed','abandoned'));
END $$;
`

// StopExecutionSchema (Migration v171, B18) migrates legacy paused delivery projects
// (running when an in-flight kernel run exists, stopped otherwise) and replaces 'paused'
// with 'stopped' in delivery_v2_projects.status CHECK constraint.
const StopExecutionSchema = `
DO $$
DECLARE
  con_name text;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    WHERE c.conrelid = 'delivery_v2_projects'::regclass
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) ILIKE '%status%'
  LOOP
    EXECUTE format('ALTER TABLE delivery_v2_projects DROP CONSTRAINT IF EXISTS %I', con_name);
  END LOOP;

  UPDATE delivery_v2_projects p
  SET status = CASE
    WHEN EXISTS (
      SELECT 1 FROM exec_runs r
      WHERE r.id IN (p.execution_run_id, p.verify_run_id)
        AND r.status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')
    ) THEN 'running'
    ELSE 'stopped'
  END,
  updated_at = now()
  WHERE p.status = 'paused';

  ALTER TABLE delivery_v2_projects
    ADD CONSTRAINT delivery_v2_projects_status_chk
    CHECK (status IN ('draft','planned','approved','running','stopped','verifying','verify_failed','pending_acceptance','accepted','failed','abandoned'));
END $$;
`

// DropPausePointsSchema (v174, D29) removes obsolete selections from the
// shared project table. Recovering their values requires a pre-upgrade backup.
const DropPausePointsSchema = `
ALTER TABLE delivery_v2_projects DROP COLUMN IF EXISTS pause_after_services;
`

// PlanTemplateVersionSchema preserves the preview value at plan creation.
// Existing rows have no verified snapshot and stay empty.
const PlanTemplateVersionSchema = `
ALTER TABLE delivery_v2_plan_items ADD COLUMN IF NOT EXISTS template_version text NOT NULL DEFAULT '';
`

// PlanIssueSchema records, per plan item, the problem that keeps it from being
// executed (D-11). A plan with such rows is still generated; start waits until
// every row with an issue is fixed by replanning or skipped.
const PlanIssueSchema = `
ALTER TABLE delivery_v2_plan_items ADD COLUMN IF NOT EXISTS plan_issue text NOT NULL DEFAULT '';
`

// RollbackTimeoutSchema stores the sum of the planned SQL rollback hops.
// The target version's forward timeout is unrelated to this chain.
const RollbackTimeoutSchema = `
ALTER TABLE delivery_v2_plan_items ADD COLUMN IF NOT EXISTS rollback_timeout_seconds int NOT NULL DEFAULT 0
 CHECK (rollback_timeout_seconds BETWEEN 0 AND 86400);
`
