package release

import (
	"context"
	"database/sql"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"net/http"
)

const ChangeSchema = `
CREATE TABLE IF NOT EXISTS change_plans (
 id text PRIMARY KEY, project_id text NOT NULL REFERENCES projects(id), requester text NOT NULL REFERENCES users(id),
 intent_key text NOT NULL, fingerprint text NOT NULL, spec jsonb NOT NULL,
 state text NOT NULL CHECK (state IN ('submitted','approved','running','paused','review','accepted','rejected','cancelled','failed')),
 revision integer NOT NULL DEFAULT 1 CHECK(revision>0), next_batch integer NOT NULL DEFAULT 0,
 active_release text REFERENCES relay_releases(id), created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(project_id,requester,intent_key)
);
CREATE INDEX IF NOT EXISTS change_by_project ON change_plans(project_id,created_at DESC,id);
CREATE TABLE IF NOT EXISTS change_batches (
 plan_id text NOT NULL REFERENCES change_plans(id), batch integer NOT NULL, release_id text NOT NULL UNIQUE REFERENCES relay_releases(id),
 PRIMARY KEY(plan_id,batch)
);
CREATE TABLE IF NOT EXISTS change_decisions (
 id bigserial PRIMARY KEY, plan_id text NOT NULL REFERENCES change_plans(id), actor text NOT NULL,
 action text NOT NULL, reason text NOT NULL, revision integer NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(plan_id,revision)
);
CREATE TABLE IF NOT EXISTS change_command_keys (
 plan_id text NOT NULL REFERENCES change_plans(id), actor text NOT NULL, key text NOT NULL, fingerprint text NOT NULL,
 PRIMARY KEY(plan_id,actor,key)
);
CREATE OR REPLACE FUNCTION relay_enforce_production_plan() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE p change_plans%ROWTYPE;
BEGIN
 IF lower(NEW.environment) <> 'production' AND NOT EXISTS(SELECT 1 FROM project_environments WHERE project_id=NEW.project_id AND slug=NEW.environment AND protected) THEN RETURN NEW; END IF;
 SELECT * INTO p FROM change_plans WHERE id=nullif(current_setting('relay.change_plan',true),'') AND project_id=NEW.project_id FOR UPDATE;
 IF NOT FOUND OR p.state NOT IN ('approved','paused') OR p.spec->>'application' <> NEW.application OR
 p.spec->>'artifactId' <> NEW.artifact_id OR p.spec->>'configVersionId' <> NEW.config_version_id OR p.spec->>'environment' <> NEW.environment THEN
 RAISE EXCEPTION '生产发布必须通过已批准的变更单' USING ERRCODE='23514',CONSTRAINT='relay_production_change';
 END IF;
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS relay_production_change ON relay_releases;
CREATE TRIGGER relay_production_change BEFORE INSERT ON relay_releases FOR EACH ROW EXECUTE FUNCTION relay_enforce_production_plan();
`

// DropProductionChangeTriggerSchema (Migration v157, Z4) removes the legacy database trigger
// that forced production releases to go through an approved change plan; production safety
// is now enforced via explicit environment-name confirmation (Z6).
const DropProductionChangeTriggerSchema = `
DO $$
BEGIN
  IF to_regclass('release_records') IS NOT NULL THEN
    EXECUTE 'DROP TRIGGER IF EXISTS hiops_production_change ON release_records';
    EXECUTE 'DROP TRIGGER IF EXISTS relay_production_change ON release_records';
  END IF;
  IF to_regclass('relay_releases') IS NOT NULL THEN
    EXECUTE 'DROP TRIGGER IF EXISTS hiops_production_change ON relay_releases';
    EXECUTE 'DROP TRIGGER IF EXISTS relay_production_change ON relay_releases';
  END IF;
END $$;
DROP FUNCTION IF EXISTS hiops_enforce_production_plan();
DROP FUNCTION IF EXISTS relay_enforce_production_plan();
`

func ChangeKey(r *http.Request) (string, error) {
	k := r.Header.Get("Idempotency-Key")
	if !ValidReleaseText(k, 128) {
		return "", httpx.ChangeBad("请提供有效的 Idempotency-Key")
	}
	return k, nil
}
func AuthorizeChange(ctx context.Context, tx *sql.Tx, project, id, requested string) error {
	return store.AuthorizeChange(ctx, tx, project, id, requested, &httpx.ReleaseError{Status: 403, Message: "无权执行当前变更操作"})
}
