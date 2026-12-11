package app

import (
	"bytes"
	"context"
	"encoding/json"
	"hiops/internal/httpx"

	"hiops/internal/approval"
	"hiops/internal/upgrade"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestLegacyRiskApprovalProtectsInstallationHistory(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	approverUser := grantProjectionUser(t, h, admin, "main", "risk-approver", "admin")
	approver := loginProjectionUser(t, h, approverUser.Username)
	secondSession := loginProjectionUser(t, h, "admin")
	if err = s.UpgradeService().RecordRunningInstallation(context.Background()); err != nil {
		t.Fatal(err)
	}
	var install string
	if err = db.QueryRow("SELECT id FROM upgrade_platform_installs").Scan(&install); err != nil {
		t.Fatal(err)
	}
	api := httpx.LegacyPrefix + "/api/v1/environments/main/operation-risk"
	request := func(method, p string, body any, cookies []*http.Cookie, headers map[string]string, status int) (*httptest.ResponseRecorder, httpx.PortalInput) {
		t.Helper()
		b, e := json.Marshal(body)
		if e != nil {
			t.Fatal(e)
		}
		r := httptest.NewRequest(method, p, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			r.AddCookie(c)
		}
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out httpx.PortalInput
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("%s %s: got %d want %d: %s", method, p, w.Code, status, w.Body.String())
		}
		return w, out
	}
	adminCookies := []*http.Cookie{admin}
	legacyBody := func(attributes httpx.PortalInput) httpx.PortalInput {
		return httpx.PortalInput{"data": httpx.PortalInput{"attributes": attributes}}
	}
	init := func(operation string) httpx.PortalInput {
		return legacyBody(httpx.PortalInput{"invokingMethod": operation, "objectList": []string{install}, "operator": "untrusted-operator"})
	}
	request("POST", approval.LegacyRiskAPI+"/initialization", init(approval.RiskClearInstallation), nil, nil, 401)
	_, response := request("POST", approval.LegacyRiskAPI+"/initialization", init(approval.RiskClearInstallation), adminCookies, nil, 200)
	if response["meta"].(map[string]any)["escape"] != true {
		t.Fatal(response)
	}
	request("POST", approval.LegacyRiskAPI+"/initialization", init("unknown"), adminCookies, nil, 422)
	request("PUT", api+"/policy/"+approval.RiskClearInstallation, httpx.PortalInput{"enabled": true}, adminCookies, nil, 200)
	clear := upgrade.InstallationAPI + "/clear/" + install
	request("DELETE", clear, nil, adminCookies, nil, 403)
	_, response = request("POST", api, approval.RiskOrderInput{Operation: approval.RiskClearInstallation, Resource: install, RuleID: 7, Reason: "change board approved"}, adminCookies, nil, 201)
	order := response["processNumber"].(string)
	w, response := request("POST", approval.LegacyRiskAPI+"/initialization", init(approval.RiskClearInstallation), adminCookies, nil, 200)
	if response["meta"].(map[string]any)["escape"] != false {
		t.Fatal(response)
	}
	if attrs := response["data"].(map[string]any)["attributes"].(map[string]any); attrs["registryVO"] == nil {
		t.Fatalf("missing local risk reminder: %v", attrs)
	}
	var code *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == httpx.LegacyRiskAPICodeCookie && c.Path == httpx.LegacyPrefix && c.MaxAge == 120 {
			code = c
		}
	}
	if code == nil {
		t.Fatal("original operation cookie missing")
	}
	cookies := []*http.Cookie{admin, code}
	check := func(resource string, rule int) httpx.PortalInput {
		return legacyBody(httpx.PortalInput{"processNumber": order, "resourcesObjects": []string{resource}, "rulesId": rule})
	}
	checkNumber := approval.LegacyRiskAPI + "/" + httpx.LegacyRiskCheckSegment
	_, rejected := request("POST", checkNumber, check(install, 7), cookies, nil, 403)
	if errs, ok := rejected["errors"].([]any); !ok || len(errs) == 0 || errs[0].(map[string]any)["detail"] == "" {
		t.Fatalf("missing risk error detail array: %v", rejected)
	}
	decision := approval.RiskDecision{Status: "approved", Reason: "change policy review"}
	request("POST", api+"/"+order+"/decision", decision, adminCookies, nil, 409)
	request("POST", api+"/"+order+"/decision", decision, []*http.Cookie{approver}, nil, 200)
	request("POST", checkNumber, check("other-resource", 7), cookies, nil, 403)
	request("POST", checkNumber, check(install, 8), cookies, nil, 403)
	w, response = request("POST", checkNumber, check(install, 7), cookies, nil, 200)
	token := w.Header().Get(httpx.LegacyRiskTokenHeader)
	if token == "" || response["data"] != "Success" || response["meta"].(map[string]any)["workOrderInfo"] == nil {
		t.Fatal(response)
	}
	request("POST", checkNumber, check(install, 7), cookies, nil, 409)
	proofs := map[string]string{httpx.LegacyRiskTokenHeader: token, "fourNum": order, "fourNumType": "7", "requstUrl": "/not-a-policy"}
	request("DELETE", clear, nil, []*http.Cookie{secondSession, code}, proofs, 403)
	request("DELETE", upgrade.InstallationAPI+"/clear/other-resource", nil, cookies, proofs, 403)
	_, response = request("DELETE", clear, nil, cookies, proofs, 200)
	if response["code"] != "200" {
		t.Fatal(response)
	}
	request("DELETE", clear, nil, cookies, proofs, 403)
	var hidden, used, tokenHashed bool
	err = db.QueryRow(`SELECT i.hidden,o.consumed_at IS NOT NULL,g.token_hash<>$1
 FROM upgrade_platform_installs i,approval_risk_orders o JOIN approval_risk_grants g ON g.order_id=o.id
 WHERE i.id=$2 AND o.id=$3`, token, install, order).Scan(&hidden, &used, &tokenHashed)
	if err != nil || !hidden || !used || !tokenHashed {
		t.Fatalf("install hidden=%v order consumed=%v grant hashed=%v err=%v", hidden, used, tokenHashed, err)
	}
}
