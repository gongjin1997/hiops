// Package k8s implements platform-controlled Kubernetes container service deployment
// (User Decision D1 / P5-19 / Issue 34). The platform server communicates directly
// with the Kubernetes API Server under outbound & keyring policies without node Agent relay.
package k8s

// Schema defines Migration v152: expands env_integrations.kind CHECK constraint to allow
// platform and environment Kubernetes cluster integrations ('k8s_cluster').
const Schema = `
ALTER TABLE env_integrations DROP CONSTRAINT IF EXISTS env_integrations_kind_check;
ALTER TABLE env_integrations ADD CONSTRAINT env_integrations_kind_check
 CHECK (kind IN ('object_store','software_object_store','oci_registry','delivery_storage','upstream_defaults','k8s_cluster'));
`

// ManifestRevisionsSchema defines Migration v173 (P5-20 #4 / B24):
//   - Per-environment, per-service container manifest revisions (active / pending proposal / superseded / ignored)
//   - Per-environment, per-service last-known-good applied rendered objects snapshot (for full-service rollback & drift check)
//   - Plan item binding columns (manifest_revision_id, render_digest) for freeze-time tamper verification
const ManifestRevisionsSchema = `
CREATE TABLE IF NOT EXISTS delivery_k8s_manifest_revisions (
 id text PRIMARY KEY,
 env_id text NOT NULL,
 service_name text NOT NULL,
 revision integer NOT NULL,
 status text NOT NULL CHECK (status IN ('active','pending','superseded','ignored')),
 content text NOT NULL,
 content_sha256 text NOT NULL,
 source_kind text NOT NULL DEFAULT 'manual' CHECK (source_kind IN ('manual','version_baseline','rollback')),
 source_version_id text NOT NULL DEFAULT '',
 source_version text NOT NULL DEFAULT '',
 summary text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 decided_by text NOT NULL DEFAULT '',
 decided_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (env_id, service_name, revision)
);
CREATE UNIQUE INDEX IF NOT EXISTS delivery_k8s_manifest_revisions_active_uidx
 ON delivery_k8s_manifest_revisions(env_id, service_name) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS delivery_k8s_manifest_revisions_env_svc_idx
 ON delivery_k8s_manifest_revisions(env_id, service_name, revision DESC);

CREATE TABLE IF NOT EXISTS delivery_k8s_applied_snapshots (
 env_id text NOT NULL,
 service_name text NOT NULL,
 revision_id text NOT NULL DEFAULT '',
 render_digest text NOT NULL DEFAULT '',
 namespace text NOT NULL DEFAULT 'default',
 rendered_docs jsonb NOT NULL DEFAULT '[]'::jsonb,
 applied_run_id text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (env_id, service_name)
);

ALTER TABLE delivery_v2_plan_items ADD COLUMN IF NOT EXISTS manifest_revision_id text NOT NULL DEFAULT '';
ALTER TABLE delivery_v2_plan_items ADD COLUMN IF NOT EXISTS render_digest text NOT NULL DEFAULT '';

DO $$
DECLARE
  con_name text;
BEGIN
  IF to_regclass('delivery_live_inventory_events') IS NOT NULL THEN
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
      CHECK (source_kind IN ('release','deploy_stack','ops_job','stack_ops','delivery_remove','k8s_drift'));
  END IF;
END $$;
`
