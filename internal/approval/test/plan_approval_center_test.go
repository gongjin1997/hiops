package approval_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/approval"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

func doRawJSON(t *testing.T, client *http.Client, baseURL string, cookies []*http.Cookie, csrf, method, path string, body any) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, baseURL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" && method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func TestApprovalCenterPlanSummaryDigestAndImmutabilityP513Postgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	envID := h.EnvID

	// Build & import sample-erp 1.0.0 and generate a real Track-2 delivery plan.
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var v100 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v100)

	jdbcURL, pgUser, pgPass, _ := h.PGTargetSchema()
	h.API(http.MethodPut, "/api/v1/environments/"+envID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v100.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "production", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
		},
	}, http.StatusOK, nil)

	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+envID+"/delivery/projects", map[string]any{
		"name":             "受保护变更计划审批",
		"product":          sampleproduct.ProductCode,
		"scenario":         workflow.ScenarioDeploy,
		"targetVersionId":  v100.ID,
		"selectedServices": []string{"cfg-core"},
	}, http.StatusCreated, &proj)

	var plan workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+envID+"/delivery/projects/"+proj.ID+"/plan", map[string]any{}, http.StatusOK, &plan)
	if plan.PlanDigest == "" {
		t.Fatal("expected non-empty plan digest")
	}

	// Create a second env_admin user (approver) for Separation of Duties verification.
	approverPass := "ApproverPass!2026#99"
	h.API(http.MethodPost, "/api/v1/accounts", map[string]any{
		"username":           "plan-approver",
		"name":               "计划审批人",
		"email":              "plan-approver@example.com",
		"initialPassword":    approverPass,
		"mustChangePassword": false,
	}, http.StatusCreated, nil)
	var approverUserID string
	if err := h.DB.QueryRow(`SELECT id FROM iam_users WHERE username='plan-approver' LIMIT 1`).Scan(&approverUserID); err != nil || approverUserID == "" {
		t.Fatalf("lookup approver user: %v", err)
	}
	h.API(http.MethodPost, "/api/v1/system/bindings", map[string]any{
		"subjectType": "user",
		"subjectId":   approverUserID,
		"role":        "env_admin",
		"scopeType":   "environment",
		"scopeEnvId":  envID,
	}, http.StatusCreated, nil)

	// Log in approver with an independent cookie jar (does not disturb admin session).
	approverClient := &http.Client{}
	loginResp, loginBody := doRawJSON(t, approverClient, h.HTTP.URL, nil, "", http.MethodPost, "/api/v1/login", map[string]any{
		"username": "plan-approver",
		"password": approverPass,
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("approver login failed (%d): %s", loginResp.StatusCode, loginBody)
	}
	approverCookies := loginResp.Cookies()
	var approverCSRF string
	for _, c := range approverCookies {
		if strings.Contains(strings.ToLower(c.Name), "csrf") {
			approverCSRF = c.Value
		}
	}

	// Admin creates a Change Plan wrapping the delivery plan (with planKind/planRef/planDigest).
	var createdChange struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	chResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+envID+"/changes", map[string]any{
		"name":        "生产部署计划变更",
		"application": sampleproduct.ProductCode,
		"environment": "production",
		"rationale":   "计划摘要审批演练",
		"acceptance":  "所有服务检查通过并生成验收报告",
		"planKind":    "delivery_plan",
		"planRef":     proj.ID,
		"planDigest":  plan.PlanDigest,
	}, map[string]string{"Idempotency-Key": "p513-change-approval-01"})
	chRaw, _ := io.ReadAll(chResp.Body)
	_ = chResp.Body.Close()
	if chResp.StatusCode != http.StatusCreated {
		t.Fatalf("create change failed (%d): %s", chResp.StatusCode, chRaw)
	}
	if err := json.Unmarshal(chRaw, &createdChange); err != nil {
		t.Fatalf("decode change: %v (%s)", err, chRaw)
	}

	// 1. Admin lists ?scope=submitted -> sees own submitted plan approval with planDigest & enriched planSummary, canDecide=false.
	var submittedList struct {
		Items []approval.ApprovalItem `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+envID+"/approvals?scope=submitted", nil, http.StatusOK, &submittedList)
	foundSub := false
	for _, it := range submittedList.Items {
		if it.Type == approval.ApprovalTypeChange && it.ID == createdChange.ID {
			foundSub = true
			if it.PlanKind != "delivery_plan" || it.PlanRef != proj.ID || it.PlanDigest != plan.PlanDigest {
				t.Fatalf("missing plan metadata on approval list item: %+v", it)
			}
			if !strings.Contains(string(it.PlanSummary), "cfg-core") {
				t.Fatalf("expected enriched planSummary containing cfg-core, got: %s", string(it.PlanSummary))
			}
			if it.CanDecide {
				t.Fatalf("requester must not have canDecide=true (SoD)")
			}
		}
	}
	if !foundSub {
		t.Fatalf("change %s not found in ?scope=submitted", createdChange.ID)
	}

	// 2. SoD check: admin attempting to approve own plan via Approval Center MUST fail (403).
	selfDecide := h.DoRaw(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/approvals/change/%s/decision", envID, createdChange.ID), map[string]any{
		"action": "approve",
		"reason": "尝试自批",
	}, nil)
	_ = selfDecide.Body.Close()
	if selfDecide.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on self-approval via Approval Center, got %d", selfDecide.StatusCode)
	}

	// 3. Approver queries ?scope=mine & detail -> sees canDecide=true, planSummary, planDigest.
	rMine, bMine := doRawJSON(t, approverClient, h.HTTP.URL, approverCookies, approverCSRF, http.MethodGet, "/api/v1/environments/"+envID+"/approvals?scope=mine", nil)
	if rMine.StatusCode != http.StatusOK || !strings.Contains(string(bMine), createdChange.ID) {
		t.Fatalf("approver ?scope=mine missing pending plan (%d): %s", rMine.StatusCode, bMine)
	}
	rDet, bDet := doRawJSON(t, approverClient, h.HTTP.URL, approverCookies, approverCSRF, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/approvals/change/%s", envID, createdChange.ID), nil)
	if rDet.StatusCode != http.StatusOK {
		t.Fatalf("approval detail before approve failed (%d): %s", rDet.StatusCode, bDet)
	}
	var beforeItem approval.ApprovalItem
	_ = json.Unmarshal(bDet, &beforeItem)
	if beforeItem.PlanDigest != plan.PlanDigest || beforeItem.PlanImmutable || !beforeItem.CanDecide {
		t.Fatalf("unexpected approval detail before approve: %+v (raw=%s)", beforeItem, bDet)
	}

	// 4. Approver approves via Approval Center -> stamps approvedDigest & freezes delivery plan!
	rApp, bApp := doRawJSON(t, approverClient, h.HTTP.URL, approverCookies, approverCSRF, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/approvals/change/%s/decision", envID, createdChange.ID), map[string]any{
		"action": "approve",
		"reason": "已核对计划内容与摘要，同意放行",
	})
	if rApp.StatusCode != http.StatusOK {
		t.Fatalf("approver decision failed (%d): %s", rApp.StatusCode, bApp)
	}

	// Verify detail now reports approvedDigest == planDigest AND planImmutable == true!
	rDet2, bDet2 := doRawJSON(t, approverClient, h.HTTP.URL, approverCookies, approverCSRF, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/approvals/change/%s", envID, createdChange.ID), nil)
	if rDet2.StatusCode != http.StatusOK {
		t.Fatalf("detail after approve failed (%d): %s", rDet2.StatusCode, bDet2)
	}
	var approvedItem approval.ApprovalItem
	_ = json.Unmarshal(bDet2, &approvedItem)
	if approvedItem.ApprovedDigest != plan.PlanDigest || !approvedItem.PlanImmutable {
		t.Fatalf("expected approvedDigest=%s and planImmutable=true, got %+v", plan.PlanDigest, approvedItem)
	}

	// 5. Issue 38 immutability: modifying Change OR regenerating delivery plan after Approval Center approval MUST be rejected (409)!
	rPatch := h.DoRaw(http.MethodPatch, fmt.Sprintf("/api/v1/environments/%s/changes/%s", envID, createdChange.ID), map[string]any{
		"planDigest": "tampered-digest-after-approval",
	}, nil)
	_ = rPatch.Body.Close()
	if rPatch.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 modifying approved change, got %d", rPatch.StatusCode)
	}
	rReplan := h.DoRaw(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/plan", envID, proj.ID), map[string]any{}, nil)
	_ = rReplan.Body.Close()
	if rReplan.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 regenerating delivery plan frozen by Approval Center, got %d", rReplan.StatusCode)
	}
}
