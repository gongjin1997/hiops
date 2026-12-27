package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/configupdate"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/iam/token"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

// Keep the normal field registry for the other step types. The row editor
// obtains identity columns from the current environment's candidate service.
func (s *Service) deploymentLibrary(items []execution.ExecutorDescriptor) []any {
	views := stepLibrary(items)
	out := make([]any, len(views))
	for i, v := range views {
		if v.InputFields != nil && hoststep.Fields(v.Type) != nil && keyring.ValidateRequiredCredentialKey(s.ConfigCredentialKey) != nil {
			for j, f := range *v.InputFields {
				if f.Type == "password" {
					(*v.InputFields)[j].UnavailableReason = hoststep.MissingKey
				}
			}
		}
		out[i] = v
		if v.Type == configupdate.Type {
			out[i] = struct {
				execution.ExecutorDescriptor
				InputFields []inputField `json:"inputFields"`
			}{v.ExecutorDescriptor, []inputField{{Key: "configs", Type: "configUpdates", Required: true}}}
		}
	}
	return out
}

func (s *Service) validateDeployment(w http.ResponseWriter, r *http.Request, actor string, steps []TemplateStep, defs []TemplateParam, component bool) bool {
	extra, err := s.configWriteFields(r, actor, steps, defs, component)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if len(extra) == 0 {
		return s.checkStepWrites(w, r, actor, steps, defs, component)
	}
	other, err := s.stepWriteFields(r, steps, stepContext{component: component, definitions: defs, actor: actor})
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	httpx.FailFields(w, append(other, extra...))
	return false
}

func configResolver(defs []TemplateParam, component bool, run *stepContext) configupdate.Resolve {
	return func(key string) (string, bool) {
		if key == "" || strings.ContainsAny(key, "{}$") {
			return "", false
		}
		if component {
			return "", true
		}
		for _, d := range defs {
			if d.Key == key && !d.Sensitive && (d.Type == ParamTypeString || d.Type == ParamTypeBool) {
				if run == nil {
					return "", true
				}
				// A sibling may declare the same key sensitive. Honor the
				// strongest declaration of the merged group before substituting.
				for _, group := range run.definitions {
					if group.Key == key && group.Sensitive {
						return "", false
					}
				}
				v, ok := run.values[key]
				return v, ok && v != ""
			}
		}
		return "", false
	}
}

func checkConfigPolicy(e stepErrors) {
	// An atomic batch has no partially successful or automatically retried rows.
	p := e.st.Policy
	if p.RetryCount != 0 {
		e.add("policy.retryCount", "配置更新须在核对后人工重试整批")
	}
	if p.FailureTolerancePercent != 0 {
		e.add("policy.failureTolerancePercent", "配置更新不能容忍部分失败")
	}
	if p.OnFailure == execution.OnFailureContinue {
		e.add("policy.onFailure", "配置更新失败后须停止并核对")
	}
}

func configPath(e stepErrors) string {
	if e.st.fromStore {
		return e.path + ".config.configs"
	}
	return e.path + "." + e.st.property("configs")
}

func (s *Service) configWriteFields(r *http.Request, actor string, steps []TemplateStep, defs []TemplateParam, component bool) ([]httpx.FieldError, error) {
	var fields httpx.FieldErrors
	var db *sql.DB
	binding := configupdate.Binding{Env: r.PathValue("environment"), Actor: actor}
	for i := range steps {
		st := &steps[i]
		if st.Type != configupdate.Type {
			continue
		}
		e := atStep(&fields, st, 0, i)
		checkConfigPolicy(e)
		if st.Config["configs"] == nil {
			e.add("type", "更新配置需要先选择普通配置项")
		}
		path := configPath(e)
		var input httpx.FieldErrors
		rows := configupdate.Parse(st.Config, path, &input, configResolver(defs, component, nil))
		for _, issue := range input.List() {
			fields.Add(issue.Field, issue.Message)
		}
		if len(rows) == 0 {
			continue
		}
		if db == nil {
			if keyring.ValidateRequiredCredentialKey(s.ConfigCredentialKey) != nil {
				// A missing implementation is already reported by stepWriteFields.
				// Keep the key guard for an independently registered executor.
				if s.ExecutionService == nil || s.ExecutionService.Registry == nil {
					continue
				}
				impl, registered := s.ExecutionService.Registry.Get(configupdate.Type)
				desc, described := impl.(execution.DescribedExecutor)
				if registered && (!described || listedStep(desc.Descriptor())) {
					e.add("type", "当前环境无法保护配置快照")
				}
				continue
			}
			if err := configupdate.CanWrite(r.Context(), s.ControlDB, binding.Env, actor, false); err != nil {
				if !errors.Is(err, configupdate.ErrPermission) {
					return nil, err
				}
				e.add("type", "没有本环境的配置写入权限")
				continue
			}
			var err error
			db, binding.App, err = s.OpenEnvDB(r.Context(), binding.Env)
			if err != nil {
				return nil, err
			}
		}
		if err := configupdate.Check(r.Context(), db, binding, rows, path, &fields); err != nil {
			return nil, err
		}
	}
	return fields.List(), nil
}

// Plan single and grouped stacks with the same row identity and value checks.
// Freeze the execution input after the kernel step keys have been assigned.
func (s *Service) deploymentSpecs(r *http.Request, builder stepContext, fields *httpx.FieldErrors, a *stepAvailability, tpl TemplateRecord, member int, prefix string, base []string) ([]execution.StepSpec, error) {
	builder.key = s.ConfigCredentialKey
	builder.controlDB = s.ControlDB
	for i := range tpl.Steps {
		st := &tpl.Steps[i]
		if !st.Disable && hoststep.Fields(st.Type) != nil {
			raw, _ := token.IsIAMBearerToken(r.Header.Get("Authorization"))
			id, err := apicall.TokenID(r, s.ControlDB, builder.actor, raw)
			if err != nil {
				atStep(fields, st, member, i).add("type", "无法核实原执行人授权")
				return nil, nil
			}
			builder.tokenID = id
			break
		}
	}
	specs, err := builder.specs(fields, a, tpl, member, prefix, base)
	if err != nil {
		return nil, err
	}
	// specs already rejected each unavailable API step. Preparing it again
	// would add an unrelated ownership error for an unbound legacy template.
	if a.byType[execution.APICallType].Available {
		s.prepareAPISpecs(r, builder, fields, tpl, member, prefix, specs)
	}
	var allowed bool
	var tokenID string
	for i := range tpl.Steps {
		st := &tpl.Steps[i]
		if st.Type != configupdate.Type || st.Disable {
			continue
		}
		e := atStep(fields, st, member, i)
		checkConfigPolicy(e)
		if !a.byType[configupdate.Type].Available && st.Config["configs"] == nil {
			continue
		}
		if !allowed {
			err := configupdate.CanWrite(builder.ctx, s.ControlDB, a.envID, builder.actor, true)
			if errors.Is(err, configupdate.ErrPermission) {
				e.add("type", configupdate.ErrPermission.Error())
				continue
			}
			if err != nil {
				return nil, err
			}
			if raw, bearer := token.IsIAMBearerToken(r.Header.Get("Authorization")); bearer {
				err = s.ControlDB.QueryRowContext(builder.ctx, `SELECT id FROM iam_tokens WHERE token_hash=$1 AND owner_type='user' AND owner_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp()`, store.TokenDigest(raw), builder.actor).Scan(&tokenID)
				if err != nil {
					e.add("type", "原执行人令牌已失效")
					continue
				}
			} else if store.SubjectTypeFromContext(builder.ctx) == store.SubjectTypePersonalToken {
				e.add("type", "无法核实原执行人令牌")
				continue
			}
			allowed = true
		}
		path := configPath(e)
		binding := configupdate.Binding{Env: a.envID, App: builder.app, Actor: builder.actor, Step: prefix + stepKey(*st, i)}
		var issues httpx.FieldErrors
		rows := configupdate.Parse(st.Config, path, &issues, configResolver(tpl.Parameters, false, &builder))
		if err := configupdate.Check(builder.ctx, builder.db, binding, rows, path, &issues); err != nil {
			return nil, err
		}
		if issues.Any() || !a.byType[configupdate.Type].Available {
			for _, issue := range issues.List() {
				fields.Add(issue.Field, issue.Message)
			}
			continue
		}
		for j := range specs {
			if specs[j].Key != binding.Step || specs[j].ExecutorType != configupdate.Type {
				continue
			}
			specs[j].Input, err = configupdate.Freeze(s.ConfigCredentialKey, binding, rows, tokenID)
			if err != nil {
				return nil, err
			}
			specs[j].PreparedConfig = true
			break
		}
	}
	return specs, nil
}

func (s *Service) validateConfigRetry(r *http.Request, db *sql.DB, app string, run execution.Run, stepID string) []httpx.FieldError {
	var fields httpx.FieldErrors
	for _, st := range run.Steps {
		if st.ExecutorType != configupdate.Type && hoststep.Fields(st.ExecutorType) == nil {
			continue
		}
		selected := stepID == "" || st.ID == stepID || st.StepKey == stepID
		retryable := st.Status == execution.StatusFailed || st.Status == execution.StatusManualIntervention
		if st.Status != execution.StatusCancelled && !(selected && retryable) {
			continue
		}
		if hoststep.Fields(st.ExecutorType) != nil {
			tx, err := db.BeginTx(r.Context(), nil)
			if err == nil {
				err = hostaction.Recheck(r.Context(), tx, r.PathValue("environment"), app, run.Actor, execution.StepSpec{Key: st.StepKey, ExecutorType: st.ExecutorType, Input: st.Input})
				tx.Rollback()
			}
			if err != nil {
				fields.Add(fmt.Sprintf("steps[%d].config.hosts", st.Position), "原主机、脚本或执行权限已变化，请重新核对后建栈")
			}
			continue
		}
		b := configupdate.Binding{Env: r.PathValue("environment"), App: app, Actor: run.Actor, Step: st.StepKey}
		if configupdate.CanWrite(r.Context(), s.ControlDB, b.Env, b.Actor, true) != nil ||
			configupdate.ValidateSnapshot(r.Context(), s.ControlDB, db, s.ConfigCredentialKey, b, st.Input) != nil {
			fields.Add(fmt.Sprintf("steps[%d].config.configs", st.Position), "配置项、原执行人权限或修订已变化，请重新核对后建栈")
		}
	}
	return fields.List()
}

// The legacy model and the unified API share deploy_templates. Persist a single
// distinct attribute so the model's configs parser cannot execute this batch.
const configRowsKey = "configUpdateRows"

func storedDeploymentSteps(steps []TemplateStep) []map[string]any {
	out := storedSteps(steps)
	for i, step := range steps {
		if step.Type == execution.APICallType {
			for key := range step.Config {
				delete(out[i], key)
			}
			out[i][storedAPIKey] = step.Config
		}
		if step.Type == configupdate.Type {
			out[i][configRowsKey] = out[i]["configs"]
			delete(out[i], "configs")
		}
	}
	return out
}

// Never publish legacy configs, unknown fields or mixed formats. The original
// document remains untouched. Admission reports the missing type or rows once.
func protectLegacyConfig(st *TemplateStep) {
	if st.Type != configupdate.Type {
		return
	}
	rows, ok := st.Config[configRowsKey]
	if !ok || !st.flat || len(st.Config) != 1 || len(st.inputErrors) != 0 {
		st.Config, st.extra = nil, nil
		return
	}
	st.Config = map[string]any{"configs": rows}
	var fs httpx.FieldErrors
	configupdate.Parse(st.Config, "configs", &fs, configResolver(nil, true, nil))
	if fs.Any() {
		st.Config, st.extra = nil, nil
	}
}
