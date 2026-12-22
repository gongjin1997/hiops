package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/node"
	"hiops/internal/openapi"
	"hiops/internal/release"
	"hiops/internal/store"
)

func init() {
	schemas := map[string]any{}
	reflected := openapi.NewReflector(schemas)
	reflected.Schema(struct {
		TemplateSave   FlowTemplateSaveRequest
		RunStart       FlowRunStartRequest
		RunAction      FlowRunActionRequest
		RunNamedAction FlowRunNamedActionRequest
		ScheduleCreate FlowScheduleCreateRequest
	}{})
	openapi.RegisterFragment(openapi.Fragment{
		Name: "flow_api_v1", Reflected: reflected,
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST /environments/{project}/schedules/{schedule}/runs": {SuccessStatus: "201", AdditionalSuccess: []string{"200"}, QueryParameters: []map[string]any{openapi.RequestKey(true)}},
			"POST /environments/{project}/workflows/templates": {
				RequestSchema: "FlowTemplateSaveRequest",
				SuccessStatus: "201",
			},
			"POST /environments/{project}/workflows/runs": {
				RequestSchema: "FlowRunStartRequest", AdditionalSuccess: []string{"200"}, QueryParameters: []map[string]any{openapi.RequestKey(true)},
				SuccessStatus: "201",
			},
			"POST /environments/{project}/workflows/runs/{run}/actions": {
				Description:   "retry 与 resume 是相同重试操作的别名。成功后按原运行编号查询，运行事件记为 retry，环境审计记为 workflow.retry。",
				RequestSchema: "FlowRunActionRequest",
			},
			"POST /environments/{project}/workflows/runs/{run}/actions/retry": {
				Description:   "retry 与 resume 是相同重试操作的别名。成功后按原运行编号查询，运行事件记为 retry，环境审计记为 workflow.retry。",
				RequestSchema: "FlowRunNamedActionRequest",
			},
			"POST /environments/{project}/workflows/runs/{run}/actions/resume": {
				Description:   "retry 与 resume 是相同重试操作的别名。成功后按原运行编号查询，运行事件记为 retry，环境审计记为 workflow.retry。",
				RequestSchema: "FlowRunNamedActionRequest",
			},
			"POST /environments/{project}/schedules": {
				RequestSchema: "FlowScheduleCreateRequest",
				SuccessStatus: "201",
			},
			"PUT /environments/{project}/schedules/{schedule}": {
				RequestSchema: "FlowScheduleCreateRequest",
			},
		},
	})
}

// Service owns DAG workflows and scheduled workflow runs.
type Service struct {
	DB     *sql.DB
	Routes *httpx.RouteRegistry

	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	Releases    *release.Service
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

// FlowStepSpec defines one DAG step inside a workflow template (G01).
type FlowStepSpec struct {
	Key               string                `json:"key" label:"步骤标识" required:"true" minLength:"1" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	Kind              string                `json:"kind" label:"步骤类型" required:"true" enum:"deploy,delivery_plan,checkpoint,change"`
	After             []string              `json:"after" label:"前置依赖步骤标识列表"`
	Release           *release.ReleaseInput `json:"release,omitempty" label:"部署发布输入"`
	DeliveryProjectID string                `json:"deliveryProjectId,omitempty" label:"关联交付工程编号"`
}

// FlowTemplateSpec defines a DAG workflow template revision (G01).
type FlowTemplateSpec struct {
	Name  string         `json:"name" label:"编排模板名称" required:"true" minLength:"1" maxLength:"150"`
	Steps []FlowStepSpec `json:"steps" label:"编排步骤列表" required:"true"`
}

// FlowTemplateSaveRequest is the request payload for POST /environments/{project}/workflows/templates (G01).
type FlowTemplateSaveRequest struct {
	ID               string           `json:"id,omitempty" label:"编排模板编号" desc:"新建模板时留空，更新已有模板时填写模板编号"`
	ExpectedRevision int              `json:"expectedRevision,omitempty" label:"期望修订号" minimum:"0" desc:"新建模板时为 0，更新模板时须匹配当前最新修订号"`
	Spec             FlowTemplateSpec `json:"spec" label:"编排模板定义" required:"true"`
}

// FlowRunStartRequest is the request payload for POST /environments/{project}/workflows/runs (G01).
type FlowRunStartRequest struct {
	Template string            `json:"template" label:"编排模板编号" required:"true" minLength:"1"`
	Revision int               `json:"revision" label:"编排模板修订号" required:"true" minimum:"1"`
	Changes  map[string]string `json:"changes,omitempty" label:"变更步骤关联变更单映射" desc:"键为 change 类型步骤标识，值为同环境有效变更单编号"`
	// R-08: like a schedule, a run started by hand can override a deploy step's
	// artifact, config version or nodes for this run only.
	Bindings           map[string]FlowScheduleBinding `json:"bindings,omitempty" label:"本次运行的部署参数" desc:"键为部署步骤标识，可覆盖制品、配置版本或目标节点，只对本次运行生效"`
	ConfirmEnvironment string                         `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境启动编排运行时须填写当前环境名称"`
}

type WorkflowRunID struct {
	ID string `json:"id"`
}

type WorkflowRunDetail struct {
	Run struct {
		ID        string           `json:"id"`
		Owner     string           `json:"owner"`
		State     string           `json:"state"`
		Revision  int              `json:"revision"`
		Spec      FlowTemplateSpec `json:"spec"`
		CreatedAt time.Time        `json:"createdAt"`
	} `json:"run"`
	Steps []struct {
		Key       string `json:"key"`
		Kind      string `json:"kind"`
		State     string `json:"state"`
		ReleaseID string `json:"releaseId"`
		ChangeID  string `json:"changeId"`
		Reason    string `json:"reason"`
	} `json:"steps"`
	Events []struct {
		Seq    int64     `json:"seq"`
		Step   string    `json:"step"`
		Action string    `json:"action" desc:"重试和从失败处续跑统一记录 retry"`
		Actor  string    `json:"actor"`
		Reason string    `json:"reason"`
		At     time.Time `json:"at"`
	} `json:"events"`
}

// FlowRunActionRequest is the request payload for POST /environments/{project}/workflows/runs/{run}/actions (G01).
type FlowRunActionRequest struct {
	Action             string `json:"action" label:"控制操作类型" required:"true" enum:"cancel,retry,resume,approve,reject"`
	Key                string `json:"key,omitempty" label:"目标步骤标识" desc:"检查点确认或单步骤重试时指定步骤标识"`
	Reason             string `json:"reason,omitempty" label:"操作依据" desc:"选填" maxLength:"2400"`
	ConfirmEnvironment string `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行 retry 或 resume 时须填写当前环境名称"`
}

// FlowRunNamedActionRequest is the request payload for POST /environments/{project}/workflows/runs/{run}/actions/{retry|resume} (G01).
type FlowRunNamedActionRequest struct {
	Key                string `json:"key,omitempty" label:"目标步骤标识" desc:"可选指定要重试的失败步骤标识"`
	Reason             string `json:"reason,omitempty" label:"操作依据" desc:"选填" maxLength:"2400"`
	ConfirmEnvironment string `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行重试或续跑时须填写当前环境名称"`
}

type (
	flowNode = FlowStepSpec
	flowSpec = FlowTemplateSpec
)

func (f *flowSpec) normalize() error {
	var fe httpx.FieldErrors
	f.Name = strings.TrimSpace(f.Name)
	if !httpx.ValidLabel(f.Name) {
		fe.Add("spec.name", "请填写有效的模板名称")
	}
	if len(f.Steps) < 1 || len(f.Steps) > 100 {
		fe.Add("spec.steps", "编排模板需要 1 至 100 个步骤")
		return scheduleFieldsError(fe)
	}
	nodes := map[string]bool{}
	incoming := map[string]int{}
	children := map[string][]string{}
	graphInvalid := false
	for i := range f.Steps {
		n := &f.Steps[i]
		stepPrefix := fmt.Sprintf("spec.steps[%d]", i)
		if !release.ApplicationSlug.MatchString(n.Key) {
			fe.Add(stepPrefix+".key", "步骤标识格式无效")
			graphInvalid = true
		} else if nodes[n.Key] {
			fe.Add(stepPrefix+".key", "步骤标识不能重复")
			graphInvalid = true
		} else {
			nodes[n.Key] = true
		}
		switch n.Kind {
		case "deploy":
			if n.Release == nil {
				fe.Add(stepPrefix+".release", "部署步骤缺少固定输入")
			} else if err := release.NormalizeReleaseInput(n.Release); err != nil {
				var re *httpx.ReleaseError
				if errors.As(err, &re) && re.Status == http.StatusUnprocessableEntity && re.Details != nil {
					if list, ok := re.Details["fields"].([]httpx.FieldError); ok && len(list) > 0 {
						prefix := stepPrefix + ".release."
						for _, item := range list {
							fe.Add(prefix+item.Field, item.Message)
						}
					} else {
						fe.Add(stepPrefix+".release", re.Message)
					}
				} else {
					return err
				}
			}
		case "delivery_plan":
			n.DeliveryProjectID = strings.TrimSpace(n.DeliveryProjectID)
			if n.DeliveryProjectID == "" || strings.ContainsRune(n.DeliveryProjectID, 0) {
				fe.Add(stepPrefix+".deliveryProjectId", "请选择当前环境可用的交付工程")
			}
		case "checkpoint", "change":
			if n.Release != nil {
				fe.Add(stepPrefix+".release", "此步骤不接受部署参数")
			}
			// R-06: change plans are read-only history, so a new change step could
			// never finish. Saved templates keep running; new ones use a checkpoint.
			if n.Kind == "change" {
				fe.Add(stepPrefix+".kind", "变更单已改为只读历史，不能再加变更步骤，请改用复核点")
			}
		default:
			fe.Add(stepPrefix+".kind", "步骤类型不受支持")
		}
		if n.After == nil {
			n.After = []string{}
		}
		sort.Strings(n.After)
		afterBad := false
		for j, k := range n.After {
			if k == n.Key || (j > 0 && k == n.After[j-1]) {
				if !afterBad {
					fe.Add(stepPrefix+".after", "步骤前置依赖不能包含自身或重复项")
					afterBad = true
				}
				graphInvalid = true
				continue
			}
			incoming[n.Key]++
			children[k] = append(children[k], n.Key)
		}
	}
	queue := []string{}
	for i, n := range f.Steps {
		missingDep := false
		for _, k := range n.After {
			if !nodes[k] {
				if !missingDep {
					fe.Add(fmt.Sprintf("spec.steps[%d].after", i), "前置步骤不存在")
					missingDep = true
				}
				graphInvalid = true
			}
		}
		if !graphInvalid && incoming[n.Key] == 0 {
			queue = append(queue, n.Key)
		}
	}
	if !graphInvalid {
		for i := 0; i < len(queue); i++ {
			for _, k := range children[queue[i]] {
				incoming[k]--
				if incoming[k] == 0 {
					queue = append(queue, k)
				}
			}
		}
		if len(queue) != len(f.Steps) {
			fe.Add("spec.steps", "模板中存在循环依赖")
		}
	}
	if fe.Any() {
		return scheduleFieldsError(fe)
	}
	return nil
}
func (s *Service) RegisterFlows(m *http.ServeMux) {
	p := "/environments/{project}/workflows"
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p, Response: struct {
		Templates []map[string]any `json:"templates"`
		Runs      []map[string]any `json:"runs"`
	}{}, Permission: perm.PermFlowWorkflowRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询编排模板与运行列表"}, s.listFlows)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: p + "/templates", Response: struct {
		Id       string `json:"id"`
		Revision int    `json:"revision"`
	}{}, Permission: perm.PermFlowWorkflowWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "保存编排模板及新修订", Request: FlowTemplateSaveRequest{}}, s.saveFlow)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: p + "/runs", Response: WorkflowRunID{}, Permission: perm.PermFlowWorkflowExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "启动编排运行", Request: FlowRunStartRequest{}}, s.startFlow)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: p + "/runs/{run}", Response: WorkflowRunDetail{}, Permission: perm.PermFlowWorkflowRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "获取编排运行详情"}, s.readFlow)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: p + "/runs/{run}/actions", Response: WorkflowRunID{}, Permission: perm.PermFlowWorkflowExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "执行编排运行控制或检查点决定", Request: FlowRunActionRequest{}}, s.flowAction)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: "POST", Pattern: p + "/runs/{run}/actions/retry", Response: WorkflowRunID{},
		Permission: perm.PermFlowWorkflowExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "flow", OperationID: "retryWorkflowRun", Summary: "重试编排失败步骤并恢复依赖它的下游步骤，记录 retry 事件",
		Request: FlowRunNamedActionRequest{},
	}, func(w http.ResponseWriter, r *http.Request) {
		s.flowNamedAction(w, r, "retry")
	})
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: "POST", Pattern: p + "/runs/{run}/actions/resume", Response: WorkflowRunID{},
		Permission: perm.PermFlowWorkflowExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "flow", OperationID: "resumeWorkflowRun", Summary: "从失败处续跑编排运行，保留已成功步骤，记录 retry 事件",
		Request: FlowRunNamedActionRequest{},
	}, func(w http.ResponseWriter, r *http.Request) {
		s.flowNamedAction(w, r, "resume")
	})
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
	runs, e := store.ProjectRows(ctx, tx, `SELECT r.id,t.name,r.template,r.revision,r.state,COALESCE(NULLIF(u.name,''),NULLIF(u.username,''),r.owner_id) AS owner,r.created_at AS "createdAt",r.ended_at AS "endedAt" FROM flow_runs r JOIN flow_templates t ON(t.project_id,t.id)=(r.project_id,r.template) LEFT JOIN iam_users u ON u.id=r.owner_id WHERE r.project_id=$1 ORDER BY r.created_at DESC,r.id LIMIT 300`, id)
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
	var in FlowTemplateSaveRequest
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
	if e = checkDeliveryProjects(r, tx, p, a, in.Spec); e != nil {
		if fields, ok := httpx.AsFieldErrors(e); ok {
			httpx.FailFields(w, fields.List())
		} else {
			httpx.ChangeHTTP(w, e)
		}
		return
	}
	var stepDBFe httpx.FieldErrors
	for i, n := range in.Spec.Steps {
		if n.Release == nil {
			continue
		}
		prefix := fmt.Sprintf("spec.steps[%d].release.", i)
		hasEnvErr := false
		if _, err := release.ReadReleasePayloadWithKey(ctx, tx, p, *n.Release, s.credentialKey()); err != nil {
			var re *httpx.ReleaseError
			if errors.As(err, &re) && re.Status == http.StatusUnprocessableEntity && re.Details != nil {
				if list, ok := re.Details["fields"].([]httpx.FieldError); ok && len(list) > 0 {
					for _, f := range list {
						if f.Field == "environment" {
							hasEnvErr = true
						}
						stepDBFe.Add(prefix+f.Field, f.Message)
					}
				} else {
					stepDBFe.Add(fmt.Sprintf("spec.steps[%d].release", i), re.Message)
				}
			} else {
				httpx.InventoryError(w, err)
				return
			}
		}
		if !hasEnvErr {
			hostErrRecorded := false
			if er := node.RequireHostsInEnvironment(ctx, tx, p, n.Release.NodeIDs); er != nil {
				var re *httpx.ReleaseError
				if errors.As(er, &re) && re.Status == http.StatusUnprocessableEntity {
					stepDBFe.Add(prefix+"nodeIds", re.Message)
					hostErrRecorded = true
				} else {
					httpx.InventoryError(w, er)
					return
				}
			}
			if !hostErrRecorded {
				if _, err := release.ReadReleaseTargets(ctx, tx, p, n.Release.Environment, n.Release.NodeIDs); err != nil {
					var re *httpx.ReleaseError
					if errors.As(err, &re) && re.Status == http.StatusUnprocessableEntity {
						stepDBFe.Add(prefix+"nodeIds", re.Message)
					} else {
						httpx.InventoryError(w, err)
						return
					}
				}
			}
		}
	}
	if stepDBFe.Any() {
		httpx.FailFields(w, stepDBFe.List())
		return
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
		e = audit.RecordEnv(ctx, tx, audit.Event{
			ProjectID:    p,
			ActorID:      a.ID,
			Action:       "workflow.version",
			ResourceType: audit.InferResourceType("workflow.version"),
			ResourceID:   in.ID,
			Outcome:      "success",
			Detail:       map[string]any{"name": in.Spec.Name, "revision": rev},
		})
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

// Before normalization only reject malformed IDs. With an authorized set,
// report every unavailable reference at its original step, never the ID or
// whether a delivery project exists in another environment.
func deliveryProjectFields(spec flowSpec, allowed map[string]bool) *httpx.FieldErrors {
	var fields httpx.FieldErrors
	if len(spec.Steps) > 100 {
		return &fields
	}
	for j, n := range spec.Steps {
		if n.Kind != "delivery_plan" {
			continue
		}
		id := strings.TrimSpace(n.DeliveryProjectID)
		if id == "" || strings.ContainsRune(id, 0) || allowed != nil && !allowed[id] {
			fields.Add(fmt.Sprintf("spec.steps[%d].deliveryProjectId", j), "请选择当前环境可用的交付工程")
		}
	}
	return &fields
}

func checkDeliveryProjects(r *http.Request, tx *sql.Tx, env string, a httpx.Actor, spec flowSpec) error {
	var ids []string
	for _, n := range spec.Steps {
		if n.Kind == "delivery_plan" {
			ids = append(ids, n.DeliveryProjectID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	ctx := r.Context()
	// Recheck current privileges after the project lock. Hold the owning
	// identity and membership until the immutable revision has been written.
	var admin bool
	if err := tx.QueryRowContext(ctx, `SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active' FOR SHARE`, a.ID).Scan(&admin); err != nil {
		return err
	}
	var one int
	if !admin {
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM iam_memberships WHERE project_id=$1 AND user_id=$2 FOR SHARE`, env, a.ID).Scan(&one); err != nil {
			return err
		}
	}
	for _, permission := range []string{perm.PermFlowWorkflowWrite, perm.PermDeliveryProjectRead} {
		d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectType: perm.SubjectUser, SubjectID: a.ID, Permission: permission, ScopeType: perm.ScopeEnvironment, EnvID: env})
		if err != nil {
			return err
		}
		if !d.Allowed {
			return &httpx.ReleaseError{Status: 403, Message: "当前成员级别无此操作权限"}
		}
	}
	var err error
	if raw, ok := token.IsIAMBearerToken(r.Header.Get("Authorization")); ok {
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM iam_tokens WHERE token_hash=$1 AND owner_id=$2 AND owner_type='user'
 AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, store.TokenDigest(raw), a.ID).Scan(&one)
	} else if cookie, e := r.Cookie(httpx.SessionCookieName); e == nil {
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM iam_sessions WHERE token_hash=$1 AND user_id=$2 AND expires_at>clock_timestamp()
 AND last_seen_at>clock_timestamp()-(COALESCE((SELECT idle_timeout_minutes FROM iam_auth_settings WHERE id='default'),30)*interval '1 minute') FOR SHARE`, store.TokenDigest(cookie.Value), a.ID).Scan(&one)
	} else {
		err = sql.ErrNoRows
	}
	if errors.Is(err, sql.ErrNoRows) {
		return &httpx.ReleaseError{Status: 401, Message: "会话已失效，请重新登录"}
	}
	if err != nil {
		return err
	}
	// A single lookup checks only the path environment. A concurrent removal
	// or transfer must be observed before save, or wait until commit.
	rows, err := tx.QueryContext(ctx, `SELECT id FROM delivery_v2_projects WHERE env_id=$1 AND id=ANY($2::text[]) ORDER BY id FOR SHARE`, env, pq.Array(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	found := make(map[string]bool, len(ids))
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return err
		}
		found[id] = true
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return deliveryProjectFields(spec, found).Err()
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
	var in FlowRunStartRequest
	if !httpx.Decode(w, r, &in) {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	if err := httpx.RequireProductionConfirm(ctx, s.DB, p, in.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	in.ConfirmEnvironment = ""
	key, e := release.ChangeKey(r)
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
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
	var executionSpec []byte
	if len(in.Bindings) > 0 {
		if spec, executionSpec, e = s.bindManualRun(ctx, tx, p, a.ID, spec, in.Bindings); e != nil {
			if fe, ok := httpx.AsFieldErrors(e); ok {
				httpx.FailFields(w, fe.List())
				return
			}
			var re *httpx.ReleaseError
			if errors.As(e, &re) {
				httpx.RespondReleaseError(w, re)
				return
			}
			httpx.InventoryError(w, e)
			return
		}
	}
	id, e = insertFlowRun(ctx, tx, p, a.ID, in.Template, in.Revision, key, fp, spec, in.Changes, executionSpec, "已固定模板版本与运行输入")
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	httpx.WriteJSON(w, 201, map[string]string{"id": id})
}

// bindManualRun applies a manual run's deploy step overrides (R-08), checks the
// resulting releases the way a schedule's are checked, and returns the spec this run
// executes, which is kept with the run.
func (s *Service) bindManualRun(ctx context.Context, tx *sql.Tx, p, actor string, spec flowSpec, bindings map[string]FlowScheduleBinding) (flowSpec, []byte, error) {
	var fe httpx.FieldErrors
	if len(bindings) > 100 {
		fe.Add("bindings", "参数绑定数量不能超过 100 项")
		return spec, nil, scheduleFieldsError(fe)
	}
	normalizeBindings(&fe, bindings)
	if fe.Any() {
		return spec, nil, scheduleFieldsError(fe)
	}
	used := 0
	for i := range spec.Steps {
		node := &spec.Steps[i]
		b, ok := bindings[node.Key]
		if !ok {
			continue
		}
		if node.Kind != "deploy" || node.Release == nil {
			fe.Add("bindings."+node.Key, "参数只能绑定到模板声明的部署步骤")
			continue
		}
		used++
		copied := *node.Release
		copied.NodeIDs = append([]string(nil), copied.NodeIDs...)
		if b.ArtifactID != nil {
			copied.ArtifactID = *b.ArtifactID
		}
		if b.ConfigVersionID != nil {
			copied.ConfigVersionID = *b.ConfigVersionID
		}
		if b.NodeIDs != nil {
			copied.NodeIDs = append([]string(nil), b.NodeIDs...)
		}
		node.Release = &copied
	}
	if !fe.Any() && used != len(bindings) {
		fe.Add("bindings", "参数只能绑定到模板声明的部署步骤")
	}
	if fe.Any() {
		return spec, nil, scheduleFieldsError(fe)
	}
	if err := s.validateScheduledTarget(ctx, tx, p, actor, spec); err != nil {
		return spec, nil, err
	}
	raw, err := json.Marshal(spec)
	return spec, raw, err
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
	run, e := store.ProjectRows(ctx, tx, `SELECT r.id,COALESCE(NULLIF(u.name,''),NULLIF(u.username,''),r.owner_id) AS owner,r.state,r.revision,COALESCE(r.execution_spec,v.spec) AS spec,r.created_at AS "createdAt" FROM flow_runs r JOIN flow_versions v ON(v.project_id,v.template,v.revision)=(r.project_id,r.template,r.revision) LEFT JOIN iam_users u ON u.id=r.owner_id WHERE r.project_id=$1 AND r.id=$2`, p, id)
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
	events, e := store.ProjectRows(ctx, tx, "SELECT f.seq,f.step,f.action,COALESCE(NULLIF(u.name,''),NULLIF(u.username,''),f.actor) AS actor,f.reason,f.at FROM flow_events f LEFT JOIN iam_users u ON u.id=f.actor WHERE f.project_id=$1 AND f.run_id=$2 ORDER BY f.seq", p, id)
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
	var in FlowRunActionRequest
	if !httpx.Decode(w, r, &in) {
		return
	}
	s.executeFlowAction(w, r, in.Action, in.Key, in.Reason, in.ConfirmEnvironment)
}

func (s *Service) flowNamedAction(w http.ResponseWriter, r *http.Request, action string) {
	var in FlowRunNamedActionRequest
	if !httpx.Decode(w, r, &in) {
		return
	}
	s.executeFlowAction(w, r, action, in.Key, in.Reason, in.ConfirmEnvironment)
}

func (s *Service) executeFlowAction(w http.ResponseWriter, r *http.Request, action, stepKey, reason, confirmEnvironment string) {
	in := struct{ Action, Key, Reason string }{Action: action, Key: stepKey, Reason: reason}
	// R-05: resume and retry are one action; both routes stay for existing callers.
	if in.Action == "resume" {
		in.Action = "retry"
	}
	switch in.Action {
	case "cancel", "retry", "approve", "reject":
	default:
		httpx.FailField(w, "action", "未知操作")
		return
	}
	if !httpx.ChangeReason(in.Reason) {
		httpx.FailField(w, "reason", "操作依据不能超过 2400 字节，也不能含空字符")
		return
	}
	// Z4 #5.1: workflow checkpoints and actions all run at operator (实施) level.
	a, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	ctx, p, id := r.Context(), r.PathValue("project"), r.PathValue("run")
	if in.Action == "retry" {
		if err := httpx.RequireProductionConfirm(ctx, s.DB, p, confirmEnvironment); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.LockReleaseProject(ctx, tx, p); e == nil {
		e = release.AuthorizeChange(ctx, tx, p, a.ID, "operator")
	}
	var state string
	if e == nil {
		e = tx.QueryRowContext(ctx, "SELECT state FROM flow_runs WHERE project_id=$1 AND id=$2 FOR UPDATE", p, id).Scan(&state)
	}
	if e != nil {
		httpx.InventoryError(w, e)
		return
	}
	var restartedSteps []string
	if in.Action == "retry" {
		if state != "failed" && state != "running" {
			httpx.Fail(w, 409, "编排当前状态不允许重试或续跑")
			return
		}
		var downstreamSkipped []string
		if in.Key != "" {
			var specRaw []byte
			if e = tx.QueryRowContext(ctx, `SELECT COALESCE(r.execution_spec,v.spec)
 FROM flow_runs r JOIN flow_versions v ON (v.project_id,v.template,v.revision)=(r.project_id,r.template,r.revision)
 WHERE r.project_id=$1 AND r.id=$2`, p, id).Scan(&specRaw); e != nil {
				httpx.InventoryError(w, e)
				return
			}
			var spec flowSpec
			if e = json.Unmarshal(specRaw, &spec); e != nil {
				httpx.InventoryError(w, e)
				return
			}
			stepStates, serr := loadFlowStepStatesTx(ctx, tx, p, id)
			if serr != nil {
				httpx.InventoryError(w, serr)
				return
			}
			if stepStates[in.Key] == "skipped" {
				for _, stepSpec := range spec.Steps {
					if stepSpec.Key != in.Key {
						continue
					}
					for _, dep := range stepSpec.After {
						if stepStates[dep] != "succeeded" {
							httpx.Fail(w, 409, "前置依赖步骤尚未成功，请先重试失败的前置步骤或从失败处续跑")
							return
						}
					}
				}
			}
			downstreamSkipped = retryableDownstreamSkipped(spec, stepStates, in.Key)
		}
		var n int
		n, restartedSteps, e = s.retryFlowStepsTx(ctx, tx, p, id, in.Key, a.ID)
		if e == nil && n == 0 {
			if in.Key != "" {
				e = httpx.ReleaseConflict("目标步骤未处于失败或已跳过状态")
			} else {
				e = httpx.ReleaseConflict("当前运行没有失败或已跳过的步骤可供续跑")
			}
		}
		if e == nil && in.Key != "" && len(downstreamSkipped) > 0 {
			_, e = tx.ExecContext(ctx, `UPDATE flow_steps SET state='pending', reason=''
 WHERE project_id=$1 AND run_id=$2 AND state='skipped' AND release_id IS NULL AND key=ANY($3::text[])`, p, id, pq.Array(downstreamSkipped))
		}
		if e == nil {
			_, e = tx.ExecContext(ctx, `UPDATE flow_runs SET state='running', ended_at=NULL WHERE project_id=$1 AND id=$2`, p, id)
		}
	} else {
		if state != "running" {
			httpx.Fail(w, 409, "编排当前状态不允许该操作")
			return
		}
		if in.Action == "cancel" {
			_, e = tx.ExecContext(ctx, "UPDATE flow_runs SET state='cancelling' WHERE project_id=$1 AND id=$2", p, id)
			if e == nil {
				e = cancelFlowReleasesTx(ctx, tx, p, id, a.ID)
			}
		} else {
			next := "succeeded"
			if in.Action == "reject" {
				next = "failed"
			}
			var key string
			e = tx.QueryRowContext(ctx, "UPDATE flow_steps SET state=$4,reason=$5 WHERE project_id=$1 AND run_id=$2 AND key=$3 AND state='waiting' AND kind='checkpoint' RETURNING key", p, id, in.Key, next, in.Reason).Scan(&key)
			if errors.Is(e, sql.ErrNoRows) {
				e = httpx.ReleaseConflict("步骤未在等待确认")
			}
		}
	}
	if e == nil {
		e = flowEvent(ctx, tx, p, id, in.Key, in.Action, a.ID, in.Reason)
	}
	for _, k := range restartedSteps {
		if e != nil {
			break
		}
		e = flowEvent(ctx, tx, p, id, k, "running", a.ID, "只重试未成功的节点")
	}
	if e == nil {
		detail := map[string]any{"action": in.Action}
		if in.Key != "" {
			detail["step"] = in.Key
		}
		if in.Action == "approve" || in.Action == "reject" || in.Reason != "" {
			detail["reason"] = in.Reason
		}
		e = audit.RecordEnv(ctx, tx, audit.Event{
			ProjectID:    p,
			ActorID:      a.ID,
			Action:       "workflow." + in.Action,
			ResourceType: audit.InferResourceType("workflow." + in.Action),
			ResourceID:   id,
			Outcome:      "success",
			Detail:       detail,
		})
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

// cancelFlowReleasesTx stops the releases this run still has in flight
// (R-03): cancelling a workflow cancels its running deploy steps too.
func cancelFlowReleasesTx(ctx context.Context, tx *sql.Tx, p, id, actor string) error {
	rows, err := tx.QueryContext(ctx, `SELECT r.id FROM flow_steps s JOIN release_records r ON r.id=s.release_id AND r.project_id=s.project_id
 WHERE s.project_id=$1 AND s.run_id=$2 AND s.state='running' AND r.status IN ('queued','running') AND NOT r.cancel_requested ORDER BY s.key`, p, id)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var rid string
		if err := rows.Scan(&rid); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, rid)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, rid := range ids {
		if err := release.RequestReleaseCancelTx(ctx, tx, p, rid, actor); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) credentialKey() string {
	if s != nil && s.Releases != nil {
		return s.Releases.CredentialKey
	}
	return ""
}

func loadFlowStepStatesTx(ctx context.Context, tx *sql.Tx, p, id string) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT key, state FROM flow_steps WHERE project_id=$1 AND run_id=$2`, p, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var k, st string
		if err := rows.Scan(&k, &st); err != nil {
			return nil, err
		}
		states[k] = st
	}
	return states, rows.Err()
}

// retryableDownstreamSkipped returns only skipped steps reachable from rootKey
// whose remaining upstream dependencies are not failed or skipped, so retrying
// a single failed step does not churn unrelated failed branches.
func retryableDownstreamSkipped(spec flowSpec, states map[string]string, rootKey string) []string {
	reset := map[string]bool{rootKey: true}
	var out []string
	for {
		changed := false
		for _, n := range spec.Steps {
			if states[n.Key] != "skipped" || reset[n.Key] {
				continue
			}
			touchesReset := false
			blockedByOther := false
			for _, dep := range n.After {
				if reset[dep] {
					touchesReset = true
					continue
				}
				if ds := states[dep]; ds == "failed" || ds == "skipped" {
					blockedByOther = true
					break
				}
			}
			if touchesReset && !blockedByOther {
				reset[n.Key] = true
				out = append(out, n.Key)
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	sort.Strings(out)
	return out
}

// retryFlowStepsTx resets failed or skipped steps (one step when key is set)
// and returns how many it reset plus the keys of deploy steps that immediately
// entered running via a derived retry release (so the caller records the retry/resume
// action event before the step running events). A deploy step that already created
// a release derives a retry release of only its failed or cancelled nodes (R-04);
// if derivation is rejected (e.g. superseded by a newer release or no retryable
// targets remain), it returns that error without clearing release_id or falling
// back to a full template re-release, rolling back the enclosing transaction
// atomically across all branches. Steps that never created a release (pre-dispatch
// failures, rejected checkpoints, skipped downstream steps) reset to pending cleanly.
func (s *Service) retryFlowStepsTx(ctx context.Context, tx *sql.Tx, p, id, key, actor string) (int, []string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.key,s.state,COALESCE(s.release_id,''),COALESCE(r.status,'')
 FROM flow_steps s LEFT JOIN release_records r ON r.id=s.release_id AND r.project_id=s.project_id
 WHERE s.project_id=$1 AND s.run_id=$2 AND s.state IN ('failed','skipped') AND ($3='' OR s.key=$3) ORDER BY s.key`, p, id, key)
	if err != nil {
		return 0, nil, err
	}
	type step struct{ key, state, release, status string }
	var steps []step
	for rows.Next() {
		var x step
		if err := rows.Scan(&x.key, &x.state, &x.release, &x.status); err != nil {
			rows.Close()
			return 0, nil, err
		}
		steps = append(steps, x)
	}
	if err := rows.Close(); err != nil {
		return 0, nil, err
	}
	if err := rows.Err(); err != nil {
		return 0, nil, err
	}
	var restarted []string
	for _, x := range steps {
		if x.release != "" {
			if (x.status != "failed" && x.status != "cancelled") || s.Releases == nil {
				return 0, nil, httpx.ReleaseConflict("原发布当前状态不允许重试，已保留原记录")
			}
			idem := "flow-retry-" + id + "-" + x.key + "-" + store.UID()[:8]
			rid, _, derr := s.Releases.DeriveReleaseTx(ctx, tx, p, x.release, actor, "retry", idem)
			if derr != nil {
				return 0, nil, derr
			}
			if _, err := tx.ExecContext(ctx, `UPDATE flow_steps SET state='running', release_id=$4, reason=$5 WHERE project_id=$1 AND run_id=$2 AND key=$3`,
				p, id, x.key, rid, "只重试未成功的节点"); err != nil {
				return 0, nil, err
			}
			restarted = append(restarted, x.key)
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE flow_steps SET state='pending', release_id=NULL, reason='' WHERE project_id=$1 AND run_id=$2 AND key=$3`, p, id, x.key); err != nil {
			return 0, nil, err
		}
	}
	return len(steps), restarted, nil
}

type flowStatus struct{ state, release, change, reason string }

const (
	deliveryWaiting       = "等待关联交付计划完成验收"
	deliveryFailedWaiting = "关联交付计划执行失败，等待在交付工程中重试或放弃"
)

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
	rows, e := tx.QueryContext(ctx, `SELECT s.key,s.state,COALESCE(r.status,''),COALESCE(c.state,''),s.reason FROM flow_steps s LEFT JOIN release_records r ON r.id=s.release_id LEFT JOIN release_change_plans c ON c.id=s.change_id WHERE s.project_id=$1 AND s.run_id=$2`, p, id)
	if e != nil {
		return e
	}
	m := map[string]flowStatus{}
	for rows.Next() {
		var key string
		var v flowStatus
		if e = rows.Scan(&key, &v.state, &v.release, &v.change, &v.reason); e != nil {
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
		v.reason = reason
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
			case "cancelled":
				if state == "cancelling" {
					// R-03: the workflow cancel stopped this release; the step is not a failure.
					e = set(n.Key, "skipped", "", "编排已取消，发布已停止")
				} else {
					e = set(n.Key, "failed", "", "发布未成功")
				}
			case "failed":
				e = set(n.Key, "failed", "", "发布未成功")
			}
		} else if v.state == "waiting" && n.Kind == "change" {
			switch v.change {
			case "accepted":
				e = set(n.Key, "succeeded", "", "关联变更已验收")
			case "failed", "rejected", "cancelled":
				e = set(n.Key, "failed", "", "关联变更未通过")
			}
		} else if v.state == "waiting" && n.Kind == "delivery_plan" && n.DeliveryProjectID != "" {
			var dpStatus string
			if qerr := tx.QueryRowContext(ctx, `SELECT status FROM delivery_v2_projects WHERE env_id=$1 AND id=$2`, p, n.DeliveryProjectID).Scan(&dpStatus); qerr == nil {
				switch dpStatus {
				case "accepted":
					e = set(n.Key, "succeeded", "", "关联交付计划已验收")
				case "abandoned":
					e = set(n.Key, "failed", "", "关联交付计划已放弃")
				case "failed":
					// D-14: a failed delivery project can still be retried and accepted,
					// so the step keeps waiting instead of failing the workflow.
					if m[n.Key].reason != deliveryFailedWaiting {
						e = set(n.Key, "waiting", "", deliveryFailedWaiting)
					}
				default:
					if m[n.Key].reason == deliveryFailedWaiting {
						e = set(n.Key, "waiting", "", deliveryWaiting)
					}
				}
			}
		}
		if e != nil {
			return e
		}
		failed = failed || m[n.Key].state == "failed"
	}
	// Issue 30b: branch failure isolation — only skip steps whose upstream dependency failed/skipped
	// (or when cancelling). Unrelated parallel branches continue and finish normally!
	for _, n := range spec.Steps {
		v := m[n.Key]
		if state == "cancelling" && (v.state == "pending" || v.state == "waiting") {
			if e = set(n.Key, "skipped", "", "编排已取消，停止放行后续步骤"); e != nil {
				return e
			}
			continue
		}
		if v.state != "pending" {
			continue
		}
		depFailed := false
		ready := true
		for _, k := range n.After {
			ds := m[k].state
			if ds == "failed" || ds == "skipped" {
				depFailed = true
				break
			}
			if ds != "succeeded" {
				ready = false
			}
		}
		if depFailed {
			if e = set(n.Key, "skipped", "", "前置依赖步骤未成功，已跳过本分支后续步骤"); e != nil {
				return e
			}
			continue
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
		if n.Kind == "delivery_plan" {
			var dpStatus string
			if qerr := tx.QueryRowContext(ctx, `SELECT status FROM delivery_v2_projects WHERE env_id=$1 AND id=$2`, p, n.DeliveryProjectID).Scan(&dpStatus); qerr != nil {
				failed = true
				if e = set(n.Key, "failed", "", "引用的交付计划不存在"); e != nil {
					return e
				}
				continue
			}
			switch dpStatus {
			case "accepted":
				if e = set(n.Key, "succeeded", "", "关联交付计划已验收"); e != nil {
					return e
				}
			case "abandoned":
				failed = true
				if e = set(n.Key, "failed", "", "关联交付计划已放弃"); e != nil {
					return e
				}
			case "failed":
				if e = set(n.Key, "waiting", "", deliveryFailedWaiting); e != nil {
					return e
				}
			default:
				if e = set(n.Key, "waiting", "", deliveryWaiting); e != nil {
					return e
				}
			}
			continue
		}
		input := *n.Release
		if err := node.RequireHostsInEnvironment(ctx, tx, p, input.NodeIDs); err != nil {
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
		payload, err := release.ReadReleasePayloadWithKey(ctx, tx, p, input, s.credentialKey())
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
		key := "flow-" + id + "-" + n.Key + "-" + store.UID()[:8]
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
		if e = audit.RecordEnv(ctx, tx, audit.Event{
			ProjectID:    p,
			ActorType:    "system",
			ActorID:      "worker",
			ActorName:    "系统调度",
			Action:       "workflow." + next,
			ResourceType: audit.InferResourceType("workflow." + next),
			ResourceID:   id,
			Outcome:      "success",
			Detail:       map[string]any{"state": next},
		}); e != nil {
			return e
		}
	}
	return tx.Commit()
}
