package parameter_test

import (
	"bytes"
	"encoding/json"
	"hiops/internal/store"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/testkit"
)

func TestEnvironmentParameterFileImportExportPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(wire.ProjectSchema + preparation.CatalogSchema + wire.LogSchema + preparation.PreparationSchema + store.EnvTableRenamesDDL); err != nil {
		t.Fatal(err)
	}
	credKey := strings.Repeat("a5", 32)

	var objectReads atomic.Int32
	storeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/fixture/env.json" {
			http.Error(w, "invalid test request", http.StatusForbidden)
			return
		}
		objectReads.Add(1)
		_, _ = w.Write([]byte(`[{"appid":"app","key":"fromObject","value":"storage-value"}]`))
	}))
	defer storeSrv.Close()

	var opts wire.Options
	opts.CredentialKey = credKey
	opts.Storage.Endpoint = storeSrv.URL
	opts.Storage.DefaultBucket = "fixture"
	opts.Storage.AccessKey = "fixture-key"
	opts.Storage.SecretKey = "fixture-secret"

	newReq := func(method string, body []byte, contentType string) *http.Request {
		r := httptest.NewRequest(method, "/import", bytes.NewReader(body))
		r.Header.Set("ops-appid", "app")
		r.Header.Set("userid", "tester")
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		return r
	}

	ctx := t.Context()
	// 1. Direct JSON body import including encrypted value and cross-app rollback.
	n, err := parameter.ImportEnvironmentParameters(ctx, db, newReq(http.MethodPost, nil, ""), "app",
		[]byte(`[{"appid":"app","key":"fromBody","value":"东京","description":"region"},{"appid":"app","key":"secretKey","value":"密文往返","encrypt":true}]`), opts)
	if err != nil || n != 2 {
		t.Fatalf("import body: n=%d err=%v", n, err)
	}
	if _, err := parameter.ImportEnvironmentParameters(ctx, db, newReq(http.MethodPost, nil, ""), "app",
		[]byte(`[{"appid":"app","key":"rollbackKey","value":"tmp"},{"appid":"other","key":"forbidden","value":"no"}]`), opts); err == nil {
		t.Fatal("expected cross-app batch to fail")
	}
	var leaked int
	if err := db.QueryRow(`SELECT count(*) FROM delivery_parameter_versions WHERE key_name IN ('rollbackKey','forbidden')`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("cross-app batch left %d rows: %v", leaked, err)
	}

	// 2. Multipart file upload import (normalizing "All" -> "ALL").
	var formBuf bytes.Buffer
	mw := multipart.NewWriter(&formBuf)
	part, err := mw.CreateFormFile("file", "env.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte(`[{"appid":"All","key":"sharedKey","value":"shared-val"}]`)); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	uploadReq := newReq(http.MethodPost, formBuf.Bytes(), mw.FormDataContentType())
	n, err = parameter.ImportEnvironmentParametersUpload(ctx, db, uploadReq, "app", opts)
	if err != nil || n != 1 {
		t.Fatalf("import upload: n=%d err=%v", n, err)
	}

	// 3. Object storage import with bucket check.
	n, err = parameter.ImportEnvironmentParametersObject(ctx, db, newReq(http.MethodPost, nil, ""), "app", "fixture", "env.json", opts)
	if err != nil || n != 1 {
		t.Fatalf("import object: n=%d err=%v", n, err)
	}
	if _, err := parameter.ImportEnvironmentParametersObject(ctx, db, newReq(http.MethodPost, nil, ""), "app", "other-bucket", "env.json", opts); err == nil {
		t.Fatal("expected foreign bucket rejection")
	}
	if objectReads.Load() != 1 {
		t.Fatalf("object reads = %d, want 1", objectReads.Load())
	}

	// 4. Export reveals encrypted values and scopes to current app + ALL.
	exported, err := parameter.ExportEnvironmentParameters(ctx, db, "app", opts)
	if err != nil || len(exported) != 4 {
		t.Fatalf("export got %d items err=%v", len(exported), err)
	}
	raw, err := json.Marshal(exported)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"密文往返"`) || !strings.Contains(string(raw), `"shared-val"`) || !strings.Contains(string(raw), `"storage-value"`) {
		t.Fatalf("exported JSON missing expected values: %s", raw)
	}

	otherExport, err := parameter.ExportEnvironmentParameters(ctx, db, "other", opts)
	if err != nil || len(otherExport) != 1 || *otherExport[0].Key != "sharedKey" {
		t.Fatalf("foreign app export leaked private params: %+v err=%v", otherExport, err)
	}
}
