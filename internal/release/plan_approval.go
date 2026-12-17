package release

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"sync"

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
	schemas := map[string]any{}
	openapi.ReflectSchema(struct {
		ReleaseCreate ReleaseInput
		ReleaseAction ReleaseActionConfirmRequest
		NodeCreate    ReleaseNodeCreateRequest
		ConfigCreate  ReleaseConfigCreateRequest
		ConfigUpdate  ReleaseConfigUpdateRequest
	}{}, schemas)
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "release_api_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST /environments/{project}/releases": {
				RequestSchema: "ReleaseInput",
				SuccessStatus: "201",
			},
			"POST /environments/{project}/releases/{release}/retry": {
				RequestSchema:       "ReleaseActionConfirmRequest",
				RequestBodyOptional: true,
			},
			"POST /environments/{project}/releases/{release}/rollback": {
				RequestSchema:       "ReleaseActionConfirmRequest",
				RequestBodyOptional: true,
			},
			"GET /environments/{project}/releases/{release}/events": {
				Summary: "获取软件发布事件列表或事件流",
			},
			"POST /environments/{project}/nodes": {
				RequestSchema: "ReleaseNodeCreateRequest",
				SuccessStatus: "201",
			},
			"POST /environments/{project}/configs": {
				RequestSchema: "ReleaseConfigCreateRequest",
				SuccessStatus: "201",
			},
			"PUT /environments/{project}/configs/{config}": {
				RequestSchema: "ReleaseConfigUpdateRequest",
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
