package release_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/configcenter"
	"hiops/internal/envapi"
	"hiops/internal/iam/perm"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/release"
	"hiops/internal/testkit"
)

func decodeG05Envelope(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) (string, map[string]string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("HTTP %d, want %d: %s", rec.Code, wantStatus, rec.Body.String())
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				Fields []httpx.FieldError `json:"fields"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error body %s: %v", rec.Body.String(), err)
	}
	got := map[string]string{}
	for _, f := range env.Error.Details.Fields {
		if f.Field == "" || strings.TrimSpace(f.Message) == "" {
			t.Fatalf("empty field error item: %+v", f)
		}
		got[f.Field] = f.Message
	}
	return env.Error.Code, got
}

func TestReleaseG05FieldErrorsContractOffline(t *testing.T) {
	mux := http.NewServeMux()
	svc := &release.Service{
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, minimum perm.Level) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-admin", Username: "admin"}, true
		},
	}
	svc.RegisterRoutes(mux)
	svc.RegisterCatalog(mux)
	configcenter.API{API: envapi.API{ProjectAuth: svc.ProjectAuth, OpenEnvDB: func(context.Context, string) (*sql.DB, error) { return nil, nil }}}.Register(mux)

	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		wantFields []string
	}{
		{
			name:       "createNodeBlankFieldsParallel",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/nodes",
			body:       `{"name":"","address":""}`,
			wantFields: []string{"name", "address"},
		},
		{
			name:       "createConfigMissingFieldsAndBadAppParallel",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/config-center/files",
			body:       `{"name":"","application":"-bad"}`,
			wantFields: []string{"name", "application", "content"},
		},
		{
			name:       "updateConfigInvalidVersionAndMissingContentParallel",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/config-center/files/cfg-1",
			body:       `{"expectedVersion":0}`,
			wantFields: []string{"expectedVersion", "content"},
		},
		{
			name:       "createReleaseAllInvalidFieldsParallel",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"packageFormat":"bad","maxConcurrentDownloads":-1,"maxConcurrentInstalls":-2,"name":"r\u0001","application":"-bad","artifactId":"","configVersionId":"c\u0001","nodeIds":[]}`,
			wantFields: []string{"packageFormat", "maxConcurrentDownloads", "maxConcurrentInstalls", "name", "application", "artifactId", "configVersionId", "nodeIds"},
		},
		{
			name:       "createReleaseInvalidPackageFormat",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"packageFormat":"bad","name":"r1","application":"demo","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"]}`,
			wantFields: []string{"packageFormat"},
		},
		{
			name:       "createReleaseNegativeConcurrency",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"],"maxConcurrentDownloads":-1,"maxConcurrentInstalls":-2}`,
			wantFields: []string{"maxConcurrentDownloads", "maxConcurrentInstalls"},
		},
		{
			name:       "createReleaseControlCharName",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r\u0001","application":"demo","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"]}`,
			wantFields: []string{"name"},
		},
		{
			name:       "createReleaseBadApplication",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"-bad","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"]}`,
			wantFields: []string{"application"},
		},
		{
			name:       "createReleaseMissingArtifact",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","artifactId":"","configVersionId":"c1","nodeIds":["n1"]}`,
			wantFields: []string{"artifactId"},
		},
		{
			name:       "createReleaseBadConfigVersion",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","artifactId":"a1","configVersionId":"c\u0001","nodeIds":["n1"]}`,
			wantFields: []string{"configVersionId"},
		},
		{
			name:       "createReleaseEmptyNodes",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","artifactId":"a1","configVersionId":"c1","nodeIds":[]}`,
			wantFields: []string{"nodeIds"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			code, got := decodeG05Envelope(t, rec, http.StatusUnprocessableEntity)
			if code != httpx.ErrCodeValidationFailed {
				t.Fatalf("code = %q, want %q", code, httpx.ErrCodeValidationFailed)
			}
			for _, wf := range tc.wantFields {
				if _, ok := got[wf]; !ok {
					t.Fatalf("missing field %q in details.fields=%v (body=%s)", wf, got, rec.Body.String())
				}
			}
		})
	}

	// Format/decode/unknown-field/query-param errors MUST stay HTTP 400.
	bad400Cases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"malformedJSONNode", http.MethodPost, "/api/v1/environments/main/nodes", `{bad`},
		{"unknownFieldNode", http.MethodPost, "/api/v1/environments/main/nodes", `{"name":"n1","address":"192.0.2.10","extra":1}`},
		{"wrongTypeConfigVersion", http.MethodPut, "/api/v1/environments/main/config-center/files/c1", `{"expectedVersion":"one","content":"a"}`},
		{"unknownFieldRelease", http.MethodPost, "/api/v1/environments/main/releases", `{"name":"r1","application":"demo","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"],"extra":1}`},
		{"badQueryNodes", http.MethodGet, "/api/v1/environments/main/nodes?application=-bad", ``},
		{"badQueryConfigs", http.MethodGet, "/api/v1/environments/main/config-center/files?application=-bad", ``},
		{"badQueryReleasesStatus", http.MethodGet, "/api/v1/environments/main/releases?status=bogus", ``},
	}
	for _, tc := range bad400Cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("HTTP %d, want 400: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestReleaseG05DatabaseFieldValidationPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "G05RelAdmin!2026"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword: adminPass,
		DSN:           dsn,
		Delivery:      delivwire.Options{CredentialKey: strings.Repeat("5c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Envs.Close()
	h := srv.Handler(nil)

	doReq := func(method, path string, body any, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	loginRec := doReq(http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin",
		"password": adminPass,
	}, nil)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var admin *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == httpx.SessionCookieName {
			admin = c
		}
	}
	if admin == nil {
		t.Fatal("missing admin cookie")
	}

	// 1. POST /config-center/files with an unknown application -> 422 application
	rec := doReq(http.MethodPost, "/api/v1/environments/main/config-center/files", map[string]any{
		"name":        "app.conf",
		"application": "missing-app",
		"content":     "k=v",
	}, admin)
	code, fields := decodeG05Envelope(t, rec, http.StatusUnprocessableEntity)
	if code != httpx.ErrCodeValidationFailed || fields["application"] == "" {
		t.Fatalf("POST /config-center/files unknown application: code=%q fields=%v", code, fields)
	}

	// 2. POST /releases with missing artifactId, configVersionId, and nodeIds -> 422 collecting ALL THREE!
	if _, err := db.ExecContext(ctx, `INSERT INTO node_agents(id,environment_id,name,address,token_hash,disabled_at)
 VALUES('g05-inactive','main','主机甲','192.0.2.1','fixture',now()),('g05-new','main','主机乙','192.0.2.2','',NULL)`); err != nil {
		t.Fatal(err)
	}
	rec = doReq(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"name":            "rel-missing-refs",
		"application":     "demo",
		"artifactId":      "missing-artifact",
		"configVersionId": "missing-cfg-ver",
		"nodeIds":         []string{"missing-node-1", "g05-inactive", "g05-new"},
	}, admin)
	code, fields = decodeG05Envelope(t, rec, http.StatusUnprocessableEntity)
	if code != httpx.ErrCodeValidationFailed || fields["artifactId"] == "" || fields["configVersionId"] == "" || fields["nodeIds"] == "" {
		t.Fatalf("POST /releases missing refs: code=%q fields=%v body=%s", code, fields, rec.Body.String())
	}

	for _, target := range []string{"missing-node-1（节点不存在）", "主机甲（已停用）", "主机乙（未接入）"} {
		if !strings.Contains(fields["nodeIds"], target) {
			t.Errorf("missing %s in %v", target, fields)
		}
	}
	// 3. POST /artifacts invalid name + invalid version + empty file -> 422 VALIDATION_FAILED collecting all three fields and writing 0 rows.
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("name", strings.Repeat("软", 60))
	_ = mw.WriteField("version", strings.Repeat("版", 30))
	fw, err := mw.CreateFormFile("file", "empty.bin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(nil)
	_ = mw.Close()
	artReq := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/artifacts", &mpBuf)
	artReq.Header.Set("Content-Type", mw.FormDataContentType())
	artReq.AddCookie(admin)
	artRec := httptest.NewRecorder()
	h.ServeHTTP(artRec, artReq)
	code, fields = decodeG05Envelope(t, artRec, http.StatusUnprocessableEntity)
	if code != httpx.ErrCodeValidationFailed || fields["name"] == "" || fields["version"] == "" || fields["file"] == "" {
		t.Fatalf("POST /artifacts invalid fields: code=%q fields=%v body=%s", code, fields, artRec.Body.String())
	}

	// Malformed multipart missing required fields stays 400 BAD_REQUEST.
	var badMP bytes.Buffer
	badMW := multipart.NewWriter(&badMP)
	_ = badMW.WriteField("name", "only-name")
	_ = badMW.Close()
	badArtReq := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/artifacts", &badMP)
	badArtReq.Header.Set("Content-Type", badMW.FormDataContentType())
	badArtReq.AddCookie(admin)
	badArtRec := httptest.NewRecorder()
	h.ServeHTTP(badArtRec, badArtReq)
	if badArtRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /artifacts incomplete multipart got %d, want 400: %s", badArtRec.Code, badArtRec.Body.String())
	}
}

func TestReleaseR11DecodeAndInvalidNodeIDsZeroWriteOffline(t *testing.T) {
	mux := http.NewServeMux()
	svc := &release.Service{
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, minimum perm.Level) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-admin", Username: "admin"}, true
		},
	}
	svc.RegisterRoutes(mux)

	for _, action := range []string{"retry", "rollback"} {
		path := "/api/v1/environments/main/releases/rel-1/" + action
		bad400 := []struct {
			name string
			body string
		}{
			{"malformedJSON", `{"nodeIds":["n1"`},
			{"unknownField", `{"node_ids":["n1"]}`},
			{"extraUnknownField", `{"nodeIds":["n1"],"extra":true}`},
			{"explicitCaseVariantEmpty", `{"NODEIDS":[]}`},
			{"explicitCaseVariantNull", `{"NODEIDS":null}`},
			{"noBody", ""}, {"whitespace", "  "}, {"repeatedNodeIDs", `{"nodeIds":["a"],"nodeIds":["b"]}`},
			{"nullConfirm", `{"confirmEnvironment":null}`},
			{"wrongNodeIdsType", `{"nodeIds":"n1"}`},
			{"wrongNodeIdsElemType", `{"nodeIds":[123]}`},
			{"wrongConfirmType", `{"confirmEnvironment":123}`},
			{"topLevelNull", `null`},
			{"topLevelArray", `["n1"]`},
			{"trailingJSON", `{}{}`},
			{"oversizedBody", `{"confirmEnvironment":"` + strings.Repeat("a", 300<<10) + `"}`},
		}
		for _, tc := range bad400 {
			t.Run(action+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("%s %s HTTP %d, want 400: %s", action, tc.name, rec.Code, rec.Body.String())
				}
			})
		}

		tooMany := make([]string, release.MaxReleaseNodes+1)
		for i := range tooMany {
			tooMany[i] = "node-" + strconv.Itoa(i)
		}
		tooManyBody, _ := json.Marshal(map[string]any{"nodeIds": tooMany})

		bad422 := []struct {
			name string
			body string
		}{
			{"explicitEmptyArray", `{"nodeIds":[]}`},
			{"explicitNull", `{"nodeIds":null}`},
			{"singleEmptyString", `{"nodeIds":[""]}`},
			{"onlyWhitespace", `{"nodeIds":["   ","\t"]}`},
			{"mixedValidAndBlank", `{"nodeIds":["n1","  "]}`},
			{"controlCharNodeID", `{"nodeIds":["n1","bad\u0001id"]}`},
			{"tooManyNodes", string(tooManyBody)},
		}
		for _, tc := range bad422 {
			t.Run(action+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				code, fields := decodeG05Envelope(t, rec, http.StatusUnprocessableEntity)
				if code != httpx.ErrCodeValidationFailed {
					t.Fatalf("code = %q, want %q", code, httpx.ErrCodeValidationFailed)
				}
				if _, ok := fields["nodeIds"]; !ok {
					t.Fatalf("missing nodeIds field error in %v (body=%s)", fields, rec.Body.String())
				}
			})
		}
	}
}
