package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"hiops/internal/deploy/api/stackparams"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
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
	SourceVersionID  string `json:"sourceVersionId,omitempty"`
}

// stackPlan is a deployment that passed every check that needs no lock.
type stackPlan struct {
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
	if _, preview, ok := s.prepareStack(w, r, scope, req, true, ""); ok {
		httpx.WriteJSON(w, http.StatusOK, preview)
	}
}

// Pin the template, the authorization decisions and all selected sources to
// one snapshot. The locked admission repeats the checks before persistence.
func (s *Service) prepareStack(w http.ResponseWriter, r *http.Request, scope envScope, req stackparams.StackParameterPreviewRequest, sources bool, expected string) (plan stackPlan, preview stackparams.StackParameterPreview, ok bool) {
	ctx := r.Context()
	tx, err := scope.snapshot(ctx)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	plan, err = readStackPlan(ctx, tx, req.TemplateID, req.TemplateVersion, req.TemplateKind == stackparams.Group)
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
	for _, t := range plan.templates {
		if t.ReadOnly {
			writeFailure(w, r, sql.ErrNoRows)
			return
		}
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
	plan, preview, ok := s.prepareStack(w, r, scope, req, in.WithSources(), in.ParameterSourceRevision)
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
	availability, err := s.loadStepAvailability(ctx, scope.env, scope.db)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	plan.confirm = in.ConfirmEnvironment
	builder := stepContext{ctx: ctx, db: scope.db, actor: scope.actor.ID, confirm: plan.confirm, sealedParams: map[string]bool{}, configTargets: map[string]bool{},
		definitions: indexParams(plan.params, nil), values: contract.ResolveStackParameters(&plan.fields, plan.params, in.Parameters)}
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
		group, err := runGroupHeader(ctx, tx, plan.group.ID, plan.group.Version)
		if err != nil {
			writeFailure(w, r, err)
			return
		}
		if group.Revision != plan.group.Revision {
			writeFailure(w, r, errRevision)
			return
		}
	}
	if !s.templatesUnchanged(w, r, tx, plan) {
		return
	}
	if plan.group != nil {
		action = "deploy.rungroup.execute"
		binding = map[string]any{"runGroupId": st.RunGroupID, "runGroupVersion": st.RunGroupVersion, "members": st.Members}
	}
	versionSQL, field, message, err := s.bindVersionSQL(ctx, plan)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if message != "" {
		httpx.FailField(w, field, message)
		return
	}
	for i, spec := range plan.steps {
		if spec.PreparedHostAction {
			if err := hostaction.Recheck(ctx, tx, scope.env, scope.actor.ID, spec); err != nil {
				httpx.FailField(w, fmt.Sprintf("steps[%d].config.hosts", i), "主机、脚本登记或权限已变化，请重新核对")
				return
			}
		}
	}
	key := execution.DeploymentKey(scope.actor.ID, r.Header.Get(httpx.IdempotencyKeyHeader))
	inputs, err := json.Marshal(binding)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	run, err := s.ExecutionService.CreateRunTx(ctx, tx, execution.CreateRunRequest{
		EnvID: scope.env, Kind: execution.KindTemplate, Name: st.Name, ServiceName: st.ServiceName, SourceRef: st.TemplateID + st.RunGroupID,
		Actor: scope.actor.ID, ActorType: scope.actor.SubjectType, Inputs: inputs, Steps: plan.steps, IdempotencyKey: key,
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
	if err := insertStack(ctx, tx, &st, versionSQL); err != nil {
		httpx.InternalError(w, err)
		return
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
func (s *Service) templatesUnchanged(w http.ResponseWriter, r *http.Request, tx *sql.Tx, plan stackPlan) bool {
	locked, err := readMemberTemplates(r.Context(), tx, plan.members, false)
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

// bindVersionSQL pins the SQL files that product templates run, by the digest
// registered with the product version. It returns a field error for a file that
// is not registered.
func (s *Service) bindVersionSQL(ctx context.Context, plan stackPlan) (bound map[string]boundVersionSQL, field, message string, err error) {
	bound = map[string]boundVersionSQL{}
	for i, t := range plan.templates {
		if !t.ReadOnly {
			continue
		}
		prefix := ""
		if plan.group != nil {
			prefix = plan.members[i].Key + ":"
		}
		for n, spec := range plan.steps {
			if spec.ExecutorType != "sqlTool" || !strings.HasPrefix(spec.Key, prefix) {
				continue
			}
			var in struct {
				SQLFile string `json:"sqlFile"`
			}
			if err := json.Unmarshal(spec.Input, &in); err != nil {
				return nil, "", "", err
			}
			file := strings.TrimSpace(in.SQLFile)
			if file == "" {
				continue
			}
			digest, problem, err := loadVersionSQLDigest(ctx, s.DB, t.SourceVersionID, file)
			if err != nil {
				return nil, "", "", err
			}
			if problem != "" {
				field = fmt.Sprintf("steps[%d].config.sqlFile", n)
				if plan.group != nil {
					field = fmt.Sprintf("members[%d].steps[0].config.sqlFile", i)
				}
				return nil, field, problem, nil
			}
			bound[spec.Key] = boundVersionSQL{VersionID: t.SourceVersionID, SQLFile: file, SHA256: digest}
		}
	}
	return bound, "", "", nil
}
