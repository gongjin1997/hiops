package app

import (
	"bytes"
	"encoding/json"
	"hiops/internal/httpx"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/wire"
	"hiops/internal/keyring"
	"hiops/internal/objectstore"
	"hiops/internal/ops"
)

func TestCertificateValidityWorkbookAndParameterSync(t *testing.T) {
	db := environmentTestDB(t)
	var book []byte
	repository := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/imports/certs.xlsx" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS sample:") {
			http.Error(w, "invalid", 400)
			return
		}
		w.Write(book)
	}))
	defer repository.Close()
	key := strings.Repeat("a1", 32)
	srv, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), Delivery: wire.Options{CredentialKey: key, Storage: objectstore.ObjectStore{Endpoint: repository.URL, DefaultBucket: "imports", AccessKey: "sample", SecretKey: "fixture-secret"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(srv) })
	h := historicalHandler(t, srv, nil)
	auth := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	call := func(m, path string, in any, status int) map[string]any {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, m, path, in, auth, status, &out)
		return out
	}
	ok := func(out map[string]any) any {
		t.Helper()
		if out["code"] != "200" {
			t.Fatal(out)
		}
		return out["data"]
	}
	const cert = parameter.CertPrefix
	record := map[string]any{"certName": "tls.ca", "certValue": "fixture-ca", "beginTime": "2020-01-01", "endTime": "2022-01-01", "description": "示例"}
	id := ok(call("POST", cert, record, 200)).(string)
	if call("POST", cert, record, 200)["code"] == "200" {
		t.Fatal("duplicate certificate")
	}
	record["id"] = id
	record["certValue"] = "fixture-rotated"
	ok(call("PUT", cert, record, 200))
	ok(call("POST", cert, map[string]any{"certName": "tls.next", "certValue": "fixture-future", "endTime": "2099-01-01"}, 200))
	if list := ok(call("GET", cert+"/expire", nil, 200)).([]any); len(list) != 1 || list[0].(map[string]any)["certValue"] != "fixture-rotated" {
		t.Fatal(list)
	}
	if list := ok(call("GET", cert+"?pageNum=1&pageSize=10&certName=tls.ca", nil, 200)).(map[string]any); list["total"] != float64(1) {
		t.Fatal(list)
	}
	diff := func() string {
		return ok(call("POST", cert+"/push/to/iac/check", []string{id}, 200)).(map[string]any)["tls.ca"].(string)
	}
	if diff() != "create" {
		t.Fatal("expected create")
	}
	ok(call("POST", cert+"/push/to/iac", []string{id}, 200))
	if diff() != "equal" {
		t.Fatal("expected equal")
	}
	record["certValue"] = "fixture-new"
	ok(call("PUT", cert, record, 200))
	if diff() != "update" {
		t.Fatal("expected update")
	}
	req := httptest.NewRequest("GET", cert+"/export/all", nil)
	req.AddCookie(auth)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	book = bytes.Clone(w.Body.Bytes())
	x, e := excelize.OpenReader(bytes.NewReader(book))
	if e != nil {
		t.Fatal(e)
	}
	rows, e := x.GetRows("deployCertParameter")
	x.Close()
	if e != nil || len(rows) != 3 || rows[0][0] != "证书名" {
		t.Fatal(rows, e)
	}
	ok(call("DELETE", cert+"?id="+id, nil, 200))
	ok(call("POST", cert+"/import/"+httpx.LegacyStoreType, map[string]string{"bucketName": "imports", "filePath": "certs.xlsx"}, 200))
	var payload bytes.Buffer
	form := multipart.NewWriter(&payload)
	file, e := form.CreateFormFile("file", "certs.xlsx")
	if e != nil {
		t.Fatal(e)
	}
	file.Write(book)
	form.Close()
	req = httptest.NewRequest("POST", cert+"/import/file", &payload)
	req.AddCookie(auth)
	req.Header.Set("Content-Type", form.FormDataContentType())
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var result map[string]any
	if json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatal("invalid import response")
	}
	ok(result)
	if list := ok(call("GET", cert+"?pageNum=1&pageSize=10", nil, 200)).(map[string]any)["list"].([]any); len(list) != 2 {
		t.Fatal("import multiplied records")
	}
	setTestPlatformAdmin(t, db, "initial-admin", false)
	setTestEnvRole(t, db, "main", "initial-admin", "viewer")
	if data := ok(call("GET", cert+"/expire", nil, 200)).([]any); data[0].(map[string]any)["certValue"] != "********" {
		t.Fatal("certificate contents exposed")
	}
	call("GET", cert+"/export/all", nil, 403)
	call("PUT", cert, record, 403)
}

func TestTextChecksAndOpaqueConfigValue(t *testing.T) {
	db := environmentTestDB(t)
	var key [32]byte
	for i := range key {
		key[i] = 0x21
	}
	s, e := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), Delivery: wire.Options{CredentialKey: strings.Repeat("21", 32)}})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	h := historicalHandler(t, s, nil)
	cookie := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	call := func(path string, body any) map[string]any {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, "POST", path, body, cookie, 200, &out)
		return out
	}
	cipher := call(ops.EncryptPath, map[string]string{"message": "fixture-value"})["data"].(string)
	clear, e := keyring.DecryptValue(cipher, key[:])
	if e != nil || clear != "fixture-value" {
		t.Fatal("config cipher", e)
	}
	if call(ops.EncryptPath, map[string]string{"message": cipher})["data"] != cipher {
		t.Fatal("double encrypted")
	}
	checked := call(ops.TextCheckPath, map[string]any{"content": []string{"😀forbidden_term!", "XHISY", "·HIS!"}})["data"].([]any)
	first := checked[0].(map[string]any)["fail"].([]any)[0].(map[string]any)
	last := checked[2].(map[string]any)["fail"].([]any)[0].(map[string]any)
	if first["start"] != float64(2) || first["end"] != float64(15) || len(checked[1].(map[string]any)["ok"].([]any)) != 0 || last["key"] != "HIS" || last["start"] != float64(1) {
		t.Fatal(checked)
	}
}
