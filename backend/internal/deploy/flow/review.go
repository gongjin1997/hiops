package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"hiops/internal/deploy/foundation"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// An admitted resource is an ordinary deployment stack. Workflow code
// schedules dependencies. Only the deployment service compiles stack inputs.
type FoundationService interface {
	ReviewFoundation(context.Context, *sql.Tx, string, string, foundation.FoundationDeclaration, foundation.ClaimSet) (foundation.FoundationTarget, error)
	RunFoundation(context.Context, *sql.Tx, string, string, string, string, foundation.FoundationDeclaration, foundation.FoundationTarget) (string, error)
}

type WorkflowPreview struct {
	Targets map[string]foundation.FoundationTarget `json:"targets" required:"true" label:"按步骤标识列出主机、介质与实际操作"`
	Digest  string                                 `json:"digest" label:"确认基础软件执行范围使用的摘要"`
}

func (s *Service) preview(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var spec FlowTemplateSpec
	if !httpx.Decode(w, r, &spec) {
		return
	}
	if err := spec.Normalize(); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	ctx, env := r.Context(), r.PathValue("environment")
	tx, err := s.beginFlowChange(ctx, env, actor.ID)
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	defer tx.Rollback()
	review, err := s.review(ctx, tx, env, actor.ID, spec)
	if err != nil {
		httpx.StoreError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, 200, review)
}

func (s *Service) review(ctx context.Context, tx *sql.Tx, env, owner string, spec FlowTemplateSpec) (WorkflowPreview, error) {
	out := WorkflowPreview{Targets: make(map[string]foundation.FoundationTarget)}
	var requested []FlowStepSpec
	var issues httpx.FieldErrors
	claims := foundation.ClaimSet{}
	for i, n := range spec.Steps {
		if n.Kind != "foundation" {
			continue
		}
		if n.Foundation == nil || s.Foundations == nil {
			return out, httpx.ReleaseConflict("基础软件未配置，请检查编排模板")
		}
		target, err := s.Foundations.ReviewFoundation(ctx, tx, env, owner, *n.Foundation, claims)
		if err != nil {
			var reason *httpx.ReleaseError
			if errors.As(err, &reason) && (reason.Status == 422 || reason.Status == 409) {
				issues.Add(fmt.Sprintf("spec.steps[%d].foundation", i), n.Key+" · "+reason.Message)
				continue
			}
			return out, err
		}
		requested = append(requested, n)
		out.Targets[n.Key] = target
	}
	if issues.Any() {
		return out, issues.ReleaseError()
	}
	if len(requested) > 0 {
		raw, err := json.Marshal([]any{env, owner, requested, out.Targets})
		if err != nil {
			return out, err
		}
		out.Digest = store.SHA256Hex(raw)
	}
	return out, nil
}
