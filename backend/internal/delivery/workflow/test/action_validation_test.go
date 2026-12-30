package workflow_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

func TestDeliveryActionInputPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id, path := readyAcceptance(t, h, "命令校验")
	state := func() string {
		t.Helper()
		var raw string
		if err := h.DB.QueryRowContext(t.Context(), `SELECT jsonb_build_array(to_jsonb(p),
 (SELECT count(*) FROM delivery_v2_events WHERE project_id=p.id),
 (SELECT count(*) FROM audit_env_events WHERE resource_id=p.id),
 (SELECT count(*) FROM delivery_v2_plan_items WHERE project_id=p.id))::text
 FROM delivery_v2_projects p WHERE environment_id=$1 AND id=$2`, h.EnvID, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := state()
	// Send the original bytes so duplicate keys and trailing content survive.
	for _, tc := range []struct {
		name, route, body string
		status            int
		fields            []string
	}{
		{"incomplete", "/actions/accept", `{"reason":`, 400, nil},
		{"trailing", "/actions/abandon", `{"reason":"输入错误"}{}`, 400, nil},
		{"non-object", "/actions/verify", "[]", 422, []string{"body"}},
		{"null", "/plan", "null", 422, []string{"body"}},
		{"plan-type", "/plan", `{"forceReinstallServices":["svc",73]}`, 422, []string{"forceReinstallServices"}},
		{"plan-name", "/plan", `{"forceReinstall":["svc"]}`, 422, []string{"forceReinstall"}},
		{"retired-replan", "/actions/replan", `{}`, 404, nil},
		{"duplicate", "/plan", `{"forceReinstallServices":["a"],"forceReinstallServices":[]}`, 422, []string{"forceReinstallServices"}},
		{"empty-name", "/plan", `{"forceReinstallServices":["svc",null]}`, 422, []string{"forceReinstallServices"}},
		{"wrong-types", "/actions/start", `{"batchSize":2.1,"maxConcurrency":"TEST_VALUE","overallTimeoutSeconds":[],"confirmEnvironment":42}`, 422, []string{"batchSize", "maxConcurrency", "overallTimeoutSeconds", "confirmEnvironment"}},
		{"repeated", "/actions/retry", `{"batchSize":2,"batchSize":0,"useLatestParams":"TEST_VALUE","failureTolerancePercent":8.6}`, 422, []string{"batchSize", "useLatestParams", "failureTolerancePercent"}},
		{"bounds-start", "/actions/start", `{"batchSize":-1,"maxConcurrency":-1,"overallTimeoutSeconds":59,"failureTolerancePercent":101}`, 422, []string{"batchSize", "maxConcurrency", "overallTimeoutSeconds", "failureTolerancePercent"}},
		{"bounds-retry", "/actions/retry", `{"batchSize":-1,"maxConcurrency":-1,"overallTimeoutSeconds":86401,"failureTolerancePercent":-1}`, 422, []string{"batchSize", "maxConcurrency", "overallTimeoutSeconds", "failureTolerancePercent"}},
		{"partial-item", "/actions/waive", `{"planItemId":"` + id + `","reason":false,"stepKey":3}`, 422, []string{"reason", "stepKey"}},
		{"waive-negative-attempt", "/actions/waive", `{"planItemId":"` + id + `","expectedAttemptCount":-1}`, 422, []string{"expectedAttemptCount"}},
		{"skip-null-attempt", "/actions/skip", `{"planItemId":"` + id + `","expectedAttemptCount":null}`, 422, []string{"expectedAttemptCount"}},
		{"skip-fractional-attempt", "/actions/skip", `{"planItemId":"` + id + `","expectedAttemptCount":2.2}`, 422, []string{"expectedAttemptCount"}},
		{"waive-run-types", "/actions/waive", `{"planItemId":"` + id + `","expectedExecutionRunId":false,"expectedVerifyRunId":null}`, 422, []string{"expectedExecutionRunId", "expectedVerifyRunId"}},
		{"skip-run-types", "/actions/skip", `{"planItemId":"` + id + `","expectedExecutionRunId":null,"expectedVerifyRunId":12}`, 422, []string{"expectedExecutionRunId", "expectedVerifyRunId"}},
		{"removal-snapshot", "/actions/confirm-removed", `{"planItemId":"` + id + `","expectedAttemptCount":-1,"stepKey":true}`, 422, []string{"expectedAttemptCount", "stepKey"}},
		{"resolve-snapshot", "/actions/confirm-succeeded", `{"planItemId":"` + id + `","expectedExecutionRunId":null,"expectedVerifyRunId":[]}`, 422, []string{"expectedExecutionRunId", "expectedVerifyRunId"}},
		{"stale-time", "/actions/abandon", `{"reason":"停止交付","expectedProjectUpdatedAt":"not-a-time"}`, 422, []string{"expectedProjectUpdatedAt"}},
		{"null-time", "/actions/abandon", `{"reason":"停止交付","expectedProjectUpdatedAt":null}`, 422, []string{"expectedProjectUpdatedAt"}},
		{"short-reason", "/actions/abandon", `{"reason":"停"}`, 422, []string{"reason"}},
		{"missing-reason", "/actions/abandon", `{}`, 422, []string{"reason"}},
		{"empty-reason", "/actions/abandon", `{"reason":"  "}`, 422, []string{"reason"}},
		{"long-reason", "/actions/abandon", `{"reason":"` + strings.Repeat("字", 501) + `"}`, 422, []string{"reason"}},
		{"missing-item", "/actions/reconcile", `{"reason":"核对中"}`, 422, []string{"planItemId"}},
		{"null-fields", "/actions/abandon", `{"reason":null,"batchSize":null}`, 422, []string{"reason", "batchSize"}},
		{"malformed-reason", "/actions/abandon", `{"reason":"TEST_VALUE\u0000"}`, 422, []string{"reason"}},
		{"null-command", "/actions/accept", "null", 422, []string{"body"}},
		{"command-typo", "/actions/abandon", `{"reson":"TEST_VALUE"}`, 422, []string{"reson"}},
		{"unused-force-stop", "/actions/abandon", `{"forceStop":true}`, 422, []string{"forceStop"}},
		{"unused-false", "/actions/abandon", `{"forceStop":false}`, 422, []string{"forceStop"}},
		{"stop-parameters", "/actions/stop", `{"useLatestParams":true,"maxConcurrency":2}`, 422, []string{"maxConcurrency", "useLatestParams"}},
		{"plan-parameters", "/plan", `{"batchSize":2}`, 422, []string{"batchSize"}},
		{"transfer-without-id", "/actions/reconcile", `{"planItemId":"i","expectedPrerequisiteAttemptCount":1}`, 422, []string{"expectedPrerequisiteTargetId"}},
		{"transfer-negative", "/actions/confirm-succeeded", `{"planItemId":"i","expectedPrerequisiteTargetId":"t","expectedPrerequisiteAttemptCount":-1}`, 422, []string{"expectedPrerequisiteAttemptCount"}},
		{"transfer-nil", "/actions/abandon-item", `{"planItemId":"i","expectedPrerequisiteTargetId":"t","expectedPrerequisiteAttemptCount":null}`, 422, []string{"expectedPrerequisiteAttemptCount"}},
		{"transfer-on-skip", "/actions/skip", `{"planItemId":"i","expectedPrerequisiteTargetId":"t","expectedPrerequisiteAttemptCount":1}`, 422, []string{"expectedPrerequisiteTargetId", "expectedPrerequisiteAttemptCount"}},
		{"start-empty-revision", "/actions/start", `{"expectedExecutionRevision":""}`, 422, []string{"expectedExecutionRevision"}},
		{"retry-null-revision", "/actions/retry", `{"expectedExecutionRevision":null}`, 422, []string{"expectedExecutionRevision"}},
		{"stop-irrelevant-revision", "/actions/stop", `{"expectedExecutionRevision":"bad"}`, 422, []string{"expectedExecutionRevision"}},
		{"start-latest", "/actions/start", `{"useLatestParams":true}`, 422, []string{"useLatestParams"}},
		{"retry-reinstall", "/actions/retry", `{"forceReinstallServices":["lab"]}`, 422, []string{"forceReinstallServices"}},
		{"verify-strategy", "/actions/verify", `{"batchSize":2,"useLatestParams":true}`, 422, []string{"batchSize", "useLatestParams"}},
		{"verify-revision", "/actions/verify", `{"expectedExecutionRevision":"short"}`, 422, []string{"expectedExecutionRevision"}},
		{"verify-command", "/actions/verify", `{"reason":"TEST_VALUE"}`, 422, []string{"reason"}},
		{"navigation-does-not-advance", "/actions/next", `{}`, 404, nil},
		{"generation-only-at-plan", "/actions/plan", `{}`, 404, nil},
		{"blank-action", "/actions/%20", `{}`, 404, nil},
		{"unknown-action", "/actions/unknown-action", `{}`, 404, nil},
		{"retired-approve", "/actions/approve", `{"reason":"TEST_VALUE"}`, 404, nil},
		{"retired-pause", "/actions/pause", `{}`, 404, nil},
		{"retired-resume", "/actions/resume", `{}`, 404, nil},
		{"retired-type", "/actions/abandon", `{"forceStop":"true"}`, 422, []string{"forceStop"}},
		{"retired-command", "/actions/stop", `{"forceStop":true}`, 422, []string{"forceStop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.HTTP.URL+path+tc.route, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(h.AdminCookie)
			req.AddCookie(h.CSRFCookie)
			req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
			resp, err := h.HTTP.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != tc.status {
				t.Fatalf("status=%d want=%d err=%v", resp.StatusCode, tc.status, err)
			}
			if len(tc.fields) > 0 {
				assertWFFieldErrors(t, body, "TEST_VALUE", tc.fields...)
			}
			if state() != before {
				t.Fatal("rejected action changed project, plan, events or audit")
			}
		})
	}
	if state() != before {
		t.Fatal("invalid command changed project state")
	}
	var accepted workflow.AcceptanceReport
	h.API(http.MethodPost, path+"/actions/accept", nil, 200, &accepted)
	if accepted.ProjectID != id {
		t.Fatal("empty body did not accept the intended project")
	}
}

func TestDeliveryExecutionRevisionPostgres(t *testing.T) {
	read := func(t *testing.T, f planRegistryFixture) string {
		t.Helper()
		var p struct {
			ExecutionRevision string `json:"executionRevision"`
		}
		f.h.API("GET", f.path, nil, http.StatusOK, &p)
		if p.ExecutionRevision == "" {
			t.Fatalf("project detail omitted executionRevision")
		}
		return p.ExecutionRevision
	}
	t.Run("identical replan", func(t *testing.T) {
		f := newPlanRegistry(t, false)
		first := f.plan(t)
		f.stageAdmission(t)
		previous := read(t, f)
		if previous != read(t, f) {
			t.Fatal("unchanged detail replaced the revision")
		}
		second := f.plan(t)
		if first.PlanDigest != second.PlanDigest || first.Items[0].ID == second.Items[0].ID {
			t.Fatal("expected same plan digest with new item identities")
		}
		next := read(t, f)
		if previous == next {
			t.Fatal("replan reused old execution revision")
		}
		f.expectRollback(t, "/actions/start", map[string]any{"expectedExecutionRevision": previous}, 409)
		f.h.API("POST", f.path+"/actions/start", map[string]any{"expectedExecutionRevision": next}, 202, nil)
	})
	t.Run("retry same run", func(t *testing.T) {
		f, first := failedRollingGroup(t)
		before := read(t, f)
		var next workflow.Project
		f.h.API("POST", f.path+"/actions/retry", map[string]any{"expectedExecutionRevision": before}, 202, &next)
		if next.ExecutionRunID != first.ExecutionRunID || next.PlanItems[0].AttemptCount != 2 {
			t.Fatal("expected in-place retry")
		}
		if next.ExecutionRevision != "" {
			t.Fatal("an active run cannot be started or retried")
		}
		failRollingAttempt(t, f.h, next)
		retried := read(t, f)
		if retried == before {
			t.Fatal("attempt count not covered")
		}
		for _, action := range []string{"start", "retry"} {
			f.expectRollback(t, "/actions/"+action, map[string]any{"expectedExecutionRevision": before}, 409)
		}
		f.h.API("POST", f.path+"/actions/waive", map[string]string{"planItemId": next.PlanItems[1].ID, "reason": "缩小范围"}, 200, nil)
		reduced := read(t, f)
		if reduced == retried {
			t.Fatal("waiver did not update the execution revision")
		}
		f.expectRollback(t, "/actions/retry", map[string]any{"expectedExecutionRevision": retried, "useLatestParams": true}, 409)
		f.h.API("POST", f.path+"/actions/retry", map[string]any{"expectedExecutionRevision": reduced, "useLatestParams": true}, 202, nil)
	})
}
