package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/approval"
	"hiops/internal/audit"
	"hiops/internal/httpx"

	"hiops/internal/iam/perm"
	"hiops/internal/release"
	"hiops/internal/store"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Service owns DAG workflows and scheduled workflow runs.
type Service struct {
	DB                *sql.DB
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ProjectAuth       func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	Releases          *release.Service
}

const FlowSchema = `
CREATE TABLE IF NOT EXISTS flow_templates(
 project_id text NOT NULL REFERENCES projects(id),id text NOT NULL,name text NOT NULL,revision integer NOT NULL,
 PRIMARY KEY(project_id,id), UNIQUE(project_id,name));
CREATE TABLE IF NOT EXISTS flow_versions(
 project_id text NOT NULL,template text NOT NULL,revision integer NOT NULL,spec jsonb NOT NULL,created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(project_id,template,revision), FOREIGN KEY(project_id,template) REFERENCES flow_templates(project_id,id));
CREATE TABLE IF NOT EXISTS flow_runs(
 project_id text NOT NULL,id text NOT NULL,template text NOT NULL,revision integer NOT NULL,owner_id text NOT NULL REFERENCES users(id),
 state text NOT NULL CHECK(state IN('running','cancelling','succeeded','cancelled','failed')),intent_key text NOT NULL,fingerprint text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),ended_at timestamptz,
 PRIMARY KEY(project_id,id),UNIQUE(project_id,owner_id,intent_key),FOREIGN KEY(project_id,template,revision) REFERENCES flow_versions(project_id,template,revision));
CREATE INDEX IF NOT EXISTS flow_active_runs ON flow_runs(project_id,id) WHERE state IN('running','cancelling');
CREATE TABLE IF NOT EXISTS flow_steps(
 project_id text NOT NULL,run_id text NOT NULL,key text NOT NULL,kind text NOT NULL,
 state text NOT NULL CHECK(state IN('pending','waiting','running','succeeded','failed','skipped')),
 release_id text UNIQUE REFERENCES relay_releases(id),change_id text REFERENCES change_plans(id),reason text NOT NULL DEFAULT '',
 PRIMARY KEY(project_id,run_id,key),FOREIGN KEY(project_id,run_id) REFERENCES flow_runs(project_id,id));
CREATE TABLE IF NOT EXISTS flow_events(seq bigserial PRIMARY KEY,project_id text NOT NULL,run_id text NOT NULL,step text NOT NULL,action text NOT NULL,
 actor text NOT NULL,reason text NOT NULL,at timestamptz NOT NULL DEFAULT now(),FOREIGN KEY(project_id,run_id) REFERENCES flow_runs(project_id,id));
CREATE INDEX IF NOT EXISTS flow_events_run ON flow_events(project_id,run_id,seq);
`

type flowNode struct {
	Key     string                `json:"key"`
	Kind    string                `json:"kind"`
	After   []string              `json:"after"`
	Release *release.ReleaseInput `json:"release,omitempty"`
}
type flowSpec struct {
	Name  string     `json:"name"`
	Steps []flowNode `json:"steps"`
}

func (f *flowSpec) normalize() error {
	f.Name = strings.TrimSpace(f.Name)
	if !httpx.ValidLabel(f.Name) || len(f.Steps) < 1 || len(f.Steps) > 100 {
		return httpx.ChangeBad("模板需要名称和 1 至 100 个步骤")
	}
	nodes := map[string]bool{}
	incoming := map[string]int{}
	children := map[string][]string{}
	for i := range f.Steps {
		n := &f.Steps[i]
		if !release.ApplicationSlug.MatchString(n.Key) || nodes[n.Key] {
			return httpx.ChangeBad("步骤标识不合法或重复")
		}
		nodes[n.Key] = true
		switch n.Kind {
		case "deploy":
			if n.Release == nil {
				return httpx.ChangeBad("部署步骤缺少固定输入")
			}
			if err := release.NormalizeReleaseInput(n.Release); err != nil {
				return err
			}
			if strings.EqualFold(n.Release.Environment, "production") {
				return httpx.ChangeBad("生产环境应使用已审批的变更步骤")
			}
		case "checkpoint", "change":
			if n.Release != nil {
				return httpx.ChangeBad("此步骤不接受部署参数")
			}
		default:
			return httpx.ChangeBad("步骤类型不受支持")
		}
		if n.After == nil {
			n.After = []string{}
		}
		sort.Strings(n.After)
		for j, k := range n.After {
			if k == n.Key || (j > 0 && k == n.After[j-1]) {
				return httpx.ChangeBad("自依赖或重复依赖")
			}
			incoming[n.Key]++
			children[k] = append(children[k], n.Key)
		}
	}
	queue := []string{}
	for _, n := range f.Steps {
		for _, k := range n.After {
			if !nodes[k] {
				return httpx.ChangeBad("前置步骤不存在")
			}
		}
		if incoming[n.Key] == 0 {
			queue = append(queue, n.Key)
		}
	}
	for i := 0; i < len(queue); i++ {
		for _, k := range children[queue[i]] {
			incoming[k]--
			if incoming[k] == 0 {
				queue = append(queue, k)
			}
		}
	}
	if len(queue) != len(f.Steps) {
		return httpx.ChangeBad("模板中存在循环依赖")
	}
	return nil
}
func (s *Service) RegisterFlows(m *http.ServeMux) {
	p := "/environments/{project}/workflows"
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p, Permission: perm.PermFlowWorkflowRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.listFlows)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/templates", Permission: perm.PermFlowWorkflowWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.saveFlow)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/runs", Permission: perm.PermFlowWorkflowExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.startFlow)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/runs/{run}", Permission: perm.PermFlowWorkflowRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.readFlow)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/runs/{run}/actions", AnyOf: []string{perm.PermFlowWorkflowExecute, perm.PermApprovalRequestDecide}, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.flowAction)
}
func (s *Service) listFlows(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx := r.Context()
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	defer tx.Rollback()
	id := r.PathValue("project")
	templates, e := store.ProjectRows(ctx, tx, `SELECT t.id,t.name,v.revision,v.spec,v.created_at AS "createdAt" FROM flow_versions v JOIN flow_templates t ON (t.project_id,t.id)=(v.project_id,v.template) WHERE t.project_id=$1 ORDER BY t.name,v.revision DESC`, id)
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	runs, e := store.ProjectRows(ctx, tx, `SELECT r.id,t.name,r.template,r.revision,r.state,r.owner_id AS owner,r.created_at AS "createdAt",r.ended_at AS "endedAt" FROM flow_runs r JOIN flow_templates t ON(t.project_id,t.id)=(r.project_id,r.template) WHERE r.project_id=$1 ORDER BY r.created_at DESC,r.id LIMIT 300`, id)
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InventoryError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"templates": templates, "runs": runs})
}
func (s *Service) saveFlow(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in struct {
		ID               string
		ExpectedRevision int
		Spec             flowSpec
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	if err := in.Spec.normalize(); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.LockReleaseProject(ctx, tx, p); e == nil {
		e = release.AuthorizeChange(ctx, tx, p, a.ID, "operator")
	}
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	for _, n := range in.Spec.Steps {
		if n.Release != nil {
			if _, _, er := approval.EnforceProtectedTargetHosts(ctx, tx, p, n.Release.Environment, "", n.Release.NodeIDs, false); er != nil {
				httpx.InventoryError(w, er)
				return
			}
			if _, e = release.ReadReleasePayload(ctx, tx, p, *n.Release); e != nil {
				httpx.InventoryError(w, e)
				return
			}
			if _, e = release.ReadReleaseTargets(ctx, tx, p, n.Release.Environment, n.Release.NodeIDs); e != nil {
				httpx.InventoryError(w, e)
				return
			}
		}
	}
	rev := 1
	if in.ID == "" {
		if in.ExpectedRevision != 0 {
			httpx.Fail(w, 409, "新模板的期望修订须为 0")
			return
		}
		in.ID = store.UID()
		_, e = tx.ExecContext(ctx, "INSERT INTO flow_templates VALUES($1,$2,$3,1)", p, in.ID, in.Spec.Name)
	} else {
		e = tx.QueryRowContext(ctx, "UPDATE flow_templates SET revision=revision+1 WHERE project_id=$1 AND id=$2 AND revision=$3 AND name=$4 RETURNING revision", p, in.ID, in.ExpectedRevision, in.Spec.Name).Scan(&rev)
		if errors.Is(e, sql.ErrNoRows) {
			e = httpx.ReleaseConflict("模板修订或名称不匹配")
		}
	}
	raw, _ := json.Marshal(in.Spec)
	if e == nil {
		_, e = tx.ExecContext(ctx, "INSERT INTO flow_versions(project_id,template,revision,spec) VALUES($1,$2,$3,$4)", p, in.ID, rev, string(raw))
	}
	if e == nil {
		e = audit.Record(ctx, tx, p, a.ID, "workflow.version", in.ID)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	httpx.WriteJSON(w, 201, map[string]any{"id": in.ID, "revision": rev})
}
func flowEvent(ctx context.Context, tx *sql.Tx, p, id, step, action, actor, reason string) error {
	_, e := tx.ExecContext(ctx, "INSERT INTO flow_events(project_id,run_id,step,action,actor,reason) VALUES($1,$2,$3,$4,$5,$6)", p, id, step, action, actor, reason)
	return e
}
func (s *Service) startFlow(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in struct {
		Template string
		Revision int
		Changes  map[string]string
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	key, e := release.ChangeKey(r)
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.LockReleaseProject(ctx, tx, p); e == nil {
		e = release.AuthorizeChange(ctx, tx, p, a.ID, "operator")
	}
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	raw, _ := json.Marshal(in)
	fp := release.ReleaseHash(raw)
	var id, prev string
	e = tx.QueryRowContext(ctx, "SELECT id,fingerprint FROM flow_runs WHERE project_id=$1 AND owner_id=$2 AND intent_key=$3", p, a.ID, key).Scan(&id, &prev)
	if e == nil {
		if fp != prev {
			httpx.Fail(w, 409, "请求键已用于其他编排")
			return
		}
		httpx.WriteJSON(w, 200, map[string]string{"id": id})
		return
	}
	if !errors.Is(e, sql.ErrNoRows) {
		httpx.InventoryError(w, e)
		return
	}
	var spec flowSpec
	e = tx.QueryRowContext(ctx, "SELECT spec FROM flow_versions WHERE project_id=$1 AND template=$2 AND revision=$3", p, in.Template, in.Revision).Scan(&raw)
	if e == nil {
		e = json.Unmarshal(raw, &spec)
	}
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	id, e = insertFlowRun(ctx, tx, p, a.ID, in.Template, in.Revision, key, fp, spec, in.Changes, nil, "已固定模板版本与运行输入")
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	httpx.WriteJSON(w, 201, map[string]string{"id": id})
}
func (s *Service) readFlow(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx, p, id := r.Context(), r.PathValue("project"), r.PathValue("run")
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	defer tx.Rollback()
	run, e := store.ProjectRows(ctx, tx, `SELECT r.id,r.owner_id AS owner,r.state,r.revision,COALESCE(r.execution_spec,v.spec) AS spec,r.created_at AS "createdAt" FROM flow_runs r JOIN flow_versions v ON(v.project_id,v.template,v.revision)=(r.project_id,r.template,r.revision) WHERE r.project_id=$1 AND r.id=$2`, p, id)
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	if len(run) == 0 {
		httpx.Fail(w, 404, "编排运行不存在")
		return
	}
	steps, e := store.ProjectRows(ctx, tx, `SELECT key,kind,state,release_id AS "releaseId",change_id AS "changeId",reason FROM flow_steps WHERE project_id=$1 AND run_id=$2 ORDER BY key`, p, id)
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	events, e := store.ProjectRows(ctx, tx, "SELECT f.seq,f.step,f.action,COALESCE(u.name,f.actor) AS actor,f.reason,f.at FROM flow_events f LEFT JOIN iam_users u ON u.id=f.actor WHERE f.project_id=$1 AND f.run_id=$2 ORDER BY f.seq", p, id)
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InventoryError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"run": run[0], "steps": steps, "events": events})
}
func (s *Service) flowAction(w http.ResponseWriter, r *http.Request) {
	var in struct{ Action, Key, Reason string }
	if !httpx.Decode(w, r, &in) {
		return
	}
	role := "admin"
	if in.Action == "cancel" {
		role = "operator"
	} else if in.Action != "approve" && in.Action != "reject" {
		httpx.Fail(w, 422, "未知操作")
		return
	}
	if !httpx.ChangeReason(in.Reason) {
		httpx.Fail(w, 422, "需要操作依据")
		return
	}
	a, ok := s.ProjectAuth(w, r, role)
	if !ok {
		return
	}
	ctx, p, id := r.Context(), r.PathValue("project"), r.PathValue("run")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.LockReleaseProject(ctx, tx, p); e == nil {
		e = release.AuthorizeChange(ctx, tx, p, a.ID, role)
	}
	var state, owner string
	if e == nil {
		e = tx.QueryRowContext(ctx, "SELECT state,owner_id FROM flow_runs WHERE project_id=$1 AND id=$2 FOR UPDATE", p, id).Scan(&state, &owner)
	}
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	if state != "running" {
		httpx.Fail(w, 409, "编排当前状态不允许该操作")
		return
	}
	if in.Action == "cancel" {
		_, e = tx.ExecContext(ctx, "UPDATE flow_runs SET state='cancelling' WHERE project_id=$1 AND id=$2", p, id)
	} else {
		if a.ID == owner {
			httpx.Fail(w, 403, "检查点需要独立的环境管理员")
			return
		}
		next := "succeeded"
		if in.Action == "reject" {
			next = "failed"
		}
		var key string
		e = tx.QueryRowContext(ctx, "UPDATE flow_steps SET state=$4,reason=$5 WHERE project_id=$1 AND run_id=$2 AND key=$3 AND state='waiting' AND kind='checkpoint' RETURNING key", p, id, in.Key, next, in.Reason).Scan(&key)
		if errors.Is(e, sql.ErrNoRows) {
			e = httpx.ReleaseConflict("步骤未在等待独立复核")
		}
	}
	if e == nil {
		e = flowEvent(ctx, tx, p, id, in.Key, in.Action, a.ID, in.Reason)
	}
	if e == nil {
		e = audit.Record(ctx, tx, p, a.ID, "workflow."+in.Action, id)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]string{"id": id})
}

type flowStatus struct{ state, release, change string }

func (s *Service) AdvanceFlow(ctx context.Context, p, id string) error {
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = store.LockReleaseProject(ctx, tx, p); e != nil {
		return e
	}
	var state, owner string
	var raw []byte
	e = tx.QueryRowContext(ctx, `SELECT r.state,r.owner_id,COALESCE(r.execution_spec,v.spec) FROM flow_runs r JOIN flow_versions v ON(v.project_id,v.template,v.revision)=(r.project_id,r.template,r.revision) WHERE r.project_id=$1 AND r.id=$2 FOR UPDATE OF r`, p, id).Scan(&state, &owner, &raw)
	if e != nil {
		return e
	}
	if state != "running" && state != "cancelling" {
		return nil
	}
	var spec flowSpec
	if e = json.Unmarshal(raw, &spec); e != nil {
		return e
	}
	rows, e := tx.QueryContext(ctx, `SELECT s.key,s.state,COALESCE(r.status,''),COALESCE(c.state,'') FROM flow_steps s LEFT JOIN release_records r ON r.id=s.release_id LEFT JOIN release_change_plans c ON c.id=s.change_id WHERE s.project_id=$1 AND s.run_id=$2`, p, id)
	if e != nil {
		return e
	}
	m := map[string]flowStatus{}
	for rows.Next() {
		var key string
		var v flowStatus
		if e = rows.Scan(&key, &v.state, &v.release, &v.change); e != nil {
			break
		}
		m[key] = v
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		return e
	}
	set := func(k, newState, release, reason string) error {
		_, x := tx.ExecContext(ctx, "UPDATE flow_steps SET state=$4,release_id=COALESCE(NULLIF($5,''),release_id),reason=$6 WHERE project_id=$1 AND run_id=$2 AND key=$3", p, id, k, newState, release, reason)
		if x == nil {
			x = flowEvent(ctx, tx, p, id, k, newState, "worker", reason)
		}
		v := m[k]
		v.state = newState
		m[k] = v
		return x
	}
	failed := false
	for _, n := range spec.Steps {
		v := m[n.Key]
		if v.state == "running" {
			switch v.release {
			case "succeeded":
				e = set(n.Key, "succeeded", "", "节点执行已确认")
			case "failed", "cancelled":
				e = set(n.Key, "failed", "", "发布未成功")
			}
		} else if v.state == "waiting" && n.Kind == "change" {
			switch v.change {
			case "accepted":
				e = set(n.Key, "succeeded", "", "关联变更已验收")
			case "failed", "rejected", "cancelled":
				e = set(n.Key, "failed", "", "关联变更未通过")
			}
		}
		if e != nil {
			return e
		}
		failed = failed || m[n.Key].state == "failed"
	}
	for _, n := range spec.Steps {
		v := m[n.Key]
		if (state == "cancelling" || failed) && (v.state == "pending" || v.state == "waiting") {
			if e = set(n.Key, "skipped", "", "已停止放行后续步骤"); e != nil {
				return e
			}
			continue
		}
		if v.state != "pending" {
			continue
		}
		ready := true
		for _, k := range n.After {
			if m[k].state != "succeeded" {
				ready = false
				break
			}
		}
		if !ready {
			continue
		}
		if n.Kind == "checkpoint" || n.Kind == "change" {
			if e = set(n.Key, "waiting", "", "等待环境复核或变更结果"); e != nil {
				return e
			}
			continue
		}
		input := *n.Release
		if _, _, err := approval.EnforceProtectedTargetHosts(ctx, tx, p, input.Environment, "", input.NodeIDs, false); err != nil {
			var business *httpx.ReleaseError
			if !errors.As(err, &business) {
				return err
			}
			failed = true
			if e = set(n.Key, "failed", "", business.Message); e != nil {
				return e
			}
			continue
		}
		if e = release.AuthorizeChange(ctx, tx, p, owner, "operator"); e != nil {
			var r *httpx.ReleaseError
			if errors.Is(e, sql.ErrNoRows) || errors.As(e, &r) {
				failed = true
				if e = set(n.Key, "failed", "", "运行发起人的环境权限已撤销"); e != nil {
					return e
				}
				continue
			}
			return e
		}
		payload, err := release.ReadReleasePayload(ctx, tx, p, input)
		var targets []release.ReleaseTarget
		if err == nil {
			targets, err = release.ReadReleaseTargets(ctx, tx, p, input.Environment, input.NodeIDs)
		}
		if err != nil {
			var business *httpx.ReleaseError
			if !errors.As(err, &business) {
				return err
			}
			failed = true
			if e = set(n.Key, "failed", "", business.Message); e != nil {
				return e
			}
			continue
		}
		key := "flow-" + id + "-" + n.Key
		rid, err := s.Releases.InsertRelease(ctx, tx, p, owner, key, release.ReleaseHash([]byte(key)), "deploy", "", input, payload, targets)
		if err != nil {
			var b *httpx.ReleaseError
			if !errors.As(err, &b) {
				return err
			}
			failed = true
			if e = set(n.Key, "failed", "", b.Message); e != nil {
				return e
			}
			continue
		}
		if e = set(n.Key, "running", rid, "已受理节点发布"); e != nil {
			return e
		}
	}
	terminal := true
	for _, x := range m {
		if x.state == "pending" || x.state == "waiting" || x.state == "running" {
			terminal = false
		}
		if x.state == "failed" {
			failed = true
		}
	}
	if terminal {
		next := "succeeded"
		if state == "cancelling" {
			next = "cancelled"
		}
		if failed {
			next = "failed"
		}
		if _, e = tx.ExecContext(ctx, "UPDATE flow_runs SET state=$3,ended_at=now() WHERE project_id=$1 AND id=$2", p, id, next); e != nil {
			return e
		}
		if e = flowEvent(ctx, tx, p, id, "", next, "worker", "编排已终结"); e != nil {
			return e
		}
		if e = audit.Record(ctx, tx, p, "worker", "workflow."+next, id); e != nil {
			return e
		}
	}
	return tx.Commit()
}

func (s *Service) RunWorkflowReconciliation(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			rows, e := s.DB.QueryContext(ctx, "SELECT project_id,id FROM flow_runs WHERE state IN('running','cancelling') ORDER BY project_id,id")
			if e != nil {
				continue
			}
			var batch [][2]string
			for rows.Next() {
				var k [2]string
				if rows.Scan(&k[0], &k[1]) == nil {
					batch = append(batch, k)
				}
			}
			_ = rows.Err()
			rows.Close()
			for _, k := range batch {
				if ctx.Err() != nil {
					return
				}
				if err := s.AdvanceFlow(ctx, k[0], k[1]); err != nil && ctx.Err() == nil {
					fmt.Printf("workflow %s reconciliation: %v\n", k[1], err)
				}
			}
		}
	}
}
