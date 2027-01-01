package api

import (
	"context"
	"database/sql"
	"errors"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/foundation"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

func (p *stackPlan) templateBinding() map[string]any {
	st := p.stack
	return map[string]any{"templateId": st.TemplateID, "templateVersion": st.TemplateVersion, "templateRevision": st.TemplateRevision}
}

// Foundation templates only use the pinned pair of registered scripts and
// repository files. The exact host and script sync are checked by Launch.Bind.
// No database catalog, API policy or other unrelated integration is needed.
func (s *Service) softwarePlan(ctx context.Context, tx *sql.Tx, scope envScope, id string, a *foundation.Launch) (stackPlan, error) {
	plan, err := readStackPlan(ctx, tx, scope.env, id, a.Version, a.Revision, false)
	if err != nil {
		return plan, err
	}
	if len(plan.templates) != 1 || !plan.templates[0].Foundation || plan.revision != a.Revision || len(plan.templates[0].Steps) == 0 {
		return plan, httpx.ReleaseConflict("软件方案已变化，请重新选择")
	}
	if err = store.LockScripts(ctx, tx, scope.env, true); err != nil {
		return plan, err
	}
	plan.launch = a
	t := &plan.templates[0]
	builder := stepContext{softwareTx: tx, ctx: ctx, actor: scope.actor.ID, run: true, definitions: indexParams(plan.params, nil), values: contract.ResolveStackParameters(&plan.fields, plan.params, a.Parameters)}
	if media := a.Installation; media != nil {
		builder.installDir = media.Dir
		stageMedia(t, media)
	}
	available := stepAvailability{envID: scope.env, byType: map[string]execution.ExecutorDescriptor{}, supported: map[string]bool{}}
	for _, d := range s.ExecutionService.Registry.List() {
		if (d.Type == "sendFile" || d.Type == "script") && listedStep(d) {
			d.Available = true
			available.byType[d.Type] = d
			available.supported[d.Type] = true
		}
	}
	plan.steps, err = builder.specs(&plan.fields, &available, *t, 0, "", contract.NewStepGraph(nil))
	if errors.Is(err, errRepositoryAccess) {
		return plan, &httpx.ReleaseError{Status: 403, Message: "当前环境的仓库文件访问权限不足"}
	}
	if err != nil {
		return plan, err
	}
	if plan.fields.Any() {
		return plan, plan.fields.ReleaseError()
	}
	if len(plan.steps) == 0 {
		return plan, httpx.ReleaseConflict("软件方案没有可执行步骤")
	}
	plan.stack.Name = a.Name
	plan.stack.Parameters = builder.stackParameters()
	return plan, nil
}
