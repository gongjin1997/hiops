package release

import (
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
	"net/http"
	"time"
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

type changeSpec struct {
	PackageFormat   string          `json:"packageFormat,omitempty"`
	Name            string          `json:"name"`
	Application     string          `json:"application"`
	Environment     string          `json:"environment"`
	ArtifactID      string          `json:"artifactId"`
	ConfigVersionID string          `json:"configVersionId"`
	Rationale       string          `json:"rationale"`
	Acceptance      string          `json:"acceptance"`
	Batches         [][]string      `json:"batches"`
	PlanKind        string          `json:"planKind,omitempty"`
	PlanRef         string          `json:"planRef,omitempty"`
	PlanDigest      string          `json:"planDigest,omitempty"`
	PlanSummary     json.RawMessage `json:"planSummary,omitempty"`
}
type changePlan struct {
	ID             string          `json:"id"`
	Requester      string          `json:"requester"`
	RequesterName  string          `json:"requesterName"`
	State          string          `json:"state"`
	Revision       int             `json:"revision"`
	Next           int             `json:"nextBatch"`
	Active         string          `json:"activeRelease,omitempty"`
	ActiveStatus   string          `json:"activeStatus,omitempty"`
	PlanKind       string          `json:"planKind"`
	PlanRef        string          `json:"planRef,omitempty"`
	PlanDigest     string          `json:"planDigest,omitempty"`
	PlanSummary    json.RawMessage `json:"planSummary,omitempty"`
	ApprovedDigest string          `json:"approvedDigest,omitempty"`
	Spec           changeSpec      `json:"spec"`
	Created        time.Time       `json:"createdAt"`
}
type changeDecision struct {
	Action   string    `json:"action"`
	Actor    string    `json:"actor"`
	Reason   string    `json:"reason"`
	Revision int       `json:"revision"`
	At       time.Time `json:"at"`
}
type changeBatch struct {
	Index     int    `json:"index"`
	ReleaseID string `json:"releaseId"`
	State     string `json:"state"`
}

const changeQuery = `SELECT p.id,p.requester,u.name,p.state,p.revision,p.next_batch,COALESCE(r.id,''),COALESCE(r.status,''),COALESCE(p.plan_kind,'release'),COALESCE(p.plan_ref,''),COALESCE(p.plan_digest,''),COALESCE(p.plan_summary,'{}'::jsonb),COALESCE(p.approved_digest,''),p.spec,p.created_at FROM release_change_plans p JOIN iam_users u ON u.id=p.requester LEFT JOIN release_records r ON r.id=p.active_release AND r.project_id=p.project_id `

func scanChange(row interface{ Scan(...any) error }) (changePlan, error) {
	var p changePlan
	var b, sumB []byte
	err := row.Scan(&p.ID, &p.Requester, &p.RequesterName, &p.State, &p.Revision, &p.Next, &p.Active, &p.ActiveStatus, &p.PlanKind, &p.PlanRef, &p.PlanDigest, &sumB, &p.ApprovedDigest, &b, &p.Created)
	if err == nil {
		if len(sumB) > 0 {
			p.PlanSummary = sumB
		}
		err = json.Unmarshal(b, &p.Spec)
	}
	return p, err
}
func ChangeKey(r *http.Request) (string, error) {
	k := r.Header.Get("Idempotency-Key")
	if !ValidReleaseText(k, 128) {
		return "", httpx.ChangeBad("请提供有效的 Idempotency-Key")
	}
	return k, nil
}
func (s *Service) RegisterChanges(m *http.ServeMux) {
	// Z7 第 4 条：变更单不再作为执行前置条件，已有历史数据仅保留只读查询。
	p := "/environments/{project}/changes"
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p, Response: []changePlan{}, Permission: perm.PermReleaseRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询历史变更单列表"}, s.changesList)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/{change}", Response: struct {
		Plan    changePlan       `json:"plan"`
		History []changeDecision `json:"history"`
		Batches []changeBatch    `json:"batches"`
	}{}, Permission: perm.PermReleaseRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "获取历史变更单详情"}, s.changesDetail)
}
func (s *Service) changesList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	rows, e := s.DB.QueryContext(r.Context(), changeQuery+" WHERE p.project_id=$1 ORDER BY p.created_at DESC,p.id", r.PathValue("project"))
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	defer rows.Close()
	a := []changePlan{}
	for rows.Next() {
		p, e := scanChange(rows)
		if e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		a = append(a, p)
	}
	if e = rows.Err(); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	httpx.WriteJSON(w, 200, a)
}
func (s *Service) changesDetail(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx := r.Context()
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	defer tx.Rollback()
	p, e := scanChange(tx.QueryRowContext(ctx, changeQuery+" WHERE p.project_id=$1 AND p.id=$2", r.PathValue("project"), r.PathValue("change")))
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	rows, e := tx.QueryContext(ctx, `SELECT d.action,COALESCE(u.name,d.actor),d.reason,d.revision,d.created_at FROM release_change_decisions d LEFT JOIN iam_users u ON u.id=d.actor WHERE d.plan_id=$1 ORDER BY d.revision`, p.ID)
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	history := []changeDecision{}
	for rows.Next() {
		var v changeDecision
		if e = rows.Scan(&v.Action, &v.Actor, &v.Reason, &v.Revision, &v.At); e != nil {
			break
		}
		history = append(history, v)
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	rows, e = tx.QueryContext(ctx, "SELECT b.batch,b.release_id,r.status FROM release_change_batches b JOIN release_records r ON r.id=b.release_id AND r.project_id=$2 WHERE b.plan_id=$1 ORDER BY b.batch", p.ID, r.PathValue("project"))
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	batches := []changeBatch{}
	for rows.Next() {
		var v changeBatch
		if e = rows.Scan(&v.Index, &v.ReleaseID, &v.State); e != nil {
			break
		}
		batches = append(batches, v)
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"plan": p, "history": history, "batches": batches})
}
func AuthorizeChange(ctx context.Context, tx *sql.Tx, project, id, requested string) error {
	return store.AuthorizeChange(ctx, tx, project, id, requested, &httpx.ReleaseError{Status: 403, Message: "无权执行当前变更操作"})
}
