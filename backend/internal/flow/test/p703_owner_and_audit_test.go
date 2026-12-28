package flow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"testing"
	"time"

	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

// TestFlowP703OwnerDisplayNameAndAuditDetailsPostgres verifies DEF-P703-01 and DEF-P703-03:
//  1. GET /workflows and GET /workflows/runs/{run} resolve flow_runs.owner_id via iam_users
//     so non-admin members with UUID user IDs display their human name instead of leaking a raw UUID.
//  2. Environment audit rows for workflow.version, workflow.run, workflow.approve, workflow.reject,
//     and terminal workflow.succeeded/failed retain structured revision, step, action, and reason details.
func TestFlowP703OwnerDisplayNameAndAuditDetailsPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	const opDisplayName = "编排审计复核员"
	var created struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
		TemporaryPassword string `json:"temporaryPassword"`
	}
	h.API(http.MethodPost, "/api/v1/accounts", map[string]any{
		"username": "p703-audit-op",
		"name":     opDisplayName,
	}, http.StatusCreated, &created)
	opID := created.Account.ID
	if opID == "" {
		t.Fatal("expected created operator account ID")
	}
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+opID, map[string]any{
		"level": "operate",
	}, http.StatusOK, nil)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	opClient := &http.Client{Jar: jar}
	doAs := func(method, path string, body any, headers map[string]string, want int, out any) {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			r = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, h.HTTP.URL+path, r)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		testkit.AttachCSRF(opClient, req)
		resp, err := opClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s %s status=%d want=%d body=%s", method, path, resp.StatusCode, want, string(raw))
		}
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				t.Fatalf("decode %s %s: %v (%s)", method, path, err, string(raw))
			}
		}
	}

	// Finish operator's mandatory first password change and log in with final password.
	const opPass = "P703AuditOp!2026"
	doAs(http.MethodPost, "/api/v1/login", map[string]string{"username": "p703-audit-op", "password": created.TemporaryPassword}, nil, http.StatusOK, nil)
	doAs(http.MethodPost, "/api/v1/me/password", map[string]string{"current": created.TemporaryPassword, "new": opPass}, nil, http.StatusOK, nil)
	jar2, _ := cookiejar.New(nil)
	opClient.Jar = jar2
	doAs(http.MethodPost, "/api/v1/login", map[string]string{"username": "p703-audit-op", "password": opPass}, nil, http.StatusOK, nil)

	var v1, v2 struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	doAs(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name":  "p703-audit-tpl",
			"steps": []map[string]any{{"key": "gate_v1", "kind": "checkpoint", "after": []string{}}},
		},
	}, nil, http.StatusCreated, &v1)
	doAs(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/templates", map[string]any{
		"id":               v1.ID,
		"expectedRevision": 1,
		"spec": map[string]any{
			"name":  "p703-audit-tpl",
			"steps": []map[string]any{{"key": "gate_v2", "kind": "checkpoint", "after": []string{}}},
		},
	}, nil, http.StatusCreated, &v2)

	// Start run on specified older revision v1, approve checkpoint with reason.
	var runApprove, runReject struct {
		ID string `json:"id"`
	}
	doAs(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs", map[string]any{
		"template": v1.ID,
		"revision": 1,
	}, map[string]string{"Idempotency-Key": "p703-appr-" + store.UID()}, http.StatusCreated, &runApprove)
	if err := h.Server.FlowService().AdvanceFlow(ctx, h.EnvID, runApprove.ID); err != nil {
		t.Fatal(err)
	}
	const apprReason = "已核对修订v1检查点放行"
	doAs(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+runApprove.ID+"/actions/approve", map[string]any{
		"key":    "gate_v1",
		"reason": apprReason,
	}, nil, http.StatusOK, nil)
	if err := h.Server.FlowService().AdvanceFlow(ctx, h.EnvID, runApprove.ID); err != nil {
		t.Fatal(err)
	}

	// Start run on revision v2, reject checkpoint with reason.
	doAs(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs", map[string]any{
		"template": v1.ID,
		"revision": 2,
	}, map[string]string{"Idempotency-Key": "p703-rej-" + store.UID()}, http.StatusCreated, &runReject)
	if err := h.Server.FlowService().AdvanceFlow(ctx, h.EnvID, runReject.ID); err != nil {
		t.Fatal(err)
	}
	const rejReason = "检查点复核驳回阻断"
	doAs(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+runReject.ID+"/actions/reject", map[string]any{
		"key":    "gate_v2",
		"reason": rejReason,
	}, nil, http.StatusOK, nil)
	if err := h.Server.FlowService().AdvanceFlow(ctx, h.EnvID, runReject.ID); err != nil {
		t.Fatal(err)
	}

	// Both the overview and the full history return the actor's display name.
	type item struct{ ID, Template, Owner string }
	var list struct{ LatestRuns []item }
	doAs(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/workflows", nil, nil, http.StatusOK, &list)
	var found int
	for _, r := range list.LatestRuns {
		if r.Template != v1.ID {
			continue
		}
		found++
		if r.Owner != opDisplayName {
			t.Fatalf("latest run %s owner=%q want %q", r.ID, r.Owner, opDisplayName)
		}
	}
	if found != 1 {
		t.Fatalf("expected one latest run per template, got %d", found)
	}
	var page struct{ Items []item }
	doAs(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/workflows/templates/"+v1.ID+"/runs", nil, nil, http.StatusOK, &page)
	if len(page.Items) != 2 {
		t.Fatalf("expected two runs, got %d", len(page.Items))
	}
	for _, r := range page.Items {
		if r.Owner != opDisplayName || r.Template != v1.ID {
			t.Fatalf("history run %+v", r)
		}
	}
	var det struct {
		Run struct {
			ID       string `json:"id"`
			Owner    string `json:"owner"`
			Revision int    `json:"revision"`
			State    string `json:"state"`
		} `json:"run"`
		Steps  []struct{ StartedAt, EndedAt time.Time }
		Events []struct {
			Step   string `json:"step"`
			Action string `json:"action"`
			Actor  string `json:"actor"`
			Reason string `json:"reason"`
		} `json:"events"`
	}
	doAs(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/workflows/runs/"+runApprove.ID, nil, nil, http.StatusOK, &det)
	if len(det.Steps) != 1 || det.Steps[0].StartedAt.IsZero() || det.Steps[0].EndedAt.Before(det.Steps[0].StartedAt) {
		t.Fatalf("checkpoint interval: %+v", det.Steps)
	}
	if det.Run.Owner != opDisplayName || det.Run.Revision != 1 || det.Run.State != "succeeded" {
		t.Fatalf("readFlow run mismatch: %+v", det.Run)
	}

	// 2. Verify DEF-P703-03: environment audit rows carry revision, step, action, and reason details.
	var auditResp struct {
		Items []struct {
			Action    string         `json:"action"`
			ActorID   string         `json:"actorId"`
			ActorName string         `json:"actorName"`
			Detail    map[string]any `json:"detail"`
		} `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/audit-logs?resourceId="+v1.ID, nil, http.StatusOK, &auditResp)
	var sawVer1, sawVer2 bool
	for _, it := range auditResp.Items {
		if it.Action == "workflow.version" && it.ActorName == opDisplayName && it.Detail["name"] == "p703-audit-tpl" {
			if it.Detail["revision"] == float64(1) {
				sawVer1 = true
			}
			if it.Detail["revision"] == float64(2) {
				sawVer2 = true
			}
		}
	}
	if !sawVer1 || !sawVer2 {
		t.Fatalf("workflow.version audit details incomplete: v1=%v v2=%v items=%+v", sawVer1, sawVer2, auditResp.Items)
	}

	auditResp.Items = nil
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/audit-logs?resourceId="+runApprove.ID, nil, http.StatusOK, &auditResp)
	var sawRun, sawApprove, sawSucceeded bool
	for _, it := range auditResp.Items {
		switch it.Action {
		case "workflow.run":
			sawRun = it.ActorName == opDisplayName && it.Detail["revision"] == float64(1) && it.Detail["template"] == v1.ID
		case "workflow.approve":
			sawApprove = it.ActorName == opDisplayName && it.Detail["step"] == "gate_v1" && it.Detail["action"] == "approve" && it.Detail["reason"] == apprReason
		case "workflow.succeeded":
			sawSucceeded = it.ActorName == "系统调度" && it.Detail["state"] == "succeeded"
		}
	}
	if !sawRun || !sawApprove || !sawSucceeded {
		t.Fatalf("approve audit details incomplete: run=%v approve=%v succeeded=%v items=%+v", sawRun, sawApprove, sawSucceeded, auditResp.Items)
	}

	auditResp.Items = nil
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/audit-logs?resourceId="+runReject.ID, nil, http.StatusOK, &auditResp)
	var sawReject, sawFailed bool
	for _, it := range auditResp.Items {
		switch it.Action {
		case "workflow.reject":
			sawReject = it.ActorName == opDisplayName && it.Detail["step"] == "gate_v2" && it.Detail["action"] == "reject" && it.Detail["reason"] == rejReason
		case "workflow.failed":
			sawFailed = it.ActorName == "系统调度" && it.Detail["state"] == "failed"
		}
	}
	if !sawReject || !sawFailed {
		t.Fatalf("reject audit details incomplete: reject=%v failed=%v items=%+v", sawReject, sawFailed, auditResp.Items)
	}
}
