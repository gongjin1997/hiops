package release

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
	"net/http"
	"strings"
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

const changeQuery = `SELECT p.id,p.requester,u.name,p.state,p.revision,p.next_batch,COALESCE(p.active_release,''),COALESCE(r.status,''),COALESCE(p.plan_kind,'release'),COALESCE(p.plan_ref,''),COALESCE(p.plan_digest,''),COALESCE(p.plan_summary,'{}'::jsonb),COALESCE(p.approved_digest,''),p.spec,p.created_at FROM release_change_plans p JOIN iam_users u ON u.id=p.requester LEFT JOIN release_records r ON r.id=p.active_release `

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
func (c changeSpec) input(nodes []string) ReleaseInput {
	return ReleaseInput{PackageFormat: c.PackageFormat, Name: c.Name, Application: c.Application, Environment: c.Environment, ArtifactID: c.ArtifactID, ConfigVersionID: c.ConfigVersionID, NodeIDs: append([]string(nil), nodes...)}
}
func (s *Service) RegisterChanges(m *http.ServeMux) {
	p := "/environments/{project}/changes"
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p, Permission: perm.PermReleaseRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.changesList)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p, Permission: perm.PermReleaseChangeCreate, Scope: httpx.ScopeApplication, EnvParam: "project"}, s.changesCreate)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/{change}", Permission: perm.PermReleaseRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.changesDetail)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/{change}/actions", AnyOf: []string{perm.PermApprovalRequestDecide, perm.PermReleaseChangeExec, perm.PermReleaseChangeAccept, perm.PermReleaseChangeCreate}, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.changesAct)
	s.registerChangeExtensionRoutes(m)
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
	rows, e = tx.QueryContext(ctx, "SELECT b.batch,b.release_id,r.status FROM release_change_batches b JOIN release_records r ON r.id=b.release_id WHERE b.plan_id=$1 ORDER BY b.batch", p.ID)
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
func recordDecision(ctx context.Context, tx *sql.Tx, p changePlan, project, actor, action, reason string) error {
	_, e := tx.ExecContext(ctx, "INSERT INTO release_change_decisions(plan_id,actor,action,reason,revision) VALUES($1,$2,$3,$4,$5)", p.ID, actor, action, reason, p.Revision)
	if e != nil {
		return e
	}
	return audit.Record(ctx, tx, project, actor, "change."+action, p.ID)
}
func (s *Service) changesCreate(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var c changeSpec
	if !httpx.Decode(w, r, &c) {
		return
	}
	k, e := ChangeKey(r)
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	c.Name = strings.TrimSpace(c.Name)
	c.Application = strings.TrimSpace(c.Application)
	c.Environment = strings.TrimSpace(c.Environment)
	c.PlanKind = strings.TrimSpace(c.PlanKind)
	if c.PlanKind == "" {
		c.PlanKind = "release"
	}
	c.PlanRef = strings.TrimSpace(c.PlanRef)
	c.PlanDigest = strings.ToLower(strings.TrimSpace(c.PlanDigest))
	isExternalPlan := c.PlanKind == "delivery_plan" || c.PlanKind == "workflow_run" || c.PlanKind == "ops_job"
	if isExternalPlan {
		if !ValidReleaseText(c.Name, 160) || !httpx.ChangeReason(c.Rationale) || !httpx.ChangeReason(c.Acceptance) {
			httpx.Fail(w, 422, "填写变更名称、变更理由和验收标准")
			return
		}
		if len(c.PlanDigest) < 16 || c.PlanRef == "" {
			httpx.Fail(w, 422, "非发布类计划变更单必须绑定计划对象（planRef）与计划摘要（planDigest）")
			return
		}
	} else {
		if c.PlanKind != "release" {
			httpx.Fail(w, 422, "不支持的计划类型: "+c.PlanKind)
			return
		}
		if !httpx.ChangeReason(c.Rationale) || !httpx.ChangeReason(c.Acceptance) || len(c.Batches) < 1 || len(c.Batches) > 20 {
			httpx.Fail(w, 422, "填写变更理由和验收标准，并指定 1 至 20 个批次")
			return
		}
		seen := map[string]bool{}
		for i, b := range c.Batches {
			in := c.input(b)
			if e = NormalizeReleaseInput(&in); e != nil {
				httpx.ChangeHTTP(w, e)
				return
			}
			for _, id := range in.NodeIDs {
				if seen[id] {
					httpx.Fail(w, 422, "同一节点不能重复进入批次")
					return
				}
				seen[id] = true
			}
			c.Batches[i] = in.NodeIDs
		}
		c.PlanDigest = ComputeReleaseChangeDigest(c)
	}
	ctx := r.Context()
	project := r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.LockReleaseProject(ctx, tx, project); e == nil {
		e = AuthorizeChange(ctx, tx, project, a.ID, "operator")
	}
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	spec, _ := json.Marshal(c)
	fp := ReleaseHash(spec)
	var existing, prior string
	e = tx.QueryRowContext(ctx, "SELECT id,fingerprint FROM release_change_plans WHERE project_id=$1 AND requester=$2 AND intent_key=$3", project, a.ID, k).Scan(&existing, &prior)
	if e == nil {
		if fp != prior {
			httpx.Fail(w, 409, "同一请求键已用于其他变更内容")
			return
		}
		httpx.WriteJSON(w, 200, map[string]string{"id": existing})
		return
	}
	if !errors.Is(e, sql.ErrNoRows) {
		httpx.ChangeHTTP(w, e)
		return
	}
	if !isExternalPlan {
		if e = httpx.BindApplication(ctx, tx, project, c.Application); e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		in := c.input(c.Batches[0])
		if _, e = ReadReleasePayloadWithKey(ctx, tx, project, in, s.CredentialKey); e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		for _, b := range c.Batches {
			if _, e = ReadReleaseTargets(ctx, tx, project, c.Environment, b); e != nil {
				httpx.ChangeHTTP(w, e)
				return
			}
		}
	}
	summaryBytes := c.PlanSummary
	if len(summaryBytes) == 0 {
		summaryBytes = []byte("{}")
	}
	p := changePlan{ID: store.UID(), State: "submitted", Revision: 1, PlanKind: c.PlanKind, PlanRef: c.PlanRef, PlanDigest: c.PlanDigest}
	_, e = tx.ExecContext(ctx, `INSERT INTO release_change_plans(
 id,project_id,requester,intent_key,fingerprint,spec,state,plan_kind,plan_ref,plan_digest,plan_summary
) VALUES($1,$2,$3,$4,$5,$6,'submitted',$7,$8,$9,$10)`,
		p.ID, project, a.ID, k, fp, string(spec), c.PlanKind, c.PlanRef, c.PlanDigest, string(summaryBytes))
	if e == nil {
		e = recordDecision(ctx, tx, p, project, a.ID, "submit", c.Rationale)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	httpx.WriteJSON(w, 201, map[string]string{"id": p.ID})
}
func (s *Service) changesAct(w http.ResponseWriter, r *http.Request) {
	var cmd struct {
		Action, Reason string
		Revision       int
	}
	if !httpx.Decode(w, r, &cmd) {
		return
	}
	s.executeChangeAction(w, r, cmd.Action, cmd.Reason, cmd.Revision)
}

func (s *Service) executeChangeAction(w http.ResponseWriter, r *http.Request, action, reason string, revision int) {
	cmd := struct {
		Action, Reason string
		Revision       int
	}{Action: action, Reason: reason, Revision: revision}
	role := "operator"
	if cmd.Action == "approve" || cmd.Action == "reject" || cmd.Action == "accept" {
		role = "admin"
	}
	a, ok := s.ProjectAuth(w, r, role)
	if !ok {
		return
	}
	k, e := ChangeKey(r)
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	if cmd.Revision < 1 || !httpx.ChangeReason(cmd.Reason) {
		httpx.Fail(w, 422, "请提交当前修订号及操作说明")
		return
	}
	ctx, project, id := r.Context(), r.PathValue("project"), r.PathValue("change")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.LockReleaseProject(ctx, tx, project); e == nil {
		e = AuthorizeChange(ctx, tx, project, a.ID, role)
	}
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	p, e := scanChange(tx.QueryRowContext(ctx, changeQuery+" WHERE p.project_id=$1 AND p.id=$2 FOR UPDATE OF p", project, id))
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	raw, _ := json.Marshal(cmd)
	fp := ReleaseHash(raw)
	var old string
	e = tx.QueryRowContext(ctx, "SELECT fingerprint FROM release_change_command_keys WHERE plan_id=$1 AND actor=$2 AND key=$3", id, a.ID, k).Scan(&old)
	if e == nil {
		if old != fp {
			httpx.Fail(w, 409, "重复的请求键包含不同指令")
			return
		}
		httpx.WriteJSON(w, 200, p)
		return
	}
	if !errors.Is(e, sql.ErrNoRows) {
		httpx.ChangeHTTP(w, e)
		return
	}
	if cmd.Revision != p.Revision {
		httpx.Fail(w, 409, "变更已被其他操作者修改，请刷新")
		return
	}
	conflict := func() { httpx.Fail(w, 409, "当前状态不允许此操作") }
	switch cmd.Action {
	case "approve", "reject":
		if p.State != "submitted" {
			conflict()
			return
		}
		p.State = "approved"
		if cmd.Action == "approve" {
			if p.PlanDigest == "" && (p.PlanKind == "" || p.PlanKind == "release") {
				p.PlanDigest = ComputeReleaseChangeDigest(p.Spec)
			}
			p.ApprovedDigest = p.PlanDigest
		} else {
			p.State = "rejected"
		}
	case "start":
		if p.State != "approved" && p.State != "paused" {
			conflict()
			return
		}
		if p.PlanKind != "" && p.PlanKind != "release" {
			httpx.Fail(w, 409, "请前往对应交付工程或编排计划中引用该已批准变更单启动执行")
			return
		}
		if p.ApprovedDigest != "" && !strings.EqualFold(p.ApprovedDigest, ComputeReleaseChangeDigest(p.Spec)) {
			httpx.Fail(w, 409, "变更计划内容与批准时的摘要不一致，请重新审批（问题 38）")
			return
		}
		if p.Next >= len(p.Spec.Batches) {
			conflict()
			return
		}
		input := p.Spec.input(p.Spec.Batches[p.Next])
		payload, e := ReadReleasePayloadWithKey(ctx, tx, project, input, s.CredentialKey)
		if e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		targets, e := ReadReleaseTargets(ctx, tx, project, input.Environment, input.NodeIDs)
		if e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		if _, e = tx.ExecContext(ctx, "SELECT set_config('hiops.change_plan',$1,true)", id); e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		release, e := s.InsertRelease(ctx, tx, project, a.ID, "change-"+id+"-"+fmt.Sprint(p.Next), fp, "deploy", "", input, payload, targets)
		if e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		if _, e = tx.ExecContext(ctx, "INSERT INTO release_change_batches VALUES($1,$2,$3)", id, p.Next, release); e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		p.Active = release
		p.Next++
		p.State = "running"
	case "retry-batch":
		if p.State != "failed" || p.Next <= 0 || p.Next > len(p.Spec.Batches) {
			conflict()
			return
		}
		if p.PlanKind != "" && p.PlanKind != "release" {
			conflict()
			return
		}
		if p.ApprovedDigest != "" && !strings.EqualFold(p.ApprovedDigest, ComputeReleaseChangeDigest(p.Spec)) {
			httpx.Fail(w, 409, "变更计划摘要与批准记录不一致，无法重试批次")
			return
		}
		batchIdx := p.Next - 1
		input := p.Spec.input(p.Spec.Batches[batchIdx])
		payload, e := ReadReleasePayloadWithKey(ctx, tx, project, input, s.CredentialKey)
		if e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		targets, e := ReadReleaseTargets(ctx, tx, project, input.Environment, input.NodeIDs)
		if e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		if _, e = tx.ExecContext(ctx, "SELECT set_config('hiops.change_plan',$1,true)", id); e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		// Temporarily allow trigger to accept retry-batch from failed state by verifying inside tx:
		// update state to paused before InsertRelease so DB trigger sees valid state in this tx!
		if _, e = tx.ExecContext(ctx, "UPDATE release_change_plans SET state='paused' WHERE id=$1", id); e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		relID, e := s.InsertRelease(ctx, tx, project, a.ID, fmt.Sprintf("change-%s-%d-r%d", id, batchIdx, p.Revision+1), fp, "deploy", "", input, payload, targets)
		if e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO release_change_batches(plan_id,batch,release_id) VALUES($1,$2,$3)
 ON CONFLICT(plan_id,batch) DO UPDATE SET release_id=EXCLUDED.release_id`, id, batchIdx, relID); e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
		p.Active = relID
		p.State = "running"
	case "abandon-remaining":
		if p.State != "paused" && p.State != "failed" {
			conflict()
			return
		}
		hasSucceededBatch := false
		var succCount int
		if qerr := tx.QueryRowContext(ctx, `SELECT count(*) FROM release_change_batches b JOIN release_records r ON r.id=b.release_id WHERE b.plan_id=$1 AND r.status='succeeded'`, id).Scan(&succCount); qerr == nil && succCount > 0 {
			hasSucceededBatch = true
		}
		p.Next = len(p.Spec.Batches)
		if hasSucceededBatch {
			p.State = "review"
		} else {
			p.State = "cancelled"
		}
	case "check":
		if p.State != "running" {
			conflict()
			return
		}
		switch p.ActiveStatus {
		case "succeeded":
			if p.Next < len(p.Spec.Batches) {
				p.State = "paused"
			} else {
				p.State = "review"
			}
		case "failed", "cancelled":
			p.State = "failed"
		default:
			httpx.Fail(w, 409, "节点作业尚未终结")
			return
		}
	case "accept":
		if p.State != "review" {
			conflict()
			return
		}
		p.State = "accepted"
	case "cancel":
		if p.State != "submitted" && p.State != "approved" && p.State != "paused" {
			httpx.Fail(w, 409, "在途批次须先在发布详情取消并核对结果")
			return
		}
		p.State = "cancelled"
	default:
		httpx.Fail(w, 422, "未知变更操作")
		return
	}
	p.Revision++
	_, e = tx.ExecContext(ctx, "UPDATE release_change_plans SET revision=$2,state=$3,next_batch=$4,active_release=NULLIF($5,''),approved_digest=CASE WHEN approved_digest='' THEN $6 ELSE approved_digest END,updated_at=now() WHERE id=$1", id, p.Revision, p.State, p.Next, p.Active, p.ApprovedDigest)
	if e == nil {
		_, e = tx.ExecContext(ctx, "INSERT INTO release_change_command_keys VALUES($1,$2,$3,$4)", id, a.ID, k, fp)
	}
	if e == nil {
		e = recordDecision(ctx, tx, p, project, a.ID, cmd.Action, cmd.Reason)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	httpx.WriteJSON(w, 200, p)
}
