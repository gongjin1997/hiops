package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/deploy/contract"
	"log"
	"net/http"
	"strings"
	"time"

	"hiops/internal/deploy/api/stackparams"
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
	selection *stackSelection
	group     *RunGroupRecord
	stack     StackRecord
	templates []TemplateRecord
	members   []RunGroupMember
	steps     []execution.StepSpec
	confirm   *string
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
	scope, ok := s.open(w, r, "operator")
	if !ok {
		return
	}
	var req stackparams.StackParameterPreviewRequest
	if !readBody(w, r, &req, false) || !req.Validate(w) {
		return
	}
	if _, preview, _, ok := s.selectStackParameters(w, r, scope, req, ""); ok {
		httpx.WriteJSON(w, http.StatusOK, preview)
	}
}

// Pin the template, the authorization decisions and all selected sources to
// one snapshot. The locked admission repeats the checks before persistence.
func (s *Service) selectStackParameters(w http.ResponseWriter, r *http.Request, scope envScope, req stackparams.StackParameterPreviewRequest, expected string) (tpl TemplateRecord, preview stackparams.StackParameterPreview, selection *stackSelection, ok bool) {
	ctx := r.Context()
	tx, err := scope.snapshot(ctx)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	tpl, err = readTemplate(ctx, tx, req.TemplateID, req.TemplateVersion, "")
	if err == nil && tpl.ReadOnly {
		err = sql.ErrNoRows
	}
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	if tpl.Revision != req.TemplateRevision {
		stackparams.Changed(w)
		return
	}
	defs := make([]stackparams.Definition, 0, len(tpl.Parameters))
	for _, p := range tpl.Parameters {
		d := stackparams.Definition{Key: p.Key, Kind: p.Type, Sensitive: p.Sensitive}
		if !d.Sensitive {
			d.Default = p.DefaultValue
		}
		defs = append(defs, d)
	}
	selection = &stackSelection{binding: stackparams.Binding{Actor: scope.actor.ID, Subject: scope.actor.SubjectType, Env: scope.env, App: scope.app, Request: req}, defs: defs, revision: expected}
	preview, ok = selection.binding.Resolve(w, ctx, tx, defs, s.ConfigCredentialKey, expected, false)
	return
}

func (s *Service) handleCreateStack(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, "operator")
	if !ok {
		return
	}
	var in stackparams.CreateInput
	if !readBody(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.TemplateID) == "" {
		httpx.FailField(w, "templateId", "请选择部署模板")
		return
	}
	ctx := r.Context()
	if err := httpx.RequireProductionConfirm(ctx, s.ControlDB, scope.env, in.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	var tpl TemplateRecord
	var fields httpx.FieldErrors
	var selection *stackSelection
	if in.WithSources() {
		req := in.Selection()
		if !req.Validate(w) {
			return
		}
		if in.ParameterSourceRevision == "" {
			httpx.FailField(w, "parameterSourceRevision", "请先刷新参数")
			return
		}
		var preview stackparams.StackParameterPreview
		tpl, preview, selection, ok = s.selectStackParameters(w, r, scope, req, in.ParameterSourceRevision)
		if !ok {
			return
		}
		in.Parameters = preview.Values(&fields, in.Parameters)
		if fields.Any() {
			httpx.FailFields(w, fields.List())
			return
		}
	} else {
		var err error
		if tpl, err = readTemplate(ctx, scope.db, in.TemplateID, in.TemplateVersion, ""); err == nil && in.TemplateRevision != "" && in.TemplateRevision != tpl.Revision {
			err = errRevision
		}
		if err != nil {
			writeFailure(w, r, err)
			return
		}
	}
	if len(tpl.Steps) == 0 {
		httpx.FailField(w, "steps", "模板未包含任何步骤，不能创建部署堆栈")
		return
	}
	availability, err := s.loadStepAvailability(ctx, scope.env, scope.db, scope.app)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	builder := stepContext{ctx: ctx, db: scope.db, app: scope.app, actor: scope.actor.ID, confirm: in.ConfirmEnvironment, apiParams: map[string]bool{},
		definitions: tpl.Parameters, values: contract.ResolveStackParameters(&fields, tpl.Parameters, in.Parameters)}
	steps, err := s.deploymentSpecs(r, builder, &fields, availability, tpl, 0, "", nil)
	if err != nil {
		repositoryStepError(w, err)
		return
	}
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
	// Stack readers may lack configuration or delivery read rights. Never
	// copy automatically loaded source values to the public stack or replay.
	public := builder.stackParameters()
	if selection != nil {
		public = nil
	}
	s.admitStack(w, r, scope, stackPlan{
		selection: selection,
		stack: StackRecord{StackInfo: StackInfo{
			Name: stackName(in.Name, tpl.Name), TemplateID: tpl.ID, TemplateName: tpl.Name,
			TemplateVersion: tpl.Version, TemplateRevision: tpl.Revision,
			ServiceName: strings.TrimSpace(in.ServiceName)}, SourceVersionID: tpl.SourceVersionID, Parameters: public,
		},
		templates: []TemplateRecord{tpl},
		members:   []RunGroupMember{{TemplateID: tpl.ID, TemplateVersion: in.TemplateVersion}},
		steps:     steps, confirm: &in.ConfirmEnvironment,
	})
}

// admitStack starts a checked deployment. The checks before it may query other
// services, so they run without the lock. Under the lock every selection is
// resolved again, including each choice of "the current version".
func (s *Service) admitStack(w http.ResponseWriter, r *http.Request, scope envScope, plan stackPlan) {
	ctx := r.Context()
	tx := scope.begin(w, r, perm.PermDeployStackExecute, plan.confirm)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	st, action := plan.stack, "deploy.stack.create"
	binding := map[string]any{"templateId": st.TemplateID, "templateVersion": st.TemplateVersion, "templateRevision": st.TemplateRevision}
	if plan.group != nil {
		group, err := readRunGroup(ctx, tx, plan.group.ID, plan.group.Version)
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
		for i, t := range plan.templates {
			st.Members = append(st.Members, StackMember{
				Key: plan.members[i].Key, TemplateID: t.ID, TemplateName: t.Name,
				TemplateVersion: t.Version, TemplateRevision: t.Revision, SourceVersionID: t.SourceVersionID,
			})
		}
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
			if err := hostaction.Recheck(ctx, tx, scope.env, scope.app, scope.actor.ID, spec); err != nil {
				httpx.FailField(w, fmt.Sprintf("steps[%d].config.hosts", i), "主机、脚本登记或权限已变化，请重新核对")
				return
			}
		}
	}
	// The actor-scoped HTTP response cache handles normal replay. If it
	// disappears, a committed deployment must not create a second stack.
	key, alternate := stackRunKeys(r, scope.actor.ID, plan.steps)
	if key != "" {
		var accepted bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM exec_runs WHERE environment_id=$1 AND idempotency_key IN ($2,$3))`, scope.env, key, alternate).Scan(&accepted); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if accepted {
			httpx.Fail(w, 409, "部署已受理，请核对原执行记录")
			return
		}
	}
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

// templatesUnchanged selects every template again under the lock and compares
// it with the content that was checked.
func (s *Service) templatesUnchanged(w http.ResponseWriter, r *http.Request, tx *sql.Tx, plan stackPlan) bool {
	if x := plan.selection; x != nil {
		t, err := readTemplate(r.Context(), tx, x.binding.Request.TemplateID, x.binding.Request.TemplateVersion, "")
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			httpx.InternalError(w, err)
			return false
		}
		if err != nil || t.Revision != x.binding.Request.TemplateRevision {
			stackparams.Changed(w)
			return false
		}
		_, ok := x.binding.Resolve(w, r.Context(), tx, x.defs, s.ConfigCredentialKey, x.revision, true)
		return ok
	}
	locked, ok := memberTemplates(w, r, tx, plan.members)
	if !ok {
		return false
	}
	for i, t := range locked {
		if t.Revision != plan.templates[i].Revision {
			writeFailure(w, r, errRevision)
			return false
		}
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
			digest, problem, err := loadVersionSQLDigest(ctx, s.ControlDB, t.SourceVersionID, file)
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
