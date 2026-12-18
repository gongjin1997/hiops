package version_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

func TestVersionImportG05FieldErrorsZeroWriteAndNormalImportPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	pub, priv, err := sampleproduct.GenerateSigningKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _, err := sampleproduct.GenerateSigningKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	otherPubB64 := base64.StdEncoding.EncodeToString(otherPub)

	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{
		LargeArtifactBytes: 64 << 10,
		SigningKey:         priv,
	}); err != nil {
		t.Fatal(err)
	}

	validV2Path := "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json"
	validV1Path := "1.0.0/" + sampleproduct.ProductCode + "/package.json"
	platformImportPath := "/api/v1/system/product-versions/import"
	envImportV1Path := "/api/v1/environments/" + h.EnvID + "/product-versions/import-v1"

	assert422Fields := func(t *testing.T, label, path string, body any, wantFields ...string) {
		t.Helper()
		resp := h.DoRaw(http.MethodPost, path, body, nil)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("%s read body: %v", label, err)
		}
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("%s status=%d want 422 body=%s", label, resp.StatusCode, string(raw))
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
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("%s invalid error JSON: %v body=%s", label, err, string(raw))
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed {
			t.Fatalf("%s code=%q want %q body=%s", label, env.Error.Code, httpx.ErrCodeValidationFailed, string(raw))
		}
		got := map[string]string{}
		for _, f := range env.Error.Details.Fields {
			got[f.Field] = f.Message
		}
		if len(got) != len(wantFields) {
			t.Fatalf("%s fields=%+v want %v body=%s", label, env.Error.Details.Fields, wantFields, string(raw))
		}
		for _, wf := range wantFields {
			if strings.TrimSpace(got[wf]) == "" {
				t.Fatalf("%s missing field %q in %+v", label, wf, env.Error.Details.Fields)
			}
		}
	}

	sendRawWithAuth := func(t *testing.T, path, rawJSON string, authenticated bool) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+path, bytes.NewBufferString(rawJSON))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if authenticated {
			if h.AdminCookie != nil {
				req.AddCookie(h.AdminCookie)
			}
			if h.CSRFCookie != nil {
				req.AddCookie(h.CSRFCookie)
				req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
			}
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.ReadAll(resp.Body)
		return resp.StatusCode
	}

	countVersions := func(t *testing.T, scope string) int {
		t.Helper()
		var n int
		var err error
		if scope == "" {
			err = h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_product_versions`).Scan(&n)
		} else {
			err = h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_product_versions WHERE scope = $1`, scope).Scan(&n)
		}
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// 1. Platform import: empty & invalid manifestRelPath -> 422 details.fields[manifestRelPath].
	for _, tc := range []struct {
		name string
		path string
	}{
		{"empty", ""},
		{"spaces", "   "},
		{"root-slash", "/"},
		{"double-slash", "//etc/passwd"},
		{"parent-traversal", "../escape/manifest-v2.json"},
		{"nested-traversal", "1.0.0/../../etc/passwd"},
		{"backslash", `1.0.0\sample-erp\manifest-v2.json`},
		{"nul-byte", "1.0.0/a\x00b/manifest-v2.json"},
	} {
		assert422Fields(t, "platform-path-"+tc.name, platformImportPath, map[string]any{
			"manifestRelPath": tc.path,
		}, "manifestRelPath")
	}

	// 2. Platform import: invalid publicKeyBase64 (non-base64 & wrong key length) -> 422 details.fields[publicKeyBase64].
	for _, tc := range []struct {
		name string
		key  string
	}{
		{"bad-base64", "not-valid-base64!!!"},
		{"too-short", base64.StdEncoding.EncodeToString([]byte("short-key"))},
		{"too-long", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), 33))},
	} {
		assert422Fields(t, "platform-key-"+tc.name, platformImportPath, map[string]any{
			"manifestRelPath": validV2Path,
			"publicKeyBase64": tc.key,
		}, "publicKeyBase64")
	}

	// 3. Platform import: invalid manifestRelPath + invalid publicKeyBase64 together -> parallel details.fields.
	assert422Fields(t, "platform-both-invalid", platformImportPath, map[string]any{
		"manifestRelPath": "../escape/manifest-v2.json",
		"publicKeyBase64": base64.StdEncoding.EncodeToString([]byte("short")),
	}, "manifestRelPath", "publicKeyBase64")

	// 4. Platform import: signature verification failure with valid 32-byte wrong key remains non-field 422 gate.
	wrongKeyResp := h.DoRaw(http.MethodPost, platformImportPath, map[string]any{
		"manifestRelPath":  validV2Path,
		"publicKeyBase64":  otherPubB64,
		"requireSignature": true,
	}, nil)
	wrongKeyRaw, err := io.ReadAll(wrongKeyResp.Body)
	_ = wrongKeyResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if wrongKeyResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("wrong signing key status=%d want 422 body=%s", wrongKeyResp.StatusCode, string(wrongKeyRaw))
	}
	var wrongKeyEnv struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(wrongKeyRaw, &wrongKeyEnv); err != nil {
		t.Fatal(err)
	}
	if wrongKeyEnv.Error.Code != httpx.ErrCodeValidationFailed || wrongKeyEnv.Error.Details != nil {
		t.Fatalf("wrong signing key should stay non-field 422 gate, got %s", string(wrongKeyRaw))
	}

	// 5. Platform import: malformed JSON / unknown field -> 400; unauthenticated -> 401; non-admin -> 403 even on bad fields.
	if got := sendRawWithAuth(t, platformImportPath, `{"manifestRelPath":`, true); got != http.StatusBadRequest {
		t.Fatalf("platform malformed JSON status=%d want 400", got)
	}
	if got := sendRawWithAuth(t, platformImportPath, `{"manifestRelPath":"`+validV2Path+`","extraField":1}`, true); got != http.StatusBadRequest {
		t.Fatalf("platform unknown field status=%d want 400", got)
	}
	if got := sendRawWithAuth(t, platformImportPath, `{"manifestRelPath":"`+validV2Path+`"}`, false); got != http.StatusUnauthorized {
		t.Fatalf("platform unauthenticated status=%d want 401", got)
	}
	viewer, _ := n06Account(t, h, "g05-import-viewer", h.EnvID, "viewer")
	if resp := viewer.h.DoRaw(http.MethodPost, platformImportPath, map[string]any{
		"manifestRelPath": "../escape/manifest-v2.json",
		"publicKeyBase64": "not-base64!!!",
	}, nil); resp.StatusCode != http.StatusForbidden {
		_ = resp.Body.Close()
		t.Fatalf("platform non-admin status=%d want 403", resp.StatusCode)
	} else {
		_ = resp.Body.Close()
	}

	// 6. Env local v1 import: empty & invalid manifestRelPath -> 422 details.fields[manifestRelPath].
	for _, tc := range []struct {
		name string
		path string
	}{
		{"empty", ""},
		{"spaces", "  "},
		{"root-slash", "/"},
		{"double-slash", "//etc/passwd"},
		{"parent-traversal", "../escape/package.json"},
		{"backslash", `1.0.0\sample-erp\package.json`},
		{"nul-byte", "1.0.0/\x00package.json"},
	} {
		assert422Fields(t, "env-v1-path-"+tc.name, envImportV1Path, map[string]any{
			"manifestRelPath": tc.path,
		}, "manifestRelPath")
	}
	if got := sendRawWithAuth(t, envImportV1Path, `{"manifestRelPath":`, true); got != http.StatusBadRequest {
		t.Fatalf("env v1 malformed JSON status=%d want 400", got)
	}
	if got := sendRawWithAuth(t, envImportV1Path, `{"manifestRelPath":"`+validV1Path+`"}`, false); got != http.StatusUnauthorized {
		t.Fatalf("env v1 unauthenticated status=%d want 401", got)
	}
	if resp := viewer.h.DoRaw(http.MethodPost, envImportV1Path, map[string]any{
		"manifestRelPath": "../escape/package.json",
	}, nil); resp.StatusCode != http.StatusForbidden {
		_ = resp.Body.Close()
		t.Fatalf("env v1 viewer status=%d want 403", resp.StatusCode)
	} else {
		_ = resp.Body.Close()
	}

	// 7. Direct Go service calls also return typed httpx.FieldErrors (no string matching).
	svc := h.Server.ProductVersionService()
	_, directV2Err := svc.ImportManifestV2(ctx, version.ImportRequest{
		ManifestRelPath: "../bad/manifest-v2.json",
		PublicKeyBase64: "not-base64!!!",
	}, "u1", "admin", "user")
	v2FE, ok := httpx.AsFieldErrors(directV2Err)
	if !ok || len(v2FE.List()) != 2 {
		t.Fatalf("direct ImportManifestV2 want typed FieldErrors(2), got ok=%v err=%v", ok, directV2Err)
	}
	_, directV1Err := svc.ImportEnvLocalV1(ctx, h.EnvID, version.ImportV1Request{
		ManifestRelPath: "../bad/package.json",
	}, "u1", "admin", "user")
	v1FE, ok := httpx.AsFieldErrors(directV1Err)
	if !ok || len(v1FE.List()) != 1 || v1FE.List()[0].Field != "manifestRelPath" {
		t.Fatalf("direct ImportEnvLocalV1 want typed FieldErrors[manifestRelPath], got ok=%v err=%v", ok, directV1Err)
	}

	// 8. Verify ZERO database rows written after all invalid requests.
	if n := countVersions(t, ""); n != 0 {
		t.Fatalf("expected 0 delivery_product_versions rows after rejected imports, got %d", n)
	}

	// 9. Normal platform import with valid manifestRelPath + valid Ed25519 publicKeyBase64 -> 201 Created.
	var importedV2 version.ProductVersion
	h.API(http.MethodPost, platformImportPath, map[string]any{
		"manifestRelPath":  validV2Path,
		"publicKeyBase64":  pubB64,
		"requireSignature": true,
	}, http.StatusCreated, &importedV2)
	if importedV2.ID == "" || !importedV2.SignedVerified || importedV2.Scope != version.ScopePlatform {
		t.Fatalf("unexpected normal platform import result: %+v", importedV2)
	}
	if n := countVersions(t, version.ScopePlatform); n != 1 {
		t.Fatalf("expected 1 platform product version after normal import, got %d", n)
	}

	// 10. Normal env local v1 import with valid manifestRelPath -> 201 Created.
	var importedV1 version.ProductVersion
	h.API(http.MethodPost, envImportV1Path, map[string]any{
		"manifestRelPath": validV1Path,
		"product":         "g05-local-sample",
	}, http.StatusCreated, &importedV1)
	if importedV1.ID == "" || importedV1.Scope != version.ScopeEnvLocal {
		t.Fatalf("unexpected normal env local v1 import result: %+v", importedV1)
	}
	if n := countVersions(t, version.ScopeEnvLocal); n != 1 {
		t.Fatalf("expected 1 env_local product version after normal import, got %d", n)
	}
}
