package api

import (
	"errors"
	"net/http"

	"hiops/internal/deploy/api/stackparams"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/foundation"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

func foundationFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, foundation.ErrChanged), errors.Is(err, foundation.ErrInUse), errors.Is(err, foundation.ErrActive), errors.Is(err, foundation.ErrBusy):
		httpx.Fail(w, http.StatusConflict, err.Error())
	default:
		httpx.RespondReleaseError(w, err)
	}
}

func (s *Service) handleFoundations(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return
	}
	tx, err := scope.snapshot(r.Context())
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer tx.Rollback()
	decision, err := iam.Evaluate(r.Context(), tx, iam.AuthzRequest{SubjectID: scope.actor.ID, EnvID: scope.env, Permission: perm.PermDeliveryParamRead, ScopeType: perm.ScopeEnvironment})
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	catalog, err := foundation.Catalog(r.Context(), tx, scope.env, decision.Allowed)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, catalog)
}

// 两个版本只从登记脚本生成。检查版本既没有安装步骤，也没有安装参数。
func softwareTemplate(id string, b foundation.Blueprint, install bool) (TemplateRecord, []httpx.FieldError) {
	check := TemplateStep{Key: "check", Name: b.CheckScript.Name, Type: "script", Config: foundation.ScriptConfig(b.CheckScript), Policy: execution.StepPolicy{TimeoutSeconds: 180}}
	t := TemplateRecord{ID: id, Name: b.Name + " · 仅检查", Version: b.Version + ".check", Description: b.Description}
	if install {
		t.Name, t.Version = b.Name, b.Version
		t.Steps = []TemplateStep{{Key: "install", Name: b.InstallScript.Name, Type: "script", Config: foundation.ScriptConfig(b.InstallScript), Policy: execution.StepPolicy{TimeoutSeconds: 1800}}}
		check.DependsOn = []string{"install"}
	}
	t.Steps = append(t.Steps, check)
	params, fields := contract.ValidateAndNormalizeTemplateParams(b.Params(install))
	t.Parameters = params
	return t, fields
}

func (s *Service) handleSetupFoundation(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var in foundation.FoundationSetup
	if !readBody(w, r, &in, false) {
		return
	}
	ctx := r.Context()
	tx := scope.begin(w, r, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	access := perm.PermOpsRecordRead
	if in.Preset != "" {
		access = perm.PermOpsScriptWrite
	}
	if !scope.authorized(r, tx, access, nil) {
		httpx.Fail(w, 403, "当前账号没有所需的脚本仓库权限")
		return
	}
	b, err := foundation.Prepare(ctx, tx, scope.env, scope.actor.ID, in)
	if err != nil {
		foundationFailure(w, err)
		return
	}
	id := store.UID()
	check, fields := softwareTemplate(id, b, false)
	if len(fields) > 0 {
		httpx.FailFields(w, fields)
		return
	}
	install, fields := softwareTemplate(id, b, true)
	if len(fields) > 0 {
		httpx.FailFields(w, fields)
		return
	}
	check, err = SaveTemplate(ctx, tx, scope.env, scope.actor.ID, check)
	if err == nil {
		install, err = SaveTemplate(ctx, tx, scope.env, scope.actor.ID, install)
	}
	if err == nil {
		err = b.Save(ctx, tx, scope.env, id, install.Revision, check.Revision)
	}
	if err != nil {
		foundationFailure(w, err)
		return
	}
	plan, err := foundation.Plan(ctx, tx, scope.env, id)
	if err != nil {
		foundationFailure(w, err)
		return
	}
	detail := map[string]any{"preset": plan.Preset, "version": plan.Version, "installScriptId": b.InstallScriptID, "checkScriptId": b.CheckScriptID}
	if scope.commit(w, r, tx, "deploy.foundation.setup", id, detail) {
		httpx.WriteJSON(w, http.StatusCreated, plan)
	}
}

func (s *Service) handleStartFoundation(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var in foundation.FoundationStart
	if !readBody(w, r, &in, false) {
		return
	}
	a, err := foundation.Resolve(r.Context(), scope.db, scope.env, in)
	if err != nil {
		foundationFailure(w, err)
		return
	}
	s.createStack(w, r, scope, stackparams.CreateInput{
		Name: a.Name, TemplateID: in.PlanID, TemplateVersion: a.Version, TemplateRevision: a.Revision,
		Parameters: a.Parameters, ConfirmEnvironment: in.ConfirmEnvironment,
	}, a)
}

type FoundationRemoval struct {
	Archived bool `json:"archived" label:"仅移出登记"`
}

func (s *Service) handleArchiveFoundation(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	action, permission := "deploy.foundation.archive", perm.PermDeployTemplateWrite
	stack, id := r.PathValue("stackId"), r.PathValue("id")
	if stack != "" {
		action, permission = "deploy.foundation.instance.archive", perm.PermDeployStackExecute
	}
	tx := scope.begin(w, r, permission, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	var err error
	if stack != "" {
		id, err = foundation.ArchiveInstance(r.Context(), tx, scope.env, stack)
	} else {
		err = foundation.ArchivePlan(r.Context(), tx, scope.env, id)
	}
	if err != nil {
		foundationFailure(w, err)
		return
	}
	if scope.commit(w, r, tx, action, id, map[string]any{"stackId": stack}) {
		httpx.WriteJSON(w, http.StatusOK, FoundationRemoval{Archived: true})
	}
}
