package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"hiops/internal/deploy/api/stackparams"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/foundation"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/environment/dbconn"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// StackMember identifies the exact content admitted for one group member.
type StackMember struct {
	Key              string `json:"key"`
	TemplateID       string `json:"templateId"`
	TemplateName     string `json:"templateName"`
	TemplateVersion  string `json:"templateVersion"`
	TemplateRevision string `json:"templateRevision"`
}

// stackPlan is a deployment that passed every check that needs no lock.
type stackPlan struct {
	launch    *foundation.Launch
	databases dbconn.Revisions
	fields    httpx.FieldErrors
	params    []contract.TemplateParam
	revision  string
	selection *stackSelection
	group     *RunGroupRecord
	stack     StackRecord
	templates []TemplateRecord
	members   []RunGroupMember
	steps     []execution.StepSpec
	confirm   string
}

type stackSelection struct {
	binding  stackparams.Binding
	defs     []stackparams.Definition
	revision string
}

func stackName(name, source string) string {
	return orDefault(name, source+"-"+time.Now().UTC().Format("20060102150405"))
}

func (s *Service) handleStackParameterPreview(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var req stackparams.StackParameterPreviewRequest
	if !readBody(w, r, &req, false) || !req.Validate(w) {
		return
	}
	if _, preview, ok := s.prepareStack(w, r, scope, req, true, "", nil); ok {
		httpx.WriteJSON(w, http.StatusOK, preview)
	}
}

// Pin the template, the authorization decisions and all selected sources to
// one snapshot. The locked admission repeats the checks before persistence.
func (s *Service) prepareStack(w http.ResponseWriter, r *http.Request, scope envScope, req stackparams.StackParameterPreviewRequest, sources bool, expected string, launch *foundation.Launch) (plan stackPlan, preview stackparams.StackParameterPreview, ok bool) {
	ctx := r.Context()
	tx, err := scope.snapshot(ctx)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var revision string
	if launch != nil {
		revision = launch.Revision
	}
	plan, err = readStackPlan(ctx, tx, scope.env, req.TemplateID, req.TemplateVersion, revision, req.TemplateKind == stackparams.Group)
	plan.launch = launch
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	if req.TemplateRevision != "" && plan.revision != req.TemplateRevision {
		if sources {
			stackparams.Changed(w)
		} else {
			writeFailure(w, r, errRevision)
		}
		return
	}
	if plan.fields.Any() {
		httpx.FailFields(w, plan.fields.List())
		return
	}
	if !sources {
		return plan, preview, true
	}
	defs := make([]stackparams.Definition, 0, len(plan.params))
	for _, p := range plan.params {
		d := stackparams.Definition{Key: p.Key, Kind: p.Type, Sensitive: p.Sensitive}
		if !d.Sensitive {
			d.Default = p.DefaultValue
		}
		defs = append(defs, d)
	}
	plan.selection = &stackSelection{binding: stackparams.Binding{Actor: scope.actor.ID, Env: scope.env, Request: req}, defs: defs, revision: expected}
	preview, ok = plan.selection.binding.Resolve(w, ctx, tx, defs, s.CredentialKey, expected, false)
	return
}

func (s *Service) handleCreateStack(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var in stackparams.CreateInput
	if !readBody(w, r, &in, false) {
		return
	}
	s.createStack(w, r, scope, in, nil)
}

func (s *Service) createStack(w http.ResponseWriter, r *http.Request, scope envScope, in stackparams.CreateInput, launch *foundation.Launch) {
	req := in.Selection()
	if in.WithSources() {
		if !req.Validate(w) {
			return
		}
		if in.ParameterSourceRevision == "" {
			httpx.FailField(w, "parameterSourceRevision", "请先刷新参数")
			return
		}
	} else if !req.ValidTemplate(w) {
		return
	}
	ctx := r.Context()
	if err := httpx.RequireProductionConfirm(ctx, s.DB, scope.env, in.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	plan, preview, ok := s.prepareStack(w, r, scope, req, in.WithSources(), in.ParameterSourceRevision, launch)
	if !ok {
		return
	}
	if plan.selection != nil {
		in.Parameters = preview.Values(&plan.fields, in.Parameters)
		if plan.fields.Any() {
			httpx.FailFields(w, plan.fields.List())
			return
		}
	}
	availability, err := s.loadStepAvailability(ctx, scope.env)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	plan.confirm = in.ConfirmEnvironment
	builder := stepContext{foundation: launch != nil, ctx: ctx, db: scope.db, actor: scope.actor.ID, confirm: plan.confirm, sealedParams: map[string]bool{}, configTargets: map[string]bool{},
		definitions: indexParams(plan.params, nil), values: contract.ResolveStackParameters(&plan.fields, plan.params, in.Parameters)}
	if launch != nil && launch.Installation != nil {
		builder.installDir = launch.Installation.Dir
		stageMedia(&plan.templates[0], launch.Installation)
	}
	err = plan.walk(func(t TemplateRecord, index int, prefix string, g *contract.StepGraph) (int, error) {
		steps, err := s.deploymentSpecs(r, builder, &plan.fields, availability, t, index, prefix, g)
		plan.steps = append(plan.steps, steps...)
		return len(steps), err
	})
	if err != nil {
		repositoryStepError(w, err)
		return
	}
	if plan.fields.Any() {
		httpx.FailFields(w, plan.fields.List())
		return
	}
	if len(plan.steps) == 0 {
		httpx.FailField(w, "steps", "模板没有启用的步骤，无法启动")
		return
	}
	plan.stack.Name = stackName(in.Name, plan.stack.Name)
	plan.stack.ServiceName = req.ServiceName
	// 读取堆栈不代表能查看配置，自动来源的值不复制到公开的堆栈参数。
	if plan.selection == nil {
		plan.stack.Parameters = builder.stackParameters()
	}
	plan.databases = availability.selected
	s.admitStack(w, r, scope, plan)
}

func (s *Service) admitStack(w http.ResponseWriter, r *http.Request, scope envScope, plan stackPlan) {
	ctx := r.Context()
	tx := scope.begin(w, r, perm.PermDeployStackExecute, &plan.confirm)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	st, action := plan.stack, "deploy.stack.create"
	binding := map[string]any{"templateId": st.TemplateID, "templateVersion": st.TemplateVersion, "templateRevision": st.TemplateRevision}
	if plan.group != nil {
		group, err := runGroupHeader(ctx, tx, scope.env, plan.group.ID, plan.group.Version)
		if err != nil {
			writeFailure(w, r, err)
			return
		}
		if group.Revision != plan.group.Revision {
			writeFailure(w, r, errRevision)
			return
		}
	}
	// 软件方案在 Bind 中核对两份固定修订，不走普通模板的版本选择。
	if plan.launch == nil && !s.templatesUnchanged(w, r, tx, scope.env, plan) {
		return
	}
	if plan.group != nil {
		action = "deploy.rungroup.execute"
		binding = map[string]any{"runGroupId": st.RunGroupID, "runGroupVersion": st.RunGroupVersion, "members": st.Members}
	}
	if plan.launch != nil && plan.launch.Installation != nil {
		if err := repositoryAccess(ctx, tx, scope.env, scope.actor.ID, false); err != nil {
			repositoryStepError(w, err)
			return
		}
	}
	for i, spec := range plan.steps {
		if spec.PreparedHostAction {
			if err := hostaction.Recheck(ctx, tx, scope.env, scope.actor.ID, spec); err != nil {
				httpx.FailField(w, fmt.Sprintf("steps[%d].config.hosts", i), "主机、脚本登记或权限已变化，请重新核对")
				return
			}
		}
	}
	if same, err := plan.databases.Lock(ctx, tx, scope.env, nil); err != nil {
		httpx.InternalError(w, err)
		return
	} else if !same {
		httpx.FailField(w, "steps", "数据库登记已变更，请刷新后重新选择")
		return
	}
	key := execution.DeploymentKey(scope.actor.ID, r.Header.Get(httpx.IdempotencyKeyHeader))
	inputs, err := json.Marshal(binding)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	run, err := s.ExecutionService.CreateRunTx(ctx, tx, execution.CreateRunRequest{
		EnvID: scope.env, Kind: execution.KindTemplate, Name: st.Name, ServiceName: st.ServiceName, SourceRef: st.TemplateID + st.RunGroupID,
		Actor: scope.actor.ID, ActorType: scope.actor.SubjectType, Inputs: inputs, DatabaseRevisions: plan.databases.Encode(), Steps: plan.steps, IdempotencyKey: key,
	})
	if err != nil {
		if errors.Is(err, execution.ErrDeploymentAccepted) {
			httpx.Fail(w, http.StatusConflict, execution.ErrDeploymentAccepted.Error())
			return
		}
		log.Printf("request failed id=%s: deploy stack admit run (type=%T)", requestID(w, r), err)
		httpx.Fail(w, 409, "部署执行未受理，请核对依赖、执行状态与重复请求")
		return
	}
	st.ID, st.ExecutionRunID, st.CreatedBy = store.UID(), run.ID, scope.actor.ID
	if err := insertStack(ctx, tx, scope.env, &st); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if plan.launch != nil {
		if err := plan.launch.Bind(ctx, tx, scope.env, st.ID, st.TemplateRevision, st.Parameters); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		binding["instanceId"] = plan.launch.ID
		if plan.launch.Installation != nil {
			binding["mediaId"] = plan.launch.Installation.ID
		}
		st.FoundationState = "current"
	}
	binding["executionRunId"] = run.ID
	if !scope.commit(w, r, tx, action, st.ID, binding) {
		return
	}
	// No dispatch before commit. If refresh fails, keep the committed IDs.
	if _, err := s.ExecutionService.AdvanceRun(ctx, run.ID); err != nil {
		log.Printf("request failed id=%s: deploy stack advance run (type=%T)", requestID(w, r), err)
	}
	if fresh, err := s.ExecutionService.GetRun(ctx, scope.env, run.ID); err == nil {
		run = fresh
	}
	s.attachRun(&st, run)
	httpx.WriteJSON(w, 202, st)
}

// Recheck current and pinned versions together while holding the model lock.
func (s *Service) templatesUnchanged(w http.ResponseWriter, r *http.Request, tx *sql.Tx, env string, plan stackPlan) bool {
	locked, err := readMemberTemplates(r.Context(), tx, env, plan.members, false)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	for i, t := range locked {
		if t.Revision != plan.templates[i].Revision {
			if plan.selection != nil {
				stackparams.Changed(w)
			} else {
				writeFailure(w, r, errRevision)
			}
			return false
		}
	}
	if x := plan.selection; x != nil {
		_, ok := x.binding.Resolve(w, r.Context(), tx, x.defs, s.CredentialKey, x.revision, true)
		return ok
	}
	return true
}
