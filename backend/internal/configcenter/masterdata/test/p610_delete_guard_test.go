package masterdata_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

func TestP610MasterDataDeleteGuardsCrossPageTreeHostRuleAndRevocationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	base := "/api/v1/environments/" + envID
	master := base + "/master-data"
	envDB := h.EnvDB()

	nodeExists := func(id string) bool {
		t.Helper()
		var ok bool
		if err := envDB.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM config_master_data WHERE id=$1)`, id).Scan(&ok); err != nil {
			t.Fatalf("check node existence: %v", err)
		}
		return ok
	}

	makeNode := func(typ, parent, name, code string) string {
		t.Helper()
		var saved struct {
			ID string `json:"id"`
		}
		h.API(http.MethodPost, master, map[string]any{
			"sourceType":  typ,
			"sourceName":  name,
			"parentId":    parent,
			"code":        code,
			"description": "p610-1221-desc-" + code,
		}, http.StatusCreated, &saved)
		if saved.ID == "" {
			t.Fatal("created master-data node missing id")
		}
		return saved.ID
	}

	assertDeleteConflict := func(label, id string, wantChild, wantHost, wantRule int) {
		t.Helper()
		res := h.DoRaw(http.MethodDelete, master+"/"+id, nil, nil)
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusConflict {
			t.Fatalf("%s delete status=%d, want 409", label, res.StatusCode)
		}
		if !nodeExists(id) {
			t.Fatalf("%s row was deleted despite 409", label)
		}
		var env httpx.ErrorEnvelope
		if err := json.Unmarshal(raw, &env); err != nil || env.Error.Code != httpx.ErrCodeConflict {
			t.Fatalf("%s unexpected error code=%q", label, env.Error.Code)
		}
		gotChild := int(env.Error.Details["childCount"].(float64))
		gotHost := int(env.Error.Details["hostCount"].(float64))
		gotRule := int(env.Error.Details["ruleCount"].(float64))
		gotRef := int(env.Error.Details["referenceCount"].(float64))
		if gotChild != wantChild || gotHost != wantHost || gotRule != wantRule || gotRef != wantHost+wantRule {
			t.Fatalf("%s details mismatch: child=%d(%d) host=%d(%d) rule=%d(%d) ref=%d",
				label, gotChild, wantChild, gotHost, wantHost, gotRule, wantRule, gotRef)
		}
	}

	// 1. Reproduce Home's exact reference-ownership scenario: enterprise -> region -> zone + region-rule.
	enterprise := makeNode("enterprise", "", "p610-1221-enterprise", "p610-1221-ent")
	region := makeNode("region", enterprise, "p610-1221-region", "p610-1221-reg")
	zone := makeNode("security_domain", region, "p610-1221-zone", "p610-1221-zone")
	unused := makeNode("region", enterprise, "p610-1221-unused", "p610-1221-unused")

	var rule struct {
		ID                 string `json:"id"`
		TargetRegion       string `json:"targetRegion"`
		TargetSecurityZone string `json:"targetSecurityZone"`
	}
	h.API(http.MethodPost, base+"/region-rules", map[string]any{
		"name":               "p610-1221-rule",
		"cidrs":              []string{"192.0.2.0/24"},
		"targetRegion":       region,
		"targetSecurityZone": zone,
	}, http.StatusCreated, &rule)
	if rule.TargetRegion != region || rule.TargetSecurityZone != zone {
		t.Fatal("region rule did not preserve resolved master-data refs")
	}

	// Unreferenced sibling deletes cleanly (200).
	h.API(http.MethodDelete, master+"/"+unused, nil, http.StatusOK, nil)
	if nodeExists(unused) {
		t.Fatal("unreferenced control node still present after 200 delete")
	}

	// Parent with child, rule-referenced leaf, and rule+child region MUST all return 409 and remain present.
	assertDeleteConflict("parent_with_child", enterprise, 1, 0, 0)
	assertDeleteConflict("referenced_leaf", zone, 0, 0, 1)
	assertDeleteConflict("referenced_region", region, 1, 0, 1)

	// 2. Host reference blocking (CMDB host pointing to region + security_domain).
	var host struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, base+"/hosts", map[string]any{
		"hostName":       "p610-1221-host-01",
		"address":        "192.0.2.10",
		"regionId":       region,
		"securityZoneId": zone,
	}, http.StatusCreated, &host)

	assertDeleteConflict("zone_rule_and_host", zone, 0, 1, 1)
	assertDeleteConflict("region_child_rule_host", region, 1, 1, 1)
	assertDeleteConflict("enterprise_child_and_host", enterprise, 1, 1, 0)

	// 3. Cross-page (>200) parent/child tree: seed 202 extra sibling regions so a new parent's child lands on page 2.
	page1Parent := makeNode("enterprise", "", "p610-1221-page1-parent", "p610-1221-p1-ent")
	mainAppID := h.EnvServer().LegacyAppID()
	for i := 1; i <= 202; i++ {
		id := fmt.Sprintf("p610-1221-filler-%03d", i)
		if _, err := envDB.ExecContext(t.Context(), `INSERT INTO config_master_data(id, payload) VALUES ($1, jsonb_build_object('id',$1::text,'sourceId',$1::text,'sourceType','region','sourceName',$2::text,'parentId',$3::text,'sourceParentId',$3::text,'code',$4::text,'appId',$5::text))`,
			id, fmt.Sprintf("p610-1221-区域-%03d", i), enterprise, fmt.Sprintf("p610-reg-%03d", i), mainAppID); err != nil {
			t.Fatalf("seed filler %d: %v", i, err)
		}
	}
	page2Child := makeNode("region", page1Parent, "p610-1221-page2-child", "p610-1221-p2-reg")

	// Verify GET /master-data page 1 & page 2 expose full-table childCount/hostCount/ruleCount/referenceCount.
	var p1, p2 masterDataPageEnvelope
	h.API(http.MethodGet, master+"?limit=200", nil, http.StatusOK, &p1)
	if len(p1.Items) != 200 || p1.NextCursor == "" || p1.Total < 206 {
		t.Fatalf("expected >200 master-data paging: len=%d total=%d hasNext=%t", len(p1.Items), p1.Total, p1.NextCursor != "")
	}
	h.API(http.MethodGet, master+"?limit=200&cursor="+url.QueryEscape(p1.NextCursor), nil, http.StatusOK, &p2)
	byID := map[string]map[string]any{}
	for _, it := range append(p1.Items, p2.Items...) {
		byID[fmt.Sprint(it["id"])] = it
	}
	if byID[page1Parent] == nil || int(byID[page1Parent]["childCount"].(float64)) != 1 {
		t.Fatalf("page 1 parent must report childCount=1 even when child is on page 2")
	}
	if byID[page2Child] == nil || byID[page2Child]["orphan"] != nil {
		t.Fatalf("page 2 child must not be marked orphan")
	}
	if int(byID[zone]["hostCount"].(float64)) != 1 || int(byID[zone]["ruleCount"].(float64)) != 1 || int(byID[zone]["referenceCount"].(float64)) != 2 {
		t.Fatalf("zone reference counts mismatch on GET /master-data")
	}
	assertDeleteConflict("cross_page_parent", page1Parent, 1, 0, 0)

	// Delete page-2 child -> page-1 parent becomes deletable (200).
	h.API(http.MethodDelete, master+"/"+page2Child, nil, http.StatusOK, nil)
	h.API(http.MethodDelete, master+"/"+page1Parent, nil, http.StatusOK, nil)
	if nodeExists(page1Parent) || nodeExists(page2Child) {
		t.Fatal("cross-page parent/child not deleted after child removal")
	}

	// 4. Copy flow (POST copying attributes with fresh code).
	copied := makeNode("security_domain", region, "p610-1221-zone-副本", "p610-1221-zone-copy")
	h.API(http.MethodDelete, master+"/"+copied, nil, http.StatusOK, nil)

	// 5. Foreign-owned and built-in cmdb_system delete guards.
	if _, err := envDB.ExecContext(t.Context(), `INSERT INTO config_master_data(id, payload) VALUES
		('p610-1221-foreign-md', '{"id":"p610-1221-foreign-md","sourceId":"p610-1221-foreign-md","sourceType":"enterprise","sourceName":"异环境企业","appId":"other-app"}'::jsonb),
		('p610-1221-builtin-md', '{"id":"p610-1221-builtin-md","sourceId":"p610-1221-builtin-md","sourceType":"enterprise","sourceName":"系统内置企业","appId":"cmdb_system"}'::jsonb)`); err != nil {
		t.Fatalf("seed foreign/builtin master-data: %v", err)
	}
	resForeign := h.DoRaw(http.MethodDelete, master+"/p610-1221-foreign-md", nil, nil)
	_ = resForeign.Body.Close()
	if resForeign.StatusCode != http.StatusNotFound || !nodeExists("p610-1221-foreign-md") {
		t.Fatalf("foreign master-data delete status=%d, want 404 zero-delete", resForeign.StatusCode)
	}
	resBuiltin := h.DoRaw(http.MethodDelete, master+"/p610-1221-builtin-md", nil, nil)
	_ = resBuiltin.Body.Close()
	if resBuiltin.StatusCode != http.StatusConflict || !nodeExists("p610-1221-builtin-md") {
		t.Fatalf("builtin master-data delete status=%d, want 409 zero-delete", resBuiltin.StatusCode)
	}

	// 6. Unlinking rule and host makes leaf deletable (200) and records delete audit.
	h.API(http.MethodDelete, base+"/region-rules/"+rule.ID, nil, http.StatusOK, nil)
	if _, err := envDB.ExecContext(t.Context(), `DELETE FROM cmdb_instances WHERE id=$1`, host.ID); err != nil {
		t.Fatalf("remove fixture host: %v", err)
	}
	h.API(http.MethodDelete, master+"/"+zone, nil, http.StatusOK, nil)
	if nodeExists(zone) {
		t.Fatal("zone still exists after unlinking rule and host")
	}

	// 7. Permission & revocation (失权): viewer 403, revoked operator blocked with zero delete.
	var created struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
		TemporaryPassword string `json:"temporaryPassword"`
	}
	h.API(http.MethodPost, "/api/v1/accounts", map[string]any{
		"username": "p610-md-oper",
		"name":     "基础数据实施",
	}, http.StatusCreated, &created)
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envID, created.Account.ID), map[string]any{
		"level": "read",
	}, http.StatusOK, nil)

	const operPass = "P610MdOper!2026aa"
	anon := *h
	anon.AdminCookie, anon.CSRFCookie = nil, nil
	tempRes := anon.DoRaw(http.MethodPost, "/api/v1/login", map[string]any{
		"username": "p610-md-oper",
		"password": created.TemporaryPassword,
	}, nil)
	var tempSession, tempCSRF *http.Cookie
	for _, c := range tempRes.Cookies() {
		if c.Name == httpx.SessionCookieName {
			tempSession = c
		}
		if c.Name == "hiops_csrf" {
			tempCSRF = c
		}
	}
	_ = tempRes.Body.Close()
	operH := *h
	operH.AdminCookie, operH.CSRFCookie = tempSession, tempCSRF
	operH.API(http.MethodPost, "/api/v1/me/password", map[string]any{
		"current": created.TemporaryPassword,
		"new":     operPass,
	}, http.StatusOK, nil)
	loginRes := anon.DoRaw(http.MethodPost, "/api/v1/login", map[string]any{
		"username": "p610-md-oper",
		"password": operPass,
	}, nil)
	for _, c := range loginRes.Cookies() {
		if c.Name == httpx.SessionCookieName {
			operH.AdminCookie = c
		}
		if c.Name == "hiops_csrf" {
			operH.CSRFCookie = c
		}
	}
	_ = loginRes.Body.Close()

	targetDel := makeNode("security_domain", region, "p610-1221-perm-target", "p610-1221-perm")
	// Read-only member -> 403 zero delete.
	resViewer := operH.DoRaw(http.MethodDelete, master+"/"+targetDel, nil, nil)
	_ = resViewer.Body.Close()
	if resViewer.StatusCode != http.StatusForbidden || !nodeExists(targetDel) {
		t.Fatalf("read-only delete status=%d, want 403 zero-delete", resViewer.StatusCode)
	}
	// Promote to operate -> then revoke membership -> must be blocked (403/404) with zero delete.
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envID, created.Account.ID), map[string]any{
		"level": "operate",
	}, http.StatusOK, nil)
	h.API(http.MethodDelete, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envID, created.Account.ID), nil, http.StatusOK, nil)
	resRevoked := operH.DoRaw(http.MethodDelete, master+"/"+targetDel, nil, nil)
	_ = resRevoked.Body.Close()
	if (resRevoked.StatusCode != http.StatusForbidden && resRevoked.StatusCode != http.StatusNotFound) || !nodeExists(targetDel) {
		t.Fatalf("revoked operator delete status=%d, want 403/404 zero-delete", resRevoked.StatusCode)
	}

	// Verify audit trail recorded master_data delete events.
	var delAuditCount int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='config.master_data.delete'`, envID).Scan(&delAuditCount); err != nil || delAuditCount < 3 {
		t.Fatalf("expected config.master_data.delete audit events >= 3, got %d err=%v", delAuditCount, err)
	}
}
