package configcenter_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestP610ConfigFileNoChangeRestoreConflictAndRevocationPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	s, err := app.New(t.Context(), db, app.Options{Delivery: wire.Options{CredentialKey: testkit.FileKey}, AdminPassword: rand.Text() + "-Aa2", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	adminSession := rand.Text()
	if _, err = db.Exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,'initial-admin',now()+interval '1 hour')`, store.TokenDigest(adminSession)); err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	type obj = map[string]any
	callAs := func(sess, method, path string, body obj, want int) obj {
		t.Helper()
		var reader *bytes.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			reader = bytes.NewReader(raw)
		} else {
			reader = bytes.NewReader(nil)
		}
		r := httptest.NewRequest(method, "/api/v1/environments/main/"+path, reader)
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		if sess != "" {
			r.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: sess})
		}
		r.Header.Set("Idempotency-Key", store.UID())
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out obj
		if w.Code != want {
			t.Fatalf("%s %s status=%d, want %d", method, path, w.Code, want)
		}
		if len(w.Body.Bytes()) > 0 {
			_ = json.Unmarshal(w.Body.Bytes(), &out)
		}
		return out
	}

	upload := func(body string) string {
		return testkit.ConfigUpload(t, db, "main", "initial-admin", testkit.FileKey, body)
	}
	testkit.AddEnvironment(t, db, "east")
	if _, err = db.Exec(`INSERT INTO env_apps(environment_id,slug,name) VALUES ('east','p610-1221-app','Other'),('main','p610-1221-app','P610 App')`); err != nil {
		t.Fatal(err)
	}

	// 1. Initial save creates version 1.
	v1Content := "service.port=8080\nlog.level=info\n"
	created := callAs(adminSession, http.MethodPost, "config-center/files", obj{
		"name":        "p610-1221-app.yaml",
		"application": "p610-1221-app",
		"uploadId":    upload(v1Content),
	}, http.StatusCreated)
	cfgID := created["id"].(string)
	v1VersionID := created["versionId"].(string)
	if int(created["version"].(float64)) != 1 {
		t.Fatalf("initial version=%v, want 1", created["version"])
	}

	// 2. No-change save at matching expectedVersion=1 returns 200 with existing version=1 & versionId, zero duplicate revision/audit.
	noChange := callAs(adminSession, http.MethodPut, "config-center/files/"+cfgID, obj{
		"expectedVersion": 1,
		"uploadId":        upload(v1Content),
	}, http.StatusOK)
	if int(noChange["version"].(float64)) != 1 || noChange["versionId"].(string) != v1VersionID {
		t.Fatalf("no-change save bumped version: got v=%v id=%v want v=1 id=%s", noChange["version"], noChange["versionId"], v1VersionID)
	}
	versionsAfterNoChange := callAs(adminSession, http.MethodGet, "config-center/files/"+cfgID+"/versions", nil, http.StatusOK)["items"].([]any)
	if len(versionsAfterNoChange) != 1 {
		t.Fatalf("no-change save inserted duplicate revision: count=%d", len(versionsAfterNoChange))
	}
	var updateAudits int
	if err := db.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id='main' AND action='config.update' AND resource_id=$1`, cfgID).Scan(&updateAudits); err != nil || updateAudits != 0 {
		t.Fatalf("no-change save wrote spurious config.update audit: count=%d err=%v", updateAudits, err)
	}

	// 3. Real content change advances to version 2 and records audit.
	v2Content := "service.port=9090\nlog.level=debug\n"
	v2 := callAs(adminSession, http.MethodPut, "config-center/files/"+cfgID, obj{
		"expectedVersion": 1,
		"uploadId":        upload(v2Content),
	}, http.StatusOK)
	if int(v2["version"].(float64)) != 2 || v2["versionId"].(string) == v1VersionID {
		t.Fatalf("content change did not create version 2: got v=%v", v2["version"])
	}

	// 4. Stale expectedVersion=1 MUST return 409 even when submitting identical content as current V2 (zero write).
	callAs(adminSession, http.MethodPut, "config-center/files/"+cfgID, obj{
		"expectedVersion": 1,
		"uploadId":        upload(v2Content),
	}, http.StatusConflict)
	callAs(adminSession, http.MethodPut, "config-center/files/"+cfgID, obj{
		"expectedVersion": 1,
		"uploadId":        upload("stale-overwrite=true\n"),
	}, http.StatusConflict)
	if len(callAs(adminSession, http.MethodGet, "config-center/files/"+cfgID+"/versions", nil, http.StatusOK)["items"].([]any)) != 2 {
		t.Fatal("stale 409 mutated revisions")
	}

	// 5. Restore older V1 content at expectedVersion=2 advances to version 3 preserving history.
	v3 := callAs(adminSession, http.MethodPut, "config-center/files/"+cfgID, obj{
		"expectedVersion":  2,
		"restoreVersionId": v1VersionID,
	}, http.StatusOK)
	if int(v3["version"].(float64)) != 3 || v3["sha256"] != created["sha256"] || v3["versionId"] == v1VersionID {
		t.Fatalf("restore did not create version 3 with v1 content: got v=%v", v3["version"])
	}
	versions := callAs(adminSession, http.MethodGet, "config-center/files/"+cfgID+"/versions", nil, http.StatusOK)["items"].([]any)
	if len(versions) != 3 {
		t.Fatalf("expected 3 revisions after restore, got %d", len(versions))
	}
	// Repeating restore with same content at expectedVersion=3 is a no-op (stays V3).
	repeat := callAs(adminSession, http.MethodPut, "config-center/files/"+cfgID, obj{
		"expectedVersion":  3,
		"restoreVersionId": v1VersionID,
	}, http.StatusOK)
	if int(repeat["version"].(float64)) != 3 {
		t.Fatalf("repeat restore bumped version: got %v", repeat["version"])
	}

	// 修订从 1 开始，非法编号不得影响当前版本或历史。
	if _, err := db.Exec(`INSERT INTO config_file_revisions(environment_id,file_id,revision,version_id,artifact_id)
 SELECT 'main',$1,0,'invalid-revision',artifact_id FROM config_file_revisions WHERE file_id=$1 AND revision=1`, cfgID); err == nil {
		t.Fatal("accepted nonpositive revision")
	}
	if items := callAs(adminSession, http.MethodGet, "config-center/files/"+cfgID+"/versions", nil, http.StatusOK)["items"].([]any); len(items) != 3 {
		t.Fatalf("want three revisions, got %d", len(items))
	}

	t.Run("catalogMetadata", func(t *testing.T) {
		if _, err := db.Exec(`UPDATE env_apps SET archived=true WHERE environment_id='main' AND slug='p610-1221-app'`); err != nil {
			t.Fatal(err)
		}
		index := func(query string, ids ...string) {
			t.Helper()
			rows := callAs(adminSession, http.MethodGet, "config-center/files"+query, nil, http.StatusOK)["items"].([]any)
			if len(rows) != len(ids) {
				t.Fatalf("metadata %q: got %d, want %d", query, len(rows), len(ids))
			}
			for i, raw := range rows {
				item := raw.(obj)
				if item["applicationName"] != "P610 App" {
					t.Fatalf("lost archived application name: %v", item["applicationName"])
				}
				if _, ok := item["content"]; ok {
					t.Fatal("configuration list included file contents")
				}
				if item["id"] != cfgID || item["versionId"] != ids[i] || item["version"] != map[string]float64{v1VersionID: 1, v2["versionId"].(string): 2, v3["versionId"].(string): 3}[ids[i]] || item["application"] != "p610-1221-app" || item["name"] != "p610-1221-app.yaml" {
					t.Fatalf("incorrect revision %d: %v", i, item)
				}
			}
		}
		index("", v3["versionId"].(string))
		index("?revisions=all&application=p610-1221-app", v3["versionId"].(string), v2["versionId"].(string), v1VersionID)
		index("?revisions=all&application=other")
		index("?versionId="+v1VersionID, v1VersionID)
		index("?versionId="+v2["versionId"].(string)+"&application=p610-1221-app", v2["versionId"].(string))
		index("?versionId=" + v1VersionID + "&application=other")
		index("?versionId=missing")
		for _, q := range []string{"?versionId=", "?versionId=x&versionId=y", "?versionId=x&revisions=all", "?revisions=latest", "?revisions=all&revisions=all", "?application=a&application=b"} {
			callAs(adminSession, http.MethodGet, "config-center/files"+q, nil, http.StatusBadRequest)
		}
		at := "config-center/files/" + cfgID + "/versions"
		history := callAs(adminSession, http.MethodGet, at, nil, http.StatusOK)["items"].([]any)
		if len(history) != 3 {
			t.Fatal("missing metadata")
		}
		for index, row := range history {
			item := row.(obj)
			if _, exists := item["content"]; exists || item["version"] != float64(3-index) {
				t.Fatal("history returned contents or incorrect order")
			}
			want := v1Content
			if index == 1 {
				want = v2Content
			}
			version := item["versionId"].(string)
			req := httptest.NewRequest("GET", "/api/v1/environments/main/config-center/files/"+cfgID+"/content?versionId="+version, nil)
			req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: adminSession})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != 200 || rec.Body.String() != want || rec.Header().Get("Cache-Control") != "no-store" || item["sizeBytes"] != float64(len(want)) || item["sha256"] != store.SHA256Hex([]byte(want)) {
				t.Fatal("wrong content", rec.Code, index)
			}
		}
		var manifests int
		if err := db.QueryRow(`SELECT count(DISTINCT artifact_id) FROM config_file_revisions WHERE file_id=$1`, cfgID).Scan(&manifests); err != nil || manifests != 2 {
			t.Fatal("expected restore to reuse original immutable file", manifests, err)
		}
		callAs(adminSession, http.MethodPut, "config-center/files/"+cfgID, obj{"expectedVersion": 3, "restoreVersionId": "missing"}, 422)
		callAs(adminSession, http.MethodPut, "config-center/files/"+cfgID, obj{"expectedVersion": 3, "restoreVersionId": v1VersionID, "uploadId": "other"}, 422)
		callAs(adminSession, http.MethodPut, "config-center/files/"+cfgID, obj{"expectedVersion": 3, "uploadId": upload("bad\x00file")}, 422)
		callAs(adminSession, http.MethodPut, "config-center/files/"+cfgID, obj{"expectedVersion": 3, "uploadId": testkit.ConfigUpload(t, db, "main", "other", testkit.FileKey, "other")}, 409)
		callAs(adminSession, http.MethodPut, "config-center/files/"+cfgID, obj{"expectedVersion": 3, "uploadId": testkit.ConfigUpload(t, db, "east", "initial-admin", testkit.FileKey, "foreign")}, 409)
		for _, q := range []string{"?rev=0", "?rev=01", "?rev=1&rev=2", "?rev=2147483648", "?revisions=all", "?versionId=x"} {
			callAs(adminSession, http.MethodGet, at+q, nil, http.StatusBadRequest)
		}
		callAs(adminSession, http.MethodGet, "config-center/files/missing/versions", nil, http.StatusNotFound)
	})

	// 7. Permission & revocation (失权): viewer 403, revoked operator blocked with zero write.
	var viewerID, operID string
	if err := db.QueryRow(`INSERT INTO iam_users(id,username,name,password_hash,account_status) VALUES('u-cf-viewer','cf-viewer','只读','x','active') RETURNING id`).Scan(&viewerID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`INSERT INTO iam_users(id,username,name,password_hash,account_status) VALUES('u-cf-oper','cf-oper','实施','x','active') RETURNING id`).Scan(&operID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO iam_memberships(environment_id,user_id,level) VALUES('main',$1,'read'),('main',$2,'operate')`, viewerID, operID); err != nil {
		t.Fatal(err)
	}
	viewerSess, operSess := rand.Text(), rand.Text()
	if _, err := db.Exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,$2,now()+interval '1 hour'),($3,$4,now()+interval '1 hour')`,
		store.TokenDigest(viewerSess), viewerID, store.TokenDigest(operSess), operID); err != nil {
		t.Fatal(err)
	}
	callAs(viewerSess, http.MethodPut, "config-center/files/"+cfgID, obj{"expectedVersion": 3, "uploadId": "not-owner"}, http.StatusForbidden)
	// Revoke operator membership -> blocked with zero write.
	if _, err := db.Exec(`DELETE FROM iam_memberships WHERE environment_id='main' AND user_id=$1`, operID); err != nil {
		t.Fatal(err)
	}
	reqRev := httptest.NewRequest(http.MethodPut, "/api/v1/environments/main/config-center/files/"+cfgID, bytes.NewReader([]byte(`{"expectedVersion":3,"uploadId":"revoked"}`)))
	reqRev.Header.Set("Content-Type", "application/json")
	reqRev.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: operSess})
	recRev := httptest.NewRecorder()
	h.ServeHTTP(recRev, reqRev)
	if recRev.Code != http.StatusForbidden && recRev.Code != http.StatusNotFound {
		t.Fatalf("revoked operator update status=%d, want 403/404", recRev.Code)
	}
	var finalVer int
	if err := db.QueryRow(`SELECT current_version FROM config_files WHERE environment_id='main' AND id=$1`, cfgID).Scan(&finalVer); err != nil || finalVer != 3 {
		t.Fatalf("unauthorized writes mutated config version: got %d err=%v", finalVer, err)
	}
}
