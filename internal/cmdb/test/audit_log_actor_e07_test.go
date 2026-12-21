package cmdb_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/cmdb"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

type e07LogEnvelope struct {
	Status   int              `json:"status"`
	Total    int              `json:"total"`
	Message  string           `json:"msg"`
	Data     []map[string]any `json:"data"`
	PageInfo struct {
		PageSize   int `json:"pageSize"`
		PageNumber int `json:"pageNumber"`
		TotalSize  int `json:"totalSize"`
	} `json:"pageInfo"`
}

func e07LegacyCall(t *testing.T, baseURL string, session, csrf *http.Cookie, method, path, body string, wantStatus int) []byte {
	t.Helper()
	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, baseURL+cmdb.Prefix+path, bodyReader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if session != nil {
		req.AddCookie(session)
	}
	if csrf != nil {
		req.AddCookie(csrf)
		req.Header.Set("X-CSRF-Token", csrf.Value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s%s got HTTP %d, want %d: %s", method, cmdb.Prefix, path, resp.StatusCode, wantStatus, string(raw))
	}
	return raw
}

func e07FetchLogPage(t *testing.T, baseURL string, session *http.Cookie, query string) (e07LogEnvelope, []byte) {
	t.Helper()
	path := "/log"
	if query != "" {
		path += "?" + query
	}
	raw := e07LegacyCall(t, baseURL, session, nil, http.MethodGet, path, "", http.StatusOK)
	var env e07LogEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode %s: %v (%s)", path, err, string(raw))
	}
	if env.Status != http.StatusOK {
		t.Fatalf("GET %s business status=%d msg=%q", path, env.Status, env.Message)
	}
	return env, raw
}

func e07SelectLegacyEnv(t *testing.T, h *sampleproduct.ClusterHarness, envID string) {
	t.Helper()
	hh := *h
	hh.T = t
	hh.API(http.MethodPost, "/api/v1/session/environment", map[string]string{
		"environmentId": envID,
	}, http.StatusOK, nil)
}

func e07CreateAccount(t *testing.T, h *sampleproduct.ClusterHarness, envID, username, displayName, level string) (string, string) {
	t.Helper()
	adminH := *h
	adminH.T = t
	var created struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	adminH.API(http.MethodPost, "/api/v1/accounts", map[string]string{
		"username": username,
		"name":     displayName,
	}, http.StatusCreated, &created)
	if envID != "" && level != "" {
		adminH.API(http.MethodPut, "/api/v1/system/environments/"+envID+"/members/"+created.Account.ID, map[string]string{
			"level": level,
		}, http.StatusOK, nil)
	}
	return created.Account.ID, created.TemporaryPassword
}

func e07ProvisionMember(t *testing.T, h *sampleproduct.ClusterHarness, envID, username, displayName, level string) (string, sampleproduct.ClusterHarness) {
	t.Helper()
	id, tempPass := e07CreateAccount(t, h, envID, username, displayName, level)
	member := *h
	member.T = t
	member.AdminCookie, member.CSRFCookie = nil, nil
	login := func(password string) {
		t.Helper()
		member.AdminCookie, member.CSRFCookie = nil, nil
		resp := member.DoRaw(http.MethodPost, "/api/v1/login", map[string]string{
			"username": username,
			"password": password,
		}, nil)
		defer resp.Body.Close()
		for _, c := range resp.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = c
			case httpx.CSRFCookieName:
				member.CSRFCookie = c
			}
		}
		if resp.StatusCode != http.StatusOK || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatalf("login %s failed: HTTP %d", username, resp.StatusCode)
		}
	}
	login(tempPass)
	permPass := "E07Pass!9" + store.UID()[:12]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{
		"current": tempPass,
		"new":     permPass,
	}, http.StatusOK, nil)
	login(permPass)
	return id, member
}

func e07SeedCMDBAuditRow(t *testing.T, db *sql.DB, projectID, id, actorType, actorID, actorName, resourceID string, detail map[string]any) {
	t.Helper()
	if detail == nil {
		detail = map[string]any{}
	}
	detail["id"] = id
	raw, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO audit_env_events(project_id, occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, detail, legacy_ref)
 VALUES($1, now(), $2, $3, $4, 'cmdb.fixture', 'cmdb.TestController', $5, 'success', $6::jsonb, 'cmdb_log:'||$7)`,
		projectID, actorType, actorID, actorName, resourceID, string(raw), id); err != nil {
		t.Fatalf("seed cmdb audit %s: %v", id, err)
	}
}

func e07AssertActorFields(t *testing.T, label string, row map[string]any, wantID, wantName, wantUser, wantDisplay string) {
	t.Helper()
	gotID, _ := row["actorId"].(string)
	gotName, _ := row["actorName"].(string)
	gotUser, _ := row["actorUsername"].(string)
	gotDisplay, _ := row["actorDisplayName"].(string)
	if gotID != wantID || gotName != wantName || gotUser != wantUser || gotDisplay != wantDisplay {
		t.Errorf("%s actor mismatch:\n  got  id=%q name=%q username=%q display=%q\n  want id=%q name=%q username=%q display=%q",
			label, gotID, gotName, gotUser, gotDisplay, wantID, wantName, wantUser, wantDisplay)
	}
}

// TestCMDBAuditLogActorResolutionE07Postgres verifies P5-24 E07 / P6-09 end-to-end
// against a fresh isolated PostgreSQL 16 instance:
//   - duplicate display names distinguished by login username and raw ID
//   - blank/whitespace name falls back to username
//   - disabled (departed) user still resolves name + username without leaking extra user columns
//   - hard-deleted user falls back to historical actor_name snapshot or raw ID, immune to username spoofing
//   - unknown subject, legacy migrated records, and system identities fall back cleanly
//   - cross-environment isolation, child environment resolution, and auth denial (401/403/404)
//   - paginated list and ?id= detail match identically, and /inventory/{object}/history shares exact semantics
//   - stored audit_env_events rows are never mutated by reads.
func TestCMDBAuditLogActorResolutionE07Postgres(t *testing.T) {
	h := sampleproduct.NewPreviousClusterHarness(t, 0)

	// Create synthetic users covering every E07 identity edge case.
	dup1ID, dup1H := e07ProvisionMember(t, h, "main", "e07_li_01", "李工", "operate")
	dup2ID, _ := e07CreateAccount(t, h, "main", "e07_li_02", "李工", "read")
	blankNameID, _ := e07CreateAccount(t, h, "main", "e07_noname", "临时名", "read")
	disabledID, _ := e07CreateAccount(t, h, "main", "e07_departed", "王离职", "read")
	_, foreignH := e07ProvisionMember(t, h, "", "e07_outsider", "无权成员", "")
	_, readOnlyH := e07ProvisionMember(t, h, "main", "e07_viewer", "只读审核员", "read")

	// Set blank/whitespace name, disabled status, and confidential profile fields that MUST NEVER leak.
	const (
		secretEmail = "e07-private-email@example.invalid"
		secretDept  = "e07-private-department-secret"
		secretDesc  = "e07-private-description-secret"
	)
	if _, err := h.DB.Exec(`UPDATE iam_users SET name='   ', email=$2, department=$3, description=$4 WHERE id=$1`,
		blankNameID, secretEmail, secretDept, secretDesc); err != nil {
		t.Fatalf("update blank-name user: %v", err)
	}
	if _, err := h.DB.Exec(`UPDATE iam_users SET account_status='disabled', email=$2, department=$3, description=$4 WHERE id=$1`,
		disabledID, secretEmail, secretDept, secretDesc); err != nil {
		t.Fatalf("disable departed user: %v", err)
	}
	if _, err := h.DB.Exec(`UPDATE iam_users SET email=$2, department=$3, description=$4 WHERE id=$1`,
		dup1ID, secretEmail, secretDept, secretDesc); err != nil {
		t.Fatalf("seed sensitive profile fields on dup1: %v", err)
	}

	// Hard-deleted user ID + an active user whose username collides with that deleted ID (spoofing guard!).
	const deletedNoSnapID = "e07-deleted-user-id-001"
	const deletedWithSnapID = "e07-deleted-user-id-002"
	_, _ = e07CreateAccount(t, h, "main", deletedNoSnapID, "不应被同名用户名劫持", "read")

	// Trigger a real CMDB write as dup1 (李工 / e07_li_01) in main environment so recordAssetAudit runs live.
	e07SelectLegacyEnv(t, &dup1H, "main")
	e07LegacyCall(t, h.HTTP.URL, dup1H.AdminCookie, dup1H.CSRFCookie, http.MethodPost, "/process",
		`{"name":"e07-live-proc","processRule":"e07-live-rule"}`, http.StatusOK)

	// Seed deterministic synthetic audit rows in main environment covering all E07 boundaries.
	const sharedObject = "asset-e07-shared-obj"
	e07SeedCMDBAuditRow(t, h.DB, "main", "e07-dup-2", "user", dup2ID, dup2ID, sharedObject, map[string]any{
		"opsAppid": "main", "userAppid": "main", "w3Account": dup2ID, "createdBy": dup2ID,
		"operation": "修改", "operationType": "PUT", "status": "success", "resultStatus": 200,
		"resourcePath": cmdb.Prefix + "/process", "createdDate": "2026-12-14 10:00:10",
		"timestamp": "1797242410000", "reason": "重名用户2操作", "revision": 2,
	})
	e07SeedCMDBAuditRow(t, h.DB, "main", "e07-blank-name", "user", blankNameID, blankNameID, sharedObject, map[string]any{
		"opsAppid": "main", "userAppid": "main", "w3Account": blankNameID, "createdBy": blankNameID,
		"operation": "修改", "operationType": "PUT", "status": "success", "resultStatus": 200,
		"resourcePath": cmdb.Prefix + "/model", "createdDate": "2026-12-14 10:00:09",
		"timestamp": "1797242409000", "reason": "空姓名回退登录名", "revision": 3,
	})
	e07SeedCMDBAuditRow(t, h.DB, "main", "e07-disabled", "user", disabledID, disabledID, sharedObject, map[string]any{
		"opsAppid": "main", "userAppid": "main", "w3Account": disabledID, "createdBy": disabledID,
		"operation": "删除", "operationType": "DELETE", "status": "success", "resultStatus": 200,
		"resourcePath": cmdb.Prefix + "/host", "createdDate": "2026-12-14 10:00:08",
		"timestamp": "1797242408000", "reason": "离职停用用户", "revision": 4,
	})
	e07SeedCMDBAuditRow(t, h.DB, "main", "e07-deleted-snap", "user", deletedWithSnapID, "赵前任", sharedObject, map[string]any{
		"opsAppid": "main", "userAppid": "main", "w3Account": deletedWithSnapID, "createdBy": deletedWithSnapID,
		"operation": "修改", "operationType": "PUT", "status": "success", "resultStatus": 200,
		"resourcePath": cmdb.Prefix + "/host", "createdDate": "2026-12-14 10:00:07",
		"timestamp": "1797242407000", "reason": "已删除用户带历史姓名快照", "revision": 5,
	})
	e07SeedCMDBAuditRow(t, h.DB, "main", "e07-deleted-nosnap", "user", deletedNoSnapID, deletedNoSnapID, sharedObject, map[string]any{
		"opsAppid": "main", "userAppid": "main", "w3Account": deletedNoSnapID, "createdBy": deletedNoSnapID,
		"operation": "创建", "operationType": "POST", "status": "success", "resultStatus": 200,
		"resourcePath": cmdb.Prefix + "/host", "createdDate": "2026-12-14 10:00:06",
		"timestamp": "1797242406000", "reason": "已删除用户无快照防同名用户名劫持", "revision": 6,
	})
	e07SeedCMDBAuditRow(t, h.DB, "main", "e07-system", "system", "system", "system", sharedObject, map[string]any{
		"opsAppid": "main", "userAppid": "main", "w3Account": "system", "createdBy": "system",
		"operation": "创建", "operationType": "POST", "status": "success", "resultStatus": 200,
		"resourcePath": cmdb.Prefix + "/init", "createdDate": "2026-12-14 10:00:05",
		"timestamp": "1797242405000", "reason": "系统内置初始化", "revision": 7,
	})
	e07SeedCMDBAuditRow(t, h.DB, "main", "e07-scheduler-legacy", "user", "scheduler", "scheduler", sharedObject, map[string]any{
		"opsAppid": "main", "userAppid": "main", "w3Account": "scheduler", "createdBy": "scheduler",
		"operation": "修改", "operationType": "PUT", "status": "success", "resultStatus": 200,
		"resourcePath": cmdb.Prefix + "/host", "createdDate": "2026-12-14 10:00:04",
		"timestamp": "1797242404000", "reason": "定时同步系统主体", "revision": 8,
	})
	e07SeedCMDBAuditRow(t, h.DB, "main", "e07-legacy-migrated", "user", "legacy", "legacy", sharedObject, map[string]any{
		"ops_appid": "main", "X_USER_APPID": "legacy-auth", "w3_account": "handoff_legacy_01", "created_by": "handoff_legacy_01",
		"operation": "修改", "status": "success", "business_desc": "历史迁移数据",
		"created_date": "2024-06-01 09:08:07", "data": "e07-legacy-private-data", "ip_address": "192.0.2.201",
		"reason": "历史迁移保留", "revision": 9,
	})
	e07SeedCMDBAuditRow(t, h.DB, "main", "e07-only-createdby", "user", dup1ID, "", sharedObject, map[string]any{
		"opsAppid": "main", "created_by": dup1ID,
		"operation": "修改", "status": "success", "createdDate": "2026-12-14 10:00:03",
		"timestamp": "1797242403000", "reason": "仅created_by无w3Account旧格式", "revision": 10,
	})
	e07SeedCMDBAuditRow(t, h.DB, "main", "e07-missing-actor", "user", "", "", sharedObject, map[string]any{
		"opsAppid": "main", "operation": "修改", "status": "success",
		"createdDate": "2026-12-14 10:00:02", "timestamp": "1797242402000", "reason": "缺失操作人", "revision": 11,
	})
	// Foreign app record in audit_env_events must NEVER appear in main queries.
	e07SeedCMDBAuditRow(t, h.DB, "other-env", "e07-foreign-app", "user", dup1ID, dup1ID, sharedObject, map[string]any{
		"opsAppid": "foreign-env-only", "w3Account": dup1ID, "createdBy": dup1ID,
		"operation": "修改", "status": "success", "message": "e07-foreign-secret-msg",
		"createdDate": "2026-12-14 10:00:11", "timestamp": "1797242411000",
	})

	// Snapshot audit_env_events before any reads to prove immutability.
	snapshotAudit := func() string {
		t.Helper()
		var out string
		if err := h.DB.QueryRow(`SELECT COALESCE(string_agg(id::text||'|'||project_id||'|'||actor_type||'|'||actor_id||'|'||actor_name||'|'||detail::text||'|'||signature, E'\n' ORDER BY id), '')
 FROM audit_env_events WHERE project_id IN ('main', 'other-env')`).Scan(&out); err != nil {
			t.Fatalf("snapshot audit_env_events: %v", err)
		}
		return out
	}
	beforeSnapshot := snapshotAudit()

	// 1. Read full list as authorized read-only viewer on main, verify all cases & zero extra-info leaks.
	e07SelectLegacyEnv(t, &readOnlyH, "main")
	fullPage, rawList := e07FetchLogPage(t, h.HTTP.URL, readOnlyH.AdminCookie, "pageNumber=1&pageSize=30")
	if fullPage.Total != 11 || len(fullPage.Data) != 11 {
		t.Fatalf("expected 11 main CMDB audit logs (1 live + 10 seeded), got total=%d len=%d", fullPage.Total, len(fullPage.Data))
	}
	for _, forbidden := range []string{secretEmail, secretDept, secretDesc, "e07-legacy-private-data", "192.0.2.201", "e07-foreign-secret-msg", "passwordHash", "accountStatus"} {
		if bytes.Contains(rawList, []byte(forbidden)) {
			t.Fatalf("CMDB audit log leaked forbidden/extra token %q", forbidden)
		}
	}

	byID := map[string]map[string]any{}
	var liveRow map[string]any
	for _, row := range fullPage.Data {
		id, _ := row["id"].(string)
		byID[id] = row
		if row["resourcePath"] == cmdb.Prefix+"/process" && row["operation"] == "创建" {
			liveRow = row
		}
		if row["data"] != "****" || row["ipAddress"] != "****" {
			t.Errorf("row %s lost masked fields: data=%v ipAddress=%v", id, row["data"], row["ipAddress"])
		}
		for _, extraKey := range []string{"email", "department", "accountStatus", "account_status", "isAdmin", "is_admin", "passwordHash", "password_hash", "lockedUntil"} {
			if _, exists := row[extraKey]; exists {
				t.Errorf("row %s exposed unexpected extra user key %q", id, extraKey)
			}
		}
	}
	if liveRow == nil {
		t.Fatal("missing live POST /process CMDB audit log row")
	}
	// Live row from dup1: raw w3Account/createdBy preserved + resolved 李工 / e07_li_01.
	if liveRow["w3Account"] != dup1ID || liveRow["createdBy"] != dup1ID {
		t.Errorf("live row raw IDs altered: w3Account=%v createdBy=%v want %q", liveRow["w3Account"], liveRow["createdBy"], dup1ID)
	}
	e07AssertActorFields(t, "live-dup1", liveRow, dup1ID, "李工", "e07_li_01", "李工")

	// Duplicate display name user 2: same name 李工, distinct username e07_li_02 & actorId.
	if byID["e07-dup-2"]["w3Account"] != dup2ID || byID["e07-dup-2"]["createdBy"] != dup2ID {
		t.Errorf("dup2 raw IDs altered: %+v", byID["e07-dup-2"])
	}
	e07AssertActorFields(t, "dup2", byID["e07-dup-2"], dup2ID, "李工", "e07_li_02", "李工")
	if liveRow["actorUsername"] == byID["e07-dup-2"]["actorUsername"] {
		t.Fatal("duplicate-name users must be distinguishable by actorUsername")
	}

	// Blank/whitespace name -> falls back to username.
	e07AssertActorFields(t, "blank-name", byID["e07-blank-name"], blankNameID, "", "e07_noname", "e07_noname")
	// Disabled/departed user still resolves name & username.
	e07AssertActorFields(t, "disabled-departed", byID["e07-disabled"], disabledID, "王离职", "e07_departed", "王离职")
	// Hard-deleted with historical actor_name snapshot.
	e07AssertActorFields(t, "deleted-with-snap", byID["e07-deleted-snap"], deletedWithSnapID, "赵前任", "", "赵前任")
	// Hard-deleted without snapshot: MUST NOT be hijacked by another user whose username equals deletedNoSnapID!
	e07AssertActorFields(t, "deleted-no-snap-spoof-guard", byID["e07-deleted-nosnap"], deletedNoSnapID, "", "", deletedNoSnapID)
	// System identities.
	e07AssertActorFields(t, "system", byID["e07-system"], "system", "", "", "系统")
	e07AssertActorFields(t, "scheduler-legacy", byID["e07-scheduler-legacy"], "scheduler", "", "", "系统")
	// Legacy migrated record (w3_account != audit_env_events.actor_id='legacy'): keeps original handoff_legacy_01, never leaks 'legacy'.
	if byID["e07-legacy-migrated"]["w3Account"] != "handoff_legacy_01" || byID["e07-legacy-migrated"]["createdBy"] != "handoff_legacy_01" {
		t.Errorf("legacy raw account altered: %+v", byID["e07-legacy-migrated"])
	}
	e07AssertActorFields(t, "legacy-migrated", byID["e07-legacy-migrated"], "handoff_legacy_01", "", "", "handoff_legacy_01")
	// Legacy row with only created_by (no w3Account) still resolves user.
	e07AssertActorFields(t, "only-createdby", byID["e07-only-createdby"], dup1ID, "李工", "e07_li_01", "李工")
	// Missing actor falls back cleanly to empty strings.
	e07AssertActorFields(t, "missing-actor", byID["e07-missing-actor"], "", "", "", "")

	// 2. Pagination vs single-item detail (?id=) MUST be 100% consistent across all pages.
	pagedSeen := map[string]map[string]any{}
	for pageNum := 1; pageNum <= 4; pageNum++ {
		pg, _ := e07FetchLogPage(t, h.HTTP.URL, readOnlyH.AdminCookie, fmt.Sprintf("pageNumber=%d&pageSize=3", pageNum))
		if pg.Total != 11 || pg.PageInfo.TotalSize != 11 {
			t.Fatalf("page %d total=%d/%d want 11", pageNum, pg.Total, pg.PageInfo.TotalSize)
		}
		for _, row := range pg.Data {
			id := row["id"].(string)
			if _, dup := pagedSeen[id]; dup {
				t.Fatalf("duplicate row %s across pages", id)
			}
			pagedSeen[id] = row
			// Compare paginated row with single-record detail query GET /log?id=<id>.
			detailPage, _ := e07FetchLogPage(t, h.HTTP.URL, readOnlyH.AdminCookie, "id="+url.QueryEscape(id))
			if detailPage.Total != 1 || len(detailPage.Data) != 1 {
				t.Fatalf("detail query id=%s got total=%d len=%d, want 1", id, detailPage.Total, len(detailPage.Data))
			}
			if !reflect.DeepEqual(row, detailPage.Data[0]) {
				t.Fatalf("list vs detail mismatch for id=%s:\n  list:   %#v\n  detail: %#v", id, row, detailPage.Data[0])
			}
		}
	}
	if len(pagedSeen) != 11 {
		t.Fatalf("paginated scan saw %d unique rows, want 11", len(pagedSeen))
	}

	// Existing w3Account filter still works by raw ID and returns resolved identity.
	filtered, _ := e07FetchLogPage(t, h.HTTP.URL, readOnlyH.AdminCookie, "w3Account="+url.QueryEscape(dup2ID))
	if filtered.Total != 1 || len(filtered.Data) != 1 || filtered.Data[0]["id"] != "e07-dup-2" {
		t.Fatalf("w3Account filter failed: %+v", filtered)
	}
	e07AssertActorFields(t, "filtered-dup2", filtered.Data[0], dup2ID, "李工", "e07_li_02", "李工")

	// 3. Asset object history detail path (/api/v1/environments/{env}/inventory/{object}/history)
	// MUST return identical actorId/actorName/actorUsername/actorDisplayName (and fixed actor field!).
	var history []cmdb.InventoryHistoryEntry
	readOnlyH.API(http.MethodGet, "/api/v1/environments/main/inventory/"+sharedObject+"/history", nil, http.StatusOK, &history)
	if len(history) != 10 {
		t.Fatalf("GET /inventory/%s/history got %d rows, want 10", sharedObject, len(history))
	}
	histByReason := map[string]cmdb.InventoryHistoryEntry{}
	for _, entry := range history {
		histByReason[entry.Reason] = entry
		if entry.Actor != entry.ActorDisplayName {
			t.Errorf("history entry %q actor=%q != actorDisplayName=%q", entry.Reason, entry.Actor, entry.ActorDisplayName)
		}
	}
	for _, tc := range []struct {
		reason, logID string
	}{
		{"重名用户2操作", "e07-dup-2"},
		{"空姓名回退登录名", "e07-blank-name"},
		{"离职停用用户", "e07-disabled"},
		{"已删除用户带历史姓名快照", "e07-deleted-snap"},
		{"已删除用户无快照防同名用户名劫持", "e07-deleted-nosnap"},
		{"系统内置初始化", "e07-system"},
		{"定时同步系统主体", "e07-scheduler-legacy"},
		{"历史迁移保留", "e07-legacy-migrated"},
		{"仅created_by无w3Account旧格式", "e07-only-createdby"},
		{"缺失操作人", "e07-missing-actor"},
	} {
		he, ok := histByReason[tc.reason]
		if !ok {
			t.Fatalf("missing history entry for reason %q", tc.reason)
		}
		lr := byID[tc.logID]
		if he.ActorID != lr["actorId"] || he.ActorName != lr["actorName"] ||
			he.ActorUsername != lr["actorUsername"] || he.ActorDisplayName != lr["actorDisplayName"] {
			t.Errorf("history vs /log mismatch for %s:\n  history: %+v\n  log:     id=%v name=%v user=%v display=%v",
				tc.logID, he, lr["actorId"], lr["actorName"], lr["actorUsername"], lr["actorDisplayName"])
		}
	}

	// 4. Child environment isolation & resolution from shared public.iam_users + auth denial checks.
	var childEnv environment.SystemEnvironmentView
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":  "E07子环境隔离验证",
		"class": "custom",
	}, http.StatusCreated, &childEnv)
	e07SelectLegacyEnv(t, h, childEnv.ID)
	e07LegacyCall(t, h.HTTP.URL, h.AdminCookie, h.CSRFCookie, http.MethodPost, "/process",
		`{"name":"e07-child-proc","processRule":"e07-child-rule"}`, http.StatusOK)
	childLogs, childRaw := e07FetchLogPage(t, h.HTTP.URL, h.AdminCookie, "")
	if childLogs.Total != 1 || len(childLogs.Data) != 1 {
		t.Fatalf("child env expected 1 log, got total=%d len=%d", childLogs.Total, len(childLogs.Data))
	}
	if bytes.Contains(childRaw, []byte("e07-dup-2")) || bytes.Contains(childRaw, []byte("e07-legacy-migrated")) {
		t.Fatal("child environment log leaked main environment records")
	}
	if childLogs.Data[0]["w3Account"] != "initial-admin" || childLogs.Data[0]["actorUsername"] != "admin" || childLogs.Data[0]["actorDisplayName"] == "" || childLogs.Data[0]["actorDisplayName"] == "initial-admin" {
		t.Fatalf("child env failed to resolve initial-admin from shared iam_users: %+v", childLogs.Data[0])
	}
	// Main env history MUST NOT be visible from child env.
	h.API(http.MethodGet, "/api/v1/environments/"+childEnv.ID+"/inventory/"+sharedObject+"/history", nil, http.StatusNotFound, nil)

	// Auth denial checks: unauthenticated -> 401; outsider without env grant -> 403 (/log) and 404 (/history); viewer DELETE -> 403.
	e07LegacyCall(t, h.HTTP.URL, nil, nil, http.MethodGet, "/log", "", http.StatusUnauthorized)
	e07LegacyCall(t, h.HTTP.URL, foreignH.AdminCookie, nil, http.MethodGet, "/log", "", http.StatusForbidden)
	e07LegacyCall(t, h.HTTP.URL, readOnlyH.AdminCookie, readOnlyH.CSRFCookie, http.MethodDelete, "/log?id=e07-dup-2", "", http.StatusForbidden)

	unauthH := *h
	unauthH.T = t
	unauthH.AdminCookie, unauthH.CSRFCookie = nil, nil
	unauthH.API(http.MethodGet, "/api/v1/environments/main/inventory/"+sharedObject+"/history", nil, http.StatusUnauthorized, nil)
	foreignH.API(http.MethodGet, "/api/v1/environments/main/inventory/"+sharedObject+"/history", nil, http.StatusNotFound, nil)
	// readOnlyH is NOT a member of childEnv -> denied on childEnv history.
	readOnlyH.API(http.MethodGet, "/api/v1/environments/"+childEnv.ID+"/inventory/"+sharedObject+"/history", nil, http.StatusNotFound, nil)

	// 5. Verify audit_env_events remained completely immutable after all reads.
	afterSnapshot := snapshotAudit()
	if beforeSnapshot != afterSnapshot {
		t.Fatal("audit_env_events rows were modified during read requests")
	}
}

// --- Test-only SQL query counter driver over real PostgreSQL 16 (proves NO N+1 iam_users lookups) ---

var (
	e07CounterDriverOnce sync.Once
	e07CounterMu         sync.RWMutex
	e07CounterByTag      = map[string]*atomic.Int64{}
	e07CounterSeq        atomic.Int64
)

func e07RegisterCounterDriver() {
	e07CounterDriverOnce.Do(func() {
		sql.Register("hiops_e07_counter_pg", e07CounterDriver{})
	})
}

type e07CounterDriver struct{}

func (e07CounterDriver) Open(name string) (driver.Conn, error) {
	tag, dsn, ok := strings.Cut(name, "|")
	if !ok {
		return nil, fmt.Errorf("missing counter tag")
	}
	e07CounterMu.RLock()
	counter := e07CounterByTag[tag]
	e07CounterMu.RUnlock()
	base, err := (&pq.Driver{}).Open(dsn)
	if err != nil {
		return nil, err
	}
	return &e07CounterConn{Conn: base, counter: counter}, nil
}

type e07CounterConn struct {
	driver.Conn
	counter *atomic.Int64
}

func (c *e07CounterConn) countIfUserLookup(query string) {
	if c.counter == nil {
		return
	}
	low := strings.ToLower(query)
	if strings.Contains(low, "from iam_users") || strings.Contains(low, "from users") {
		c.counter.Add(1)
	}
}

func (c *e07CounterConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if bt, ok := c.Conn.(driver.ConnBeginTx); ok {
		return bt.BeginTx(ctx, opts)
	}
	return nil, fmt.Errorf("test driver %T does not implement driver.ConnBeginTx", c.Conn)
}

func (c *e07CounterConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *e07CounterConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if ex, ok := c.Conn.(driver.ExecerContext); ok {
		return ex.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *e07CounterConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	c.countIfUserLookup(query)
	if pc, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return pc.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *e07CounterConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.countIfUserLookup(query)
	if qc, ok := c.Conn.(driver.QueryerContext); ok {
		return qc.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

// TestCMDBAuditLogBatchLookupNoNPlusOnePostgres proves that reading a page of 20 CMDB
// audit logs across 6 distinct users executes EXACTLY ONE batch query to iam_users
// (never per-row N+1), and an empty page executes ZERO queries to iam_users.
func TestCMDBAuditLogBatchLookupNoNPlusOnePostgres(t *testing.T) {
	e07RegisterCounterDriver()
	dsn := testkit.PostgresDSN(t)
	tag := fmt.Sprintf("e07-cnt-%d", e07CounterSeq.Add(1))
	counter := &atomic.Int64{}
	e07CounterMu.Lock()
	e07CounterByTag[tag] = counter
	e07CounterMu.Unlock()
	t.Cleanup(func() {
		e07CounterMu.Lock()
		delete(e07CounterByTag, tag)
		e07CounterMu.Unlock()
	})

	db, err := sql.Open("hiops_e07_counter_pg", tag+"|"+dsn)
	if err != nil {
		t.Fatalf("open counter pg: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	// Create minimal real PG16 schema: audit_env_events + iam_users.
	if _, err := db.Exec(`CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'frozen'; END $$;` + "\n" +
		audit.UnifiedAuditSchema + "\n" + audit.SignKeyIDSchema + `
CREATE TABLE IF NOT EXISTS iam_users(
 id text PRIMARY KEY,
 username text NOT NULL UNIQUE,
 name text NOT NULL,
 email text NOT NULL DEFAULT '',
 department text NOT NULL DEFAULT '',
 account_status text NOT NULL DEFAULT 'active'
);`); err != nil {
		t.Fatalf("init batch test schema: %v", err)
	}

	userIDs := make([]string, 6)
	for i := range userIDs {
		uid := fmt.Sprintf("e07-batch-u-%d", i+1)
		userIDs[i] = uid
		if _, err := db.Exec(`INSERT INTO iam_users(id, username, name, email, department) VALUES($1, $2, $3, $4, $5)`,
			uid, fmt.Sprintf("batch_user_%d", i+1), fmt.Sprintf("批量测试员%d", i+1),
			"batch-secret@example.invalid", "batch-secret-dept"); err != nil {
			t.Fatal(err)
		}
	}

	const targetObj = "batch-obj-1"
	for i := 0; i < 20; i++ {
		uid := userIDs[i%len(userIDs)]
		id := fmt.Sprintf("batch-row-%02d", i+1)
		e07SeedCMDBAuditRow(t, db, "main", id, "user", uid, uid, targetObj, map[string]any{
			"opsAppid": "main", "userAppid": "main", "w3Account": uid, "createdBy": uid,
			"operation": "修改", "status": "success",
			"createdDate": fmt.Sprintf("2026-12-14 10:00:%02d", i+1),
			"timestamp":   fmt.Sprintf("%d", time.Date(2026, 12, 14, 10, 0, i+1, 0, time.UTC).UnixMilli()),
			"reason":      fmt.Sprintf("批量第%d条", i+1), "revision": i + 1,
		})
	}

	mux := http.NewServeMux()
	cmdb.Register(mux, db, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("project", "main")
			r.Header.Set("appid", "main")
			r.Header.Set("ops-appid", "main")
			r.Header.Set("userid", "e07-batch-u-1")
			next.ServeHTTP(w, r)
		})
	}, cmdb.Options{DisableInstancePermissions: true})
	native := &cmdb.NativeService{
		DB: db,
		ProjectAuth: func(_ http.ResponseWriter, _ *http.Request, _ string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "e07-batch-u-1", Username: "batch_user_1", Name: "批量测试员1", Role: "viewer"}, true
		},
	}
	native.RegisterNativeRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// 1. 20-row page across 6 distinct users -> EXACTLY 1 iam_users query!
	counter.Store(0)
	page, raw := e07FetchLogPage(t, srv.URL, nil, "pageNumber=1&pageSize=20")
	logQueries := counter.Load()
	if page.Total != 20 || len(page.Data) != 20 {
		t.Fatalf("expected 20 rows, got total=%d len=%d", page.Total, len(page.Data))
	}
	if logQueries != 1 {
		t.Fatalf("GET /log (20 rows, 6 users) executed %d iam_users queries, want strictly 1 (no N+1)", logQueries)
	}
	if bytes.Contains(raw, []byte("batch-secret")) {
		t.Fatal("batch /log leaked extra user fields")
	}
	for _, row := range page.Data {
		name, _ := row["actorName"].(string)
		username, _ := row["actorUsername"].(string)
		if !strings.HasPrefix(name, "批量测试员") || !strings.HasPrefix(username, "batch_user_") {
			t.Fatalf("unexpected batch resolution on row %v: name=%q username=%q", row["id"], name, username)
		}
	}

	// 2. Empty page (pageNumber=2, pageSize=20) -> 0 iam_users queries!
	counter.Store(0)
	emptyPage, _ := e07FetchLogPage(t, srv.URL, nil, "pageNumber=2&pageSize=20")
	if len(emptyPage.Data) != 0 {
		t.Fatalf("expected 0 rows on page 2, got %d", len(emptyPage.Data))
	}
	if got := counter.Load(); got != 0 {
		t.Fatalf("empty GET /log page executed %d iam_users queries, want 0", got)
	}

	// 3. 20-row /inventory/{object}/history across 6 distinct users -> EXACTLY 1 iam_users query!
	counter.Store(0)
	resp, err := http.Get(srv.URL + "/api/v1/environments/main/inventory/" + targetObj + "/history")
	if err != nil {
		t.Fatal(err)
	}
	histRaw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	histQueries := counter.Load()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /inventory/%s/history HTTP %d: %s", targetObj, resp.StatusCode, string(histRaw))
	}
	if histQueries != 1 {
		t.Fatalf("GET /inventory/history (20 rows, 6 users) executed %d iam_users queries, want strictly 1 (no N+1)", histQueries)
	}
	var hist []cmdb.InventoryHistoryEntry
	if err := json.Unmarshal(histRaw, &hist); err != nil || len(hist) != 20 {
		t.Fatalf("decode history: err=%v len=%d", err, len(hist))
	}
	for _, entry := range hist {
		if !strings.HasPrefix(entry.ActorDisplayName, "批量测试员") || !strings.HasPrefix(entry.ActorUsername, "batch_user_") {
			t.Fatalf("unexpected history batch resolution: %+v", entry)
		}
	}
	t.Logf("[E07-BATCH] 20 rows / 6 users: /log iam_users_queries=%d, empty_page=%d, /inventory/history iam_users_queries=%d", logQueries, 0, histQueries)
}

// TestCMDBAuditLogLegacyFallbackConsistencyE07Postgres covers the 187-17-A legacy
// field fallback matrix (empty/whitespace camelCase keys must never shadow snake_case
// or fallback keys across list, detail ?id=, and /inventory/{object}/history, while
// preserving compatibility fields and non-CMDB history principal semantics).
func TestCMDBAuditLogLegacyFallbackConsistencyE07Postgres(t *testing.T) {
	h := sampleproduct.NewPreviousClusterHarness(t, 0)
	userA, _ := e07CreateAccount(t, h, "main", "e07_r2_a", "同姓操作员", "read")
	userB, _ := e07CreateAccount(t, h, "main", "e07_r2_b", "同姓操作员", "read")
	_, viewer := e07ProvisionMember(t, h, "main", "e07_r2_viewer", "只读审计员", "read")
	e07SelectLegacyEnv(t, &viewer, "main")

	const objID = "e07-r2-fallback-host"
	cases := []struct {
		id         string
		rowActorID string
		wantID     string
		wantUser   string
		detail     map[string]any
	}{
		{
			id:         "r2-space-w3",
			rowActorID: "  ",
			wantID:     userB,
			wantUser:   "e07_r2_b",
			detail:     map[string]any{"w3Account": "  ", "createdBy": userB},
		},
		{
			id:         "r2-empty-camel-snake-hit",
			rowActorID: userA,
			wantID:     userA,
			wantUser:   "e07_r2_a",
			detail:     map[string]any{"w3Account": "", "w3_account": userA, "createdBy": userB},
		},
		{
			id:         "r2-tab-snake-fallback-created",
			rowActorID: "\t",
			wantID:     userB,
			wantUser:   "e07_r2_b",
			detail:     map[string]any{"w3_account": "\t", "created_by": userB},
		},
		{
			id:         "r2-empty-created-camel-snake-hit",
			rowActorID: "",
			wantID:     userB,
			wantUser:   "e07_r2_b",
			detail:     map[string]any{"createdBy": "", "created_by": userB},
		},
		{
			id:         "r2-padded-snake",
			rowActorID: userA,
			wantID:     userA,
			wantUser:   "e07_r2_a",
			detail:     map[string]any{"w3_account": " " + userA + " ", "createdBy": userB},
		},
		{
			id:         "r2-control",
			rowActorID: userB,
			wantID:     userB,
			wantUser:   "e07_r2_b",
			detail:     map[string]any{"w3Account": userB, "createdBy": userA},
		},
	}

	for i, tc := range cases {
		doc := map[string]any{
			"opsAppid":     "main",
			"reason":       tc.id,
			"operation":    "修改",
			"createdDate":  fmt.Sprintf("2026-12-10 10:00:%02d", i+1),
			"resourcePath": objID,
		}
		for k, v := range tc.detail {
			doc[k] = v
		}
		e07SeedCMDBAuditRow(t, h.DB, "main", tc.id, "user", tc.rowActorID, "", objID, doc)
	}

	// Non-CMDB native inventory history row: row actor_id must remain authoritative.
	if _, err := h.DB.Exec(`INSERT INTO audit_env_events(project_id, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, detail, legacy_ref)
VALUES ('main', 'user', $1, '', 'inventory.update', 'inventory.asset', $2, 'success', jsonb_build_object('reason','r2-non-cmdb','createdBy',$3::text), '')`,
		userA, objID, userB); err != nil {
		t.Fatalf("seed non-cmdb history row: %v", err)
	}

	logPage, _ := e07FetchLogPage(t, h.HTTP.URL, viewer.AdminCookie, "pageNumber=1&pageSize=20")
	if logPage.Total != len(cases) {
		t.Fatalf("expected %d CMDB log rows, got %d", len(cases), logPage.Total)
	}
	listByID := map[string]map[string]any{}
	for _, row := range logPage.Data {
		listByID[row["id"].(string)] = row
	}

	var hist []cmdb.InventoryHistoryEntry
	viewer.API(http.MethodGet, "/api/v1/environments/main/inventory/"+objID+"/history", nil, http.StatusOK, &hist)
	histByReason := map[string]cmdb.InventoryHistoryEntry{}
	for _, entry := range hist {
		histByReason[entry.Reason] = entry
	}

	for _, tc := range cases {
		row := listByID[tc.id]
		if row == nil {
			t.Fatalf("missing log row %s", tc.id)
		}
		detailPage, _ := e07FetchLogPage(t, h.HTTP.URL, viewer.AdminCookie, "id="+tc.id)
		if detailPage.Total != 1 || len(detailPage.Data) != 1 {
			t.Fatalf("detail ?id=%s unexpected count: total=%d len=%d", tc.id, detailPage.Total, len(detailPage.Data))
		}
		det := detailPage.Data[0]
		hEntry, ok := histByReason[tc.id]
		if !ok {
			t.Fatalf("missing history entry %s", tc.id)
		}
		if row["actorId"] != tc.wantID || row["actorUsername"] != tc.wantUser || row["actorName"] != "同姓操作员" || row["actorDisplayName"] != "同姓操作员" {
			t.Fatalf("case %s list mismatch: got=(id=%v name=%v user=%v disp=%v) want=(%s,%s)", tc.id, row["actorId"], row["actorName"], row["actorUsername"], row["actorDisplayName"], tc.wantID, tc.wantUser)
		}
		if det["actorId"] != row["actorId"] || det["actorUsername"] != row["actorUsername"] || det["actorName"] != row["actorName"] || det["actorDisplayName"] != row["actorDisplayName"] {
			t.Fatalf("case %s detail!=list: det=%+v list=%+v", tc.id, det, row)
		}
		if hEntry.ActorID != tc.wantID || hEntry.ActorUsername != tc.wantUser || hEntry.ActorName != "同姓操作员" || hEntry.ActorDisplayName != "同姓操作员" || hEntry.Actor != hEntry.ActorDisplayName {
			t.Fatalf("case %s history mismatch: got=%+v want=(%s,%s)", tc.id, hEntry, tc.wantID, tc.wantUser)
		}
	}

	// Verify non-CMDB history row kept row actor_id (userA) instead of detail createdBy (userB).
	nonCMDB, ok := histByReason["r2-non-cmdb"]
	if !ok || nonCMDB.ActorID != userA || nonCMDB.ActorUsername != "e07_r2_a" {
		t.Fatalf("non-CMDB history row should preserve row actor_id %s, got %+v", userA, nonCMDB)
	}
}
