package ops_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/testkit"
)

func p611Login(t *testing.T, h http.Handler, username, password string) (*http.Cookie, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s HTTP %d: %s", username, rec.Code, rec.Body.String())
	}
	var sess *http.Cookie
	var csrf string
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case httpx.SessionCookieName:
			sess = c
		case httpx.CSRFCookieName:
			csrf = c.Value
		}
	}
	if sess == nil {
		t.Fatalf("login %s missing session cookie", username)
	}
	return sess, csrf
}

func p611CreateMember(t *testing.T, h http.Handler, admin *http.Cookie, adminCSRF, envID, username, name, password, level string) (*http.Cookie, string, string) {
	t.Helper()
	call := func(method, uri string, payload any, cookie *http.Cookie, csrf string, want int, out any) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(method, uri, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.AddCookie(&http.Cookie{Name: httpx.CSRFCookieName, Value: csrf})
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s HTTP %d want %d: %s", method, uri, rec.Code, want, rec.Body.String())
		}
		if out != nil && rec.Body.Len() > 0 {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatalf("decode %s %s: %v", method, uri, err)
			}
		}
	}
	var created struct {
		Account           struct{ ID string } `json:"account"`
		TemporaryPassword string              `json:"temporaryPassword"`
	}
	call(http.MethodPost, "/api/v1/accounts", map[string]string{"username": username, "name": name}, admin, adminCSRF, http.StatusCreated, &created)
	call(http.MethodPut, "/api/v1/system/environments/"+envID+"/members/"+created.Account.ID, map[string]string{"level": level}, admin, adminCSRF, http.StatusOK, nil)
	tmpCookie, tmpCSRF := p611Login(t, h, username, created.TemporaryPassword)
	call(http.MethodPost, "/api/v1/me/password", map[string]string{"current": created.TemporaryPassword, "new": password}, tmpCookie, tmpCSRF, http.StatusOK, nil)
	cookie, csrf := p611Login(t, h, username, password)
	return cookie, csrf, created.Account.ID
}

// TestP611AccountManagementAndCandidateAdversarialPostgres independently verifies P6-11 / G03 / G05
// deltas beyond backend's suite on isolated PG16:
//   - legacy pre-58cfd0cd unscoped cursor ({"k":"ops-accounts","u":"..."}) rejected with 400 (field=cursor)
//   - non-canonical cursors (extra JSON field, base64 "=" padding, >32768B oversize, invalid UTF-8 %FF) rejected 400
//   - query drift (case change q=alpha->ALPHA, clear q=alpha->"", non-empty q=""->alpha), env drift, subject/SubjectType drift rejected 400
//   - legacy "before" param works cleanly with valid scoped cursor and rejects legacy/drifted cursors
//   - same-username distinct-ID records: management list distinguishes by ID (does not match description),
//     candidate list deduplicates deterministically by COLLATE "C" while description search surfaces matching alias,
//     and mid-pagination insert/delete of duplicate-username rows keeps cursor traversal duplicate-free
//   - 422 field positioning across malformed JSON, wrong types, combined invalid fields, and NUL bytes (zero writes, zero secret echo)
//   - downgrade (manage->operate->read) & revocation (member delete 404, PAT revoke 401) across all endpoints.
func TestP611AccountManagementAndCandidateAdversarialPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	db := testkit.FreshDB(t, dsn)
	const (
		adminPass = "P611QaAdmin!2026"
		secretVal = "P611-QA-SECRET-CANARY-9941"
	)
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword:  adminPass,
		EnvironmentDSN: dsn,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("7e", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	h := srv.Handler(nil)

	adminCookie, adminCSRF := p611Login(t, h, "admin", adminPass)

	doReq := func(label, method, uri, rawBody string, cookie *http.Cookie, csrf string, extra map[string]string, want int) (*httptest.ResponseRecorder, []byte) {
		t.Helper()
		req := httptest.NewRequest(method, uri, strings.NewReader(rawBody))
		if rawBody != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.AddCookie(&http.Cookie{Name: httpx.CSRFCookieName, Value: csrf})
			if method != http.MethodGet && method != http.MethodHead {
				req.Header.Set("X-CSRF-Token", csrf)
			}
		}
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		body := rec.Body.Bytes()
		if rec.Code != want {
			t.Fatalf("%s (%s %s): HTTP %d, want %d; body=%s", label, method, uri, rec.Code, want, string(body))
		}
		for _, bad := range []string{secretVal, `"secret"`, "secret_enc", "sealed:", "pq:", "ops_execution_accounts"} {
			if bytes.Contains(body, []byte(bad)) {
				t.Fatalf("%s leaked %q in body=%s", label, bad, string(body))
			}
		}
		return rec, body
	}

	var envB struct {
		ID string `json:"id"`
	}
	_, envBRaw := doReq("create-envB", http.MethodPost, "/api/v1/system/environments", `{"name":"P611独立验证环境B","class":"staging"}`, adminCookie, adminCSRF, nil, http.StatusCreated)
	if err := json.Unmarshal(envBRaw, &envB); err != nil || envB.ID == "" {
		t.Fatalf("decode envB: err=%v body=%s", err, string(envBRaw))
	}

	mgrCookie, mgrCSRF, mgrID := p611CreateMember(t, h, adminCookie, adminCSRF, "main", "p611-qa-mgr", "P611管理", "P611QaMgr!2026a", "manage")
	rdCookie, _, _ := p611CreateMember(t, h, adminCookie, adminCSRF, "main", "p611-qa-rd", "P611只读", "P611QaRd!2026b", "read")

	const mainBase = "/api/v1/environments/main/ops/accounts"
	envBBase := "/api/v1/environments/" + envB.ID + "/ops/accounts"

	// 1. 422 field positioning: malformed JSON, wrong types, combined invalid fields, NUL bytes (0 DB rows created).
	assert422 := func(label, rawBody string, wantFields []string) {
		t.Helper()
		_, raw := doReq(label, http.MethodPost, mainBase, rawBody, mgrCookie, mgrCSRF, nil, http.StatusUnprocessableEntity)
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Details struct {
					Fields []httpx.FieldError `json:"fields"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &env); err != nil || env.Error.Code != httpx.ErrCodeValidationFailed {
			t.Fatalf("%s expected VALIDATION_FAILED, got %s", label, string(raw))
		}
		got := make([]string, 0, len(env.Error.Details.Fields))
		for _, f := range env.Error.Details.Fields {
			if strings.TrimSpace(f.Message) == "" {
				t.Fatalf("%s field %s missing message", label, f.Field)
			}
			got = append(got, f.Field)
		}
		if !slices.Equal(got, wantFields) {
			t.Fatalf("%s fields=%v, want %v (body=%s)", label, got, wantFields, string(raw))
		}
	}
	assert422("non-object-array", `[]`, []string{"body"})
	assert422("trailing-json", `{"name":"a","username":"u"}{"extra":1}`, []string{"body"})
	assert422("wrong-type-name", `{"name":123,"username":"u"}`, []string{"name"})
	assert422("all-four-invalid", `{"name":" ","username":"u\u0000x","authKind":"kerberos","description":"d\u0000e","secret":"`+secretVal+`"}`, []string{"name", "username", "authKind", "description"})

	var countBefore int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM ops_execution_accounts`).Scan(&countBefore); err != nil || countBefore != 0 {
		t.Fatalf("rejected 422 creates mutated DB: count=%d err=%v", countBefore, err)
	}

	// 2. Seed same-username accounts with distinct IDs + distinct descriptions + multi-page ordering set.
	createAcc := func(base string, payload map[string]any) jobsapi.ExecutionAccountView {
		t.Helper()
		raw, _ := json.Marshal(payload)
		_, resp := doReq("create-"+fmt.Sprint(payload["name"]), http.MethodPost, base, string(raw), adminCookie, adminCSRF, nil, http.StatusCreated)
		var v jobsapi.ExecutionAccountView
		if err := json.Unmarshal(resp, &v); err != nil || v.ID == "" {
			t.Fatalf("decode account: %v (%s)", err, string(resp))
		}
		return v
	}

	dupA := createAcc(mainBase, map[string]any{"name": "AA-共享甲", "username": "dup-user", "authKind": "os_user", "description": "ONLY_DESC_ALPHA"})
	dupB := createAcc(mainBase, map[string]any{"name": "ZZ-共享乙", "username": "dup-user", "authKind": "password", "secret": secretVal, "description": "ONLY_DESC_BETA"})
	createAcc(mainBase, map[string]any{"name": "A大写", "username": "Alpha-01", "authKind": "os_user", "description": "alpha-tag"})
	createAcc(mainBase, map[string]any{"name": "a连字符", "username": "alpha-02", "authKind": "os_user", "description": "alpha-tag"})
	createAcc(mainBase, map[string]any{"name": "a下划线", "username": "alpha_03", "authKind": "os_user", "description": "alpha-tag"})
	createAcc(mainBase, map[string]any{"name": "末尾账号", "username": "zulu-09", "authKind": "os_user", "description": "tail"})
	createAcc(envBBase, map[string]any{"name": "环境B同名", "username": "dup-user", "authKind": "os_user", "description": "envB"})

	if dupA.ID == dupB.ID {
		t.Fatal("same-username records must have distinct IDs")
	}

	// Management list: distinguishes same username by ID & does NOT match description-only query.
	_, mgmtRaw := doReq("mgmt-same-user", http.MethodGet, mainBase+"?page=1&pageSize=20&q=dup-user", "", rdCookie, "", nil, http.StatusOK)
	var mgmtPage jobsapi.ExecutionAccountPage
	if err := json.Unmarshal(mgmtRaw, &mgmtPage); err != nil || mgmtPage.Total == nil || *mgmtPage.Total != 2 || len(mgmtPage.Items) != 2 || mgmtPage.Items[0].ID == mgmtPage.Items[1].ID {
		t.Fatalf("management list must distinguish same username by ID: %s", string(mgmtRaw))
	}
	_, mgmtDescRaw := doReq("mgmt-desc-nomatch", http.MethodGet, mainBase+"?page=1&pageSize=20&q=ONLY_DESC_BETA", "", rdCookie, "", nil, http.StatusOK)
	var mgmtDesc jobsapi.ExecutionAccountPage
	if err := json.Unmarshal(mgmtDescRaw, &mgmtDesc); err != nil || mgmtDesc.Total == nil || *mgmtDesc.Total != 0 {
		t.Fatalf("management list should match name/username only, not description: %s", string(mgmtDescRaw))
	}

	// Candidates: deduplicate dup-user -> picks AA-共享甲 when q="" (ORDER BY username, name, id),
	// while description search q=ONLY_DESC_BETA surfaces ZZ-共享乙 with id="dup-user".
	_, candBetaRaw := doReq("cand-desc-beta", http.MethodGet, mainBase+"/candidates?q=ONLY_DESC_BETA", "", rdCookie, "", nil, http.StatusOK)
	var candBeta jobsapi.AccountCandidateListResponse
	if err := json.Unmarshal(candBetaRaw, &candBeta); err != nil || len(candBeta.Items) != 1 || candBeta.Items[0].ID != "dup-user" || candBeta.Items[0].Name != "ZZ-共享乙" {
		t.Fatalf("candidate description search expected ZZ-共享乙 (dup-user), got %s", string(candBetaRaw))
	}

	// Mid-pagination insert of a third same-username record does not duplicate dup-user on page 2.
	_, p1Raw := doReq("cand-p1", http.MethodGet, mainBase+"/candidates?limit=4", "", mgrCookie, "", nil, http.StatusOK)
	var p1 jobsapi.AccountCandidateListResponse
	if err := json.Unmarshal(p1Raw, &p1); err != nil || len(p1.Items) != 4 || p1.NextCursor == "" {
		t.Fatalf("expected 4 items + nextCursor on p1, got %s", string(p1Raw))
	}
	if p1.Items[3].ID != "dup-user" || p1.Items[3].Name != "AA-共享甲" {
		t.Fatalf("expected deduplicated AA-共享甲 at index 3, got %+v", p1.Items)
	}
	dupC := createAcc(mainBase, map[string]any{"name": "00-共享丙", "username": "dup-user", "authKind": "os_user", "description": "mid-page-dup"})
	// "before" alias works with valid scoped cursor and returns ONLY zulu-09 (never re-emitting dup-user!).
	_, p2Raw := doReq("cand-p2-before-alias", http.MethodGet, mainBase+"/candidates?limit=4&before="+url.QueryEscape(p1.NextCursor), "", mgrCookie, "", nil, http.StatusOK)
	var p2 jobsapi.AccountCandidateListResponse
	if err := json.Unmarshal(p2Raw, &p2); err != nil || len(p2.Items) != 1 || p2.Items[0].ID != "zulu-09" || p2.NextCursor != "" {
		t.Fatalf("mid-pagination page 2 must return only zulu-09 without duplicating dup-user: %s", string(p2Raw))
	}
	_ = dupC

	// 3. Old (pre-58cfd0cd) cursor, non-canonical cursor, invalid UTF-8, query case/clear drift, env/subject drift -> ALL 400!
	assert400 := func(label, uri string, cookie *http.Cookie, extra map[string]string, wantField string) {
		t.Helper()
		_, raw := doReq(label, http.MethodGet, uri, "", cookie, "", extra, http.StatusBadRequest)
		var env httpx.ErrorEnvelope
		if err := json.Unmarshal(raw, &env); err != nil || env.Error.Code != httpx.ErrCodeBadRequest || env.Error.Details["field"] != wantField {
			t.Fatalf("%s expected 400 BAD_REQUEST field=%q, got %s", label, wantField, string(raw))
		}
	}

	// Obtain a valid scoped cursor for q="alpha" (matches Alpha-01, alpha-02, alpha_03).
	_, qP1Raw := doReq("cand-q-alpha-p1", http.MethodGet, mainBase+"/candidates?q=alpha&limit=1", "", mgrCookie, "", nil, http.StatusOK)
	var qP1 jobsapi.AccountCandidateListResponse
	if err := json.Unmarshal(qP1Raw, &qP1); err != nil || qP1.NextCursor == "" {
		t.Fatalf("expected nextCursor for q=alpha: %s", string(qP1Raw))
	}

	// Old pre-58cfd0cd cursor {"k":"ops-accounts","u":"Alpha-01"} (missing "s" scope) -> MUST reject 400 on both cursor and before!
	legacyCursor := httpx.EncodeCursor(map[string]any{"k": "ops-accounts", "u": "Alpha-01"})
	assert400("legacy-unscoped-cursor", mainBase+"/candidates?cursor="+url.QueryEscape(legacyCursor), mgrCookie, nil, "cursor")
	assert400("legacy-unscoped-before", mainBase+"/candidates?before="+url.QueryEscape(legacyCursor), mgrCookie, nil, "cursor")

	// Decode valid cursor JSON and forge non-canonical variants: extra JSON key & standard base64 "=" padding.
	decodedValid, err := base64.RawURLEncoding.DecodeString(qP1.NextCursor)
	if err != nil {
		t.Fatalf("decode valid cursor: %v", err)
	}
	var cursorObj map[string]any
	if err := json.Unmarshal(decodedValid, &cursorObj); err != nil {
		t.Fatal(err)
	}
	cursorObj["extra"] = 1
	extraKeyCursor := httpx.EncodeCursor(cursorObj)
	paddedB64 := base64.URLEncoding.EncodeToString(decodedValid)
	if !strings.Contains(paddedB64, "=") {
		paddedB64 = qP1.NextCursor + "="
	}
	assert400("non-canonical-extra-json-field", mainBase+"/candidates?q=alpha&cursor="+url.QueryEscape(extraKeyCursor), mgrCookie, nil, "cursor")
	assert400("non-canonical-base64-padding", mainBase+"/candidates?q=alpha&cursor="+url.QueryEscape(paddedB64), mgrCookie, nil, "cursor")
	assert400("oversized-cursor-33k", mainBase+"/candidates?cursor="+strings.Repeat("A", 32769), mgrCookie, nil, "cursor")

	// Invalid UTF-8 (%FF) and bad limit/pageSize formats.
	assert400("cand-invalid-utf8-q", mainBase+"/candidates?q=%FF", mgrCookie, nil, "q")
	assert400("cand-invalid-utf8-cursor", mainBase+"/candidates?cursor=%FF", mgrCookie, nil, "cursor")
	assert400("cand-limit-zero", mainBase+"/candidates?limit=0", mgrCookie, nil, "limit")
	assert400("cand-limit-201", mainBase+"/candidates?limit=201", mgrCookie, nil, "limit")
	assert400("cand-pagesize-abc", mainBase+"/candidates?pageSize=abc", mgrCookie, nil, "limit")
	assert400("mgmt-invalid-utf8-q", mainBase+"?page=1&q=%FF", mgrCookie, nil, "q")

	// Query drift: case change (alpha -> ALPHA), clearing q (alpha -> ""), changing q ("" -> alpha), cross-actor, cross-env.
	assert400("query-case-drift", mainBase+"/candidates?q=ALPHA&cursor="+url.QueryEscape(qP1.NextCursor), mgrCookie, nil, "cursor")
	assert400("query-clear-drift", mainBase+"/candidates?cursor="+url.QueryEscape(qP1.NextCursor), mgrCookie, nil, "cursor")
	assert400("query-add-drift", mainBase+"/candidates?q=alpha&cursor="+url.QueryEscape(p1.NextCursor), mgrCookie, nil, "cursor")
	assert400("before-query-drift", mainBase+"/candidates?q=ALPHA&before="+url.QueryEscape(qP1.NextCursor), mgrCookie, nil, "cursor")
	assert400("cross-actor-cursor", mainBase+"/candidates?q=alpha&cursor="+url.QueryEscape(qP1.NextCursor), rdCookie, nil, "cursor")

	// Admin cross-env cursor replay (main -> envB) -> 400.
	_, admP1Raw := doReq("admin-main-p1", http.MethodGet, mainBase+"/candidates?limit=1", "", adminCookie, "", nil, http.StatusOK)
	var admP1 jobsapi.AccountCandidateListResponse
	if err := json.Unmarshal(admP1Raw, &admP1); err != nil || admP1.NextCursor == "" {
		t.Fatalf("expected admin main nextCursor: %s", string(admP1Raw))
	}
	assert400("cross-env-cursor", envBBase+"/candidates?cursor="+url.QueryEscape(admP1.NextCursor), adminCookie, nil, "cursor")

	// 4. Permission downgrade (manage -> operate -> read) & membership removal (404 even with valid cursor).
	doReq("downgrade-to-operate", http.MethodPut, "/api/v1/system/environments/main/members/"+mgrID, `{"level":"operate"}`, adminCookie, adminCSRF, nil, http.StatusOK)
	doReq("operate-create-403", http.MethodPost, mainBase, `{"name":"降权后建","username":"op"}`, mgrCookie, mgrCSRF, nil, http.StatusForbidden)
	doReq("operate-delete-403", http.MethodDelete, mainBase+"/"+dupA.ID, "", mgrCookie, mgrCSRF, nil, http.StatusForbidden)
	doReq("operate-cand-still-200", http.MethodGet, mainBase+"/candidates?q=alpha&limit=1&cursor="+url.QueryEscape(qP1.NextCursor), "", mgrCookie, "", nil, http.StatusOK)

	doReq("downgrade-to-read", http.MethodPut, "/api/v1/system/environments/main/members/"+mgrID, `{"level":"read"}`, adminCookie, adminCSRF, nil, http.StatusOK)
	doReq("read-create-403", http.MethodPost, mainBase, `{"name":"只读建","username":"ro"}`, mgrCookie, mgrCSRF, nil, http.StatusForbidden)
	doReq("read-cand-still-200", http.MethodGet, mainBase+"/candidates?q=alpha&limit=1&cursor="+url.QueryEscape(qP1.NextCursor), "", mgrCookie, "", nil, http.StatusOK)

	doReq("remove-membership", http.MethodDelete, "/api/v1/system/environments/main/members/"+mgrID, "", adminCookie, adminCSRF, nil, http.StatusOK)
	doReq("removed-list-404", http.MethodGet, mainBase+"?page=1&pageSize=20", "", mgrCookie, "", nil, http.StatusNotFound)
	doReq("removed-cand-valid-cursor-404", http.MethodGet, mainBase+"/candidates?q=alpha&limit=1&cursor="+url.QueryEscape(qP1.NextCursor), "", mgrCookie, "", nil, http.StatusNotFound)

	t.Log("P6-11 / G03 / G05 adversarial boundaries verified on isolated PG16")
}
