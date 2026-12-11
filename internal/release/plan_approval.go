package release

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "release_plan_approval",
		Schemas: map[string]any{
			"ChangePlanEnvelope": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":             map[string]any{"type": "string"},
					"state":          map[string]any{"type": "string"},
					"revision":       map[string]any{"type": "integer"},
					"planKind":       map[string]any{"type": "string", "enum": []string{"release", "delivery_plan", "workflow_run", "ops_job"}},
					"planRef":        map[string]any{"type": "string"},
					"planDigest":     map[string]any{"type": "string"},
					"approvedDigest": map[string]any{"type": "string"},
				},
			},
		},
	})
}

// PlanApprovalSchema defines Migration v150:
//   - Change plans become immutable plan-digest approval envelopes (Issue 38 / P5-05)
//   - DB trigger forbids modifying spec/plan_digest once approved
//   - Release records gain max_concurrent_downloads, max_concurrent_installs (Issue 28b),
//     execution_run_id linkage, and generic-tar package format support.
const PlanApprovalSchema = `
ALTER TABLE release_change_plans ADD COLUMN IF NOT EXISTS plan_kind text NOT NULL DEFAULT 'release';
ALTER TABLE release_change_plans ADD COLUMN IF NOT EXISTS plan_ref text NOT NULL DEFAULT '';
ALTER TABLE release_change_plans ADD COLUMN IF NOT EXISTS plan_digest text NOT NULL DEFAULT '';
ALTER TABLE release_change_plans ADD COLUMN IF NOT EXISTS plan_summary jsonb NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE release_change_plans ADD COLUMN IF NOT EXISTS approved_digest text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS release_change_plans_digest_idx ON release_change_plans(project_id, plan_kind, approved_digest);

ALTER TABLE release_records ADD COLUMN IF NOT EXISTS max_concurrent_downloads integer NOT NULL DEFAULT 0 CHECK (max_concurrent_downloads >= 0);
ALTER TABLE release_records ADD COLUMN IF NOT EXISTS max_concurrent_installs integer NOT NULL DEFAULT 0 CHECK (max_concurrent_installs >= 0);
ALTER TABLE release_records ADD COLUMN IF NOT EXISTS execution_run_id text NOT NULL DEFAULT '';
ALTER TABLE release_records DROP CONSTRAINT IF EXISTS relay_releases_package_format_check;
ALTER TABLE release_records DROP CONSTRAINT IF EXISTS release_records_package_format_check;
ALTER TABLE release_records ADD CONSTRAINT release_records_package_format_check CHECK (package_format IN ('','executable','elasticsearch-tar','generic-tar'));

CREATE OR REPLACE FUNCTION hiops_change_plan_approved_immutable() RETURNS trigger AS $$
BEGIN
 IF OLD.state <> 'submitted' THEN
  IF NEW.spec IS DISTINCT FROM OLD.spec
   OR NEW.plan_kind IS DISTINCT FROM OLD.plan_kind
   OR NEW.plan_ref IS DISTINCT FROM OLD.plan_ref
   OR NEW.plan_digest IS DISTINCT FROM OLD.plan_digest
   OR (OLD.approved_digest <> '' AND NEW.approved_digest IS DISTINCT FROM OLD.approved_digest) THEN
   RAISE EXCEPTION '变更单批准后计划内容与摘要不可修改（问题 38）';
  END IF;
 END IF;
 RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS release_change_plans_approved_immutable_trg ON release_change_plans;
CREATE TRIGGER release_change_plans_approved_immutable_trg
 BEFORE UPDATE ON release_change_plans
 FOR EACH ROW EXECUTE FUNCTION hiops_change_plan_approved_immutable();
`

// ComputeReleaseChangeDigest returns the canonical SHA-256 digest of a release change spec.
func ComputeReleaseChangeDigest(spec changeSpec) string {
	normBatches := make([][]string, len(spec.Batches))
	for i, b := range spec.Batches {
		cp := append([]string(nil), b...)
		slices.Sort(cp)
		normBatches[i] = cp
	}
	raw, _ := json.Marshal(struct {
		PackageFormat   string     `json:"packageFormat"`
		Application     string     `json:"application"`
		Environment     string     `json:"environment"`
		ArtifactID      string     `json:"artifactId"`
		ConfigVersionID string     `json:"configVersionId"`
		Batches         [][]string `json:"batches"`
	}{
		PackageFormat:   strings.TrimSpace(spec.PackageFormat),
		Application:     strings.TrimSpace(spec.Application),
		Environment:     strings.TrimSpace(spec.Environment),
		ArtifactID:      strings.TrimSpace(spec.ArtifactID),
		ConfigVersionID: strings.TrimSpace(spec.ConfigVersionID),
		Batches:         normBatches,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// VerifyPlanApproval enforces Issue 38: execution may proceed ONLY if changeID is approved in
// projectID, matches expectedPlanKind & expectedPlanRef (preventing cross-plan reuse), and its
// frozen approved_digest equals livePlanDigest (preventing post-approval plan modification).
func VerifyPlanApproval(ctx context.Context, db *sql.DB, projectID, changeID, expectedPlanKind, expectedPlanRef, livePlanDigest string) error {
	changeID = strings.TrimSpace(changeID)
	livePlanDigest = strings.ToLower(strings.TrimSpace(livePlanDigest))
	if changeID == "" {
		return errors.New("目标涉及受保护部署目标，必须提供已批准且绑定当前计划摘要的变更单（approvedChangeId）")
	}
	if livePlanDigest == "" {
		return errors.New("当前计划缺少有效摘要，无法核对变更审批")
	}
	var state, kind, ref, approvedDigest string
	err := db.QueryRowContext(ctx, `SELECT state, plan_kind, plan_ref, approved_digest
FROM release_change_plans WHERE project_id=$1 AND id=$2`, projectID, changeID).Scan(&state, &kind, &ref, &approvedDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("变更单 %s 不存在或不属于当前环境", changeID)
	}
	if err != nil {
		return err
	}
	if state != "approved" && state != "paused" && state != "running" {
		return fmt.Errorf("变更单 %s 当前状态为 %s，未处于已批准放行状态", changeID, state)
	}
	if expectedPlanKind != "" && kind != expectedPlanKind {
		return fmt.Errorf("变更单 %s 绑定的计划类型为 %s，不能用于放行 %s 计划", changeID, kind, expectedPlanKind)
	}
	if expectedPlanRef != "" && ref != "" && ref != expectedPlanRef {
		return fmt.Errorf("变更单 %s 绑定对象为 %s，不能用于放行另一份计划 %s", changeID, ref, expectedPlanRef)
	}
	if strings.TrimSpace(approvedDigest) == "" || !strings.EqualFold(approvedDigest, livePlanDigest) {
		return fmt.Errorf("变更单 %s 批准的计划摘要与当前待执行计划不一致（批准后计划被修改或试图跨计划复用），必须重新审批", changeID)
	}
	return nil
}

type downloadConcurrencyTracker struct {
	mu     sync.Mutex
	active map[string]int
}

func (t *downloadConcurrencyTracker) acquire(releaseID string, limit int) bool {
	if limit <= 0 {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active == nil {
		t.active = map[string]int{}
	}
	if t.active[releaseID] >= limit {
		return false
	}
	t.active[releaseID]++
	return true
}

func (t *downloadConcurrencyTracker) release(releaseID string, limit int) {
	if limit <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if cur := t.active[releaseID]; cur > 1 {
		t.active[releaseID] = cur - 1
	} else {
		delete(t.active, releaseID)
	}
}

func (s *Service) registerChangeExtensionRoutes(m *http.ServeMux) {
	p := "/environments/{project}/changes"
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method: "PATCH", Pattern: p + "/{change}",
		Permission: perm.PermReleaseChangeCreate, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "release", OperationID: "patchChangePlan", Summary: "修改未批准变更单（已批准变更单禁止修改计划摘要）",
	}, s.changesPatch)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method: "POST", Pattern: p + "/{change}/actions/retry-batch",
		Permission: perm.PermReleaseChangeExec, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "release", OperationID: "retryChangeBatch", Summary: "重试当前失败变更批次（问题 30a）",
	}, func(w http.ResponseWriter, r *http.Request) {
		s.changesNamedAction(w, r, "retry-batch")
	})
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method: "POST", Pattern: p + "/{change}/actions/abandon-remaining",
		Permission: perm.PermReleaseChangeExec, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Idempotent: true, Tag: "release", OperationID: "abandonRemainingChangeBatches", Summary: "放弃变更单剩余未执行批次（问题 30a）",
	}, func(w http.ResponseWriter, r *http.Request) {
		s.changesNamedAction(w, r, "abandon-remaining")
	})
}

func (s *Service) changesPatch(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "operator"); !ok {
		return
	}
	var state string
	err := s.DB.QueryRowContext(r.Context(), `SELECT state FROM release_change_plans WHERE project_id=$1 AND id=$2`,
		r.PathValue("project"), r.PathValue("change")).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "变更单不存在")
		return
	}
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if state != "submitted" {
		httpx.FailGate(w, http.StatusConflict, "变更单已批准或已进入执行，计划内容与摘要不可修改，请新建变更重新审批", []httpx.GateViolation{{
			Code:    "approved_change_immutable",
			Message: "批准后的变更计划摘要不可修改（问题 38）",
		}})
		return
	}
	httpx.Fail(w, http.StatusConflict, "请撤销并重新提交变更单以变更计划内容")
}

func (s *Service) changesNamedAction(w http.ResponseWriter, r *http.Request, action string) {
	var body struct {
		Reason   string `json:"reason"`
		Revision int    `json:"revision"`
	}
	if !httpx.Decode(w, r, &body) {
		return
	}
	s.executeChangeAction(w, r, action, body.Reason, body.Revision)
}
