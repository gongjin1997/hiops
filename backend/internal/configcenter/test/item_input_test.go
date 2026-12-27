package configcenter_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/configcenter"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

// Snapshot physical row versions only. A rejected write must not update an
// existing row even when its visible metadata would remain identical.
func itemWriteVersions(t *testing.T, db *sql.DB) string {
	t.Helper()
	var state string
	err := db.QueryRowContext(t.Context(), `SELECT jsonb_build_array(
 (SELECT jsonb_agg(ctid::text||':'||xmin::text ORDER BY ctid) FROM config_items),
 (SELECT jsonb_agg(ctid::text||':'||xmin::text ORDER BY ctid) FROM config_item_histories),
 (SELECT jsonb_agg(ctid::text||':'||xmin::text ORDER BY ctid) FROM audit_env_events WHERE action='config.item.save'))::text`).Scan(&state)
	if err != nil {
		t.Fatal("cannot verify item, revision and audit state")
	}
	return state
}

func itemResult(t *testing.T, h *sampleproduct.ClusterHarness, id string, in document, markers ...string) map[string]any {
	t.Helper()
	method, path, status := "POST", itemPath(h.EnvID), 201
	if id != "" {
		method, path, status = "PUT", path+"/"+id, 200
	}
	res := h.DoRaw(method, path, in, nil)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	var out map[string]any
	if err != nil || res.StatusCode != status || json.Unmarshal(data, &out) != nil {
		t.Fatalf("%s expected %d, got %d", method, status, res.StatusCode)
	}
	for _, marker := range markers {
		if marker != "" && bytes.Contains(data, []byte(marker)) {
			t.Fatal("sensitive input in response")
		}
	}
	if len(out) != 14 || out["id"] == "" || out["id"] != out["paramsId"] || out["labelId"] != out["confId"] || out["appId"] != h.EnvServer().LegacyAppID() || id != "" && out["id"] != id {
		t.Fatal("wrong identity or response shape")
	}
	for _, key := range []string{"id", "paramsId", "labelId", "confId", "key", "name", "type", "appId", "updatedBy", "updatedAt", "value", "description"} {
		if _, ok := out[key].(string); !ok {
			t.Fatalf("wrong response type %s", key)
		}
	}
	if _, err := time.Parse(time.RFC3339, out["updatedAt"].(string)); err != nil {
		t.Fatal("timestamp")
	}
	sensitive, valid := out["sensitive"].(bool)
	if _, ok := out["hasValue"].(bool); !ok || !valid || sensitive && out["value"] != "" {
		t.Fatal("invalid redaction or state")
	}
	return out
}

func TestItemWriteRejectionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := itemPath(h.EnvID)
	secret := rand.Text()
	id := itemWrite(t, h, "", document{"key": "SAMPLE", "sensitive": true, "secretValue": secret}, true)
	db := h.EnvDB()
	initial := itemWriteVersions(t, db)
	for _, method := range []string{"POST", "PUT"} {
		url := path
		if method == "PUT" {
			url += "/" + id
		}
		reject := func(in any, status int, want ...string) {
			t.Helper()
			res := h.DoRaw(method, url, in, nil)
			defer res.Body.Close()
			data, err := io.ReadAll(res.Body)
			var response struct {
				Error struct {
					Code, Message string
					Details       struct{ Fields []httpx.FieldError }
				}
			}
			if err != nil || res.StatusCode != status || json.Unmarshal(data, &response) != nil || bytes.Contains(data, []byte(secret)) || bytes.Contains(data, []byte("private-marker")) {
				t.Fatalf("%s invalid or unsafe rejection %d, want %d", method, res.StatusCode, status)
			}
			if status == 422 {
				if response.Error.Code != httpx.ErrCodeValidationFailed || response.Error.Message == "" {
					t.Fatal("validation envelope")
				}
				var fields []string
				for _, f := range response.Error.Details.Fields {
					if strings.TrimSpace(f.Message) == "" {
						t.Fatal("empty field message")
					}
					fields = append(fields, f.Field)
				}
				slices.Sort(fields)
				slices.Sort(want)
				if !slices.Equal(fields, want) {
					t.Fatalf("fields %v, want %v", fields, want)
				}
			} else if response.Error.Code != "BAD_REQUEST" {
				t.Fatal("decode error code")
			}
			if itemWriteVersions(t, db) != initial {
				t.Fatal("rejected request changed item, history or audit")
			}
		}
		reject(nil, 400)
		for _, raw := range []string{`{"key":`, `{"key":"DEMO"} {}`} {
			req, err := http.NewRequestWithContext(t.Context(), method, h.HTTP.URL+url, strings.NewReader(raw))
			if err != nil {
				t.Fatal("building malformed request")
			}
			req.AddCookie(h.AdminCookie)
			req.AddCookie(h.CSRFCookie)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
			res, err := h.HTTP.Client().Do(req)
			if err != nil {
				t.Fatal("malformed request")
			}
			res.Body.Close()
			if res.StatusCode != 400 || itemWriteVersions(t, db) != initial {
				t.Fatal("malformed JSON changed state or status")
			}
		}
		reject(document{"key": strings.Repeat("x", 64<<10)}, 400)
		for _, key := range []string{"labelId", "key", "name", "type", "description", "value", "secretValue", "sensitive"} {
			in := document{"key": "DEMO"}
			in[key] = []string{"private-marker"}
			reject(in, 400)
			if key == "sensitive" {
				in[key] = "false"
			} else {
				in[key] = false
			}
			reject(in, 400)
		}
		for _, key := range []string{"id", "appId", "updatedBy", "secretEncB64", "hasValue"} {
			reject(document{"key": "DEMO", key: "private-marker"}, 400)
		}
		reject(document{}, 422, "key")
		reject(document{"key": nil}, 422, "key")
		reject(document{"key": "　", "name": "  ", "labelId": strings.Repeat("界", 129), "type": "private-marker", "description": "desc\x00", "value": secret + "\x00", "secretValue": secret + "\x00"}, 422, "key", "name", "labelId", "type", "description", "value", "secretValue")
		reject(document{"key": strings.Repeat("界", 257), "name": strings.Repeat("名", 257)}, 422, "key", "name")
		reject(document{"key": "bad\tkey", "name": "bad\nname", "type": "str\ring", "labelId": "bad\x7f"}, 422, "key", "name", "type", "labelId")
		reject(document{"key": "DEMO", "type": "", "value": secret}, 422, "type")
		reject(document{"key": "DEMO", "type": "pwd", "sensitive": false, "value": secret}, 422, "type")
		reject(document{"key": "DEMO", "type": "json", "sensitive": true, "secretValue": secret}, 422, "type")
		if method == "PUT" {
			reject(document{"key": "DEMO", "type": "string", "sensitive": nil}, 422, "type")
		} else {
			reject(document{"key": "DEMO", "type": "pwd", "sensitive": nil}, 422, "type")
		}
	}
	checkItem(t, h, id, 1, true, true, "")
	t.Log("both writes: strict 400, missing and null key, seven-field 422, type conflicts, unchanged item/history/audit rows")
}

func TestItemWriteNullAndRedactionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	env, err := h.Server.OpenEnvironment(t.Context(), h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"team", strings.Repeat("域", 128)} {
		seedRawConfigRow(t, db, "config_labels", id, document{"appId": env.LegacyAppID(), "name": "测试组"})
	}
	keys := []string{"labelId", "name", "type", "value", "secretValue", "sensitive", "description"}
	for _, key := range keys {
		out := itemResult(t, h, "", document{"key": " SAMPLE ", key: nil})
		if out["key"] != "SAMPLE" || out["name"] != "SAMPLE" || out["labelId"] != "default" || out["type"] != "string" || out["sensitive"] != false || out["hasValue"] != false || out["description"] != "" {
			t.Fatalf("POST null %s", key)
		}
		prior := itemResult(t, h, "", document{"key": "SAMPLE", "labelId": "team", "name": "自定义", "type": " JSON ", "value": "{}", "description": "原说明"})
		updated := itemResult(t, h, prior["id"].(string), document{"key": "SAMPLE", key: nil})
		if updated["labelId"] != "team" || updated["name"] != "自定义" || updated["type"] != "json" || updated["sensitive"] != false || updated["description"] != "" || updated["hasValue"] != false || updated["value"] != "" {
			t.Fatalf("PUT null %s", key)
		}
	}
	// The character limits apply after trimming.
	long := strings.Repeat("界", 256)
	label := strings.Repeat("域", 128)
	padded := itemResult(t, h, "", document{"key": " " + long + " ", "name": " " + long + " ", "labelId": " " + label + " ", "type": " HoStS "})
	if padded["key"] != long || padded["name"] != long || padded["labelId"] != label || padded["type"] != "hosts" {
		t.Fatal("trimmed boundary or case normalization")
	}
	watchItemChanges(t, db)
	marker, other := rand.Text(), rand.Text()
	created := itemResult(t, h, "", document{"key": "PROTECTED", "name": "受保护", "labelId": "team", "type": " PwD ", "sensitive": true, "secretValue": marker}, marker)
	id := created["id"].(string)
	for i, input := range []document{
		{"key": "PROTECTED", "labelId": nil, "name": nil, "type": nil, "sensitive": nil, "value": nil, "secretValue": nil, "description": nil},
		{"key": "PROTECTED"},
		{"key": "PROTECTED", "value": "", "secretValue": ""},
		{"key": "PROTECTED", "value": other},
		{"key": "PROTECTED", "secretValue": marker},
	} {
		result := itemResult(t, h, id, input, marker, other)
		if result["type"] != "pwd" || result["sensitive"] != true || result["hasValue"] != true || result["labelId"] != "team" || result["name"] != "受保护" {
			t.Fatalf("sensitive metadata %d", i)
		}
	}
	checkItemChanges(t, db, id, true, true, true, false, false)
	checkItem(t, h, id, 6, true, true, "")
	var masked, recorded bool
	err = db.QueryRowContext(t.Context(), `SELECT
 (SELECT count(*)=6 AND count(DISTINCT revision)=6 AND bool_and(body->>'value'='已设置'
    AND NOT body ?| ARRAY['secretValue','secretEncB64']) FROM config_item_histories WHERE conf_id=$1 AND environment_id=$2),
 (SELECT count(*)=6 AND bool_and(NOT detail ?| ARRAY['value','secretValue','secretEncB64'])
    FROM audit_env_events WHERE resource_id=$1 AND environment_id=$2 AND action='config.item.save' AND outcome='success')`, id, h.EnvID).Scan(&masked, &recorded)
	if err != nil || !masked || !recorded {
		t.Fatal("redacted history or audit mismatch")
	}
	t.Log("14 single-field null cases, trimmed boundaries, metadata, three blank forms, two replacement paths and 6 redacted revisions verified")
}

func TestItemWriteAuthorityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	marker := rand.Text()
	body := document{"key": "SAMPLE", "sensitive": true, "secretValue": marker}
	id := itemWrite(t, h, "", body, true)
	var other struct{ ID string }
	h.API("POST", "/api/v1/system/environments", map[string]any{"name": "second-items", "class": "staging", "stageRoot": t.TempDir()}, 201, &other)
	if other.ID == "" || other.ID == h.EnvID {
		t.Fatal("second environment")
	}
	b, err := h.Server.OpenEnvironmentDB(t.Context(), other.ID)
	if err != nil {
		t.Fatal("second database")
	}
	a := h.EnvDB()
	deny := func(user *sampleproduct.ClusterHarness, env string, code int) {
		t.Helper()
		beforeA, beforeB := itemWriteVersions(t, a), itemWriteVersions(t, b)
		for _, method := range []string{"POST", "PUT"} {
			path := itemPath(env)
			if method == "PUT" {
				path += "/" + id
			}
			for _, in := range []document{body, {"key": "", "value": marker}} {
				res := user.DoRaw(method, path, in, nil)
				data, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil || res.StatusCode != code || bytes.Contains(data, []byte(marker)) || bytes.Contains(data, []byte(httpx.ErrCodeValidationFailed)) {
					t.Fatalf("wrong authorization response %d, want %d", res.StatusCode, code)
				}
			}
		}
		if beforeA != itemWriteVersions(t, a) || beforeB != itemWriteVersions(t, b) {
			t.Fatal("unauthorized side effects")
		}
	}
	anon := *h
	anon.AdminCookie, anon.CSRFCookie = nil, nil
	deny(&anon, h.EnvID, 401)
	user, uid := loginCandidateUser(t, h, "item-writer")
	deny(user, h.EnvID, 404)
	member := "/api/v1/system/environments/" + h.EnvID + "/members/" + uid
	h.API("PUT", member, document{"level": "read"}, 200, nil)
	deny(user, h.EnvID, 403)
	h.API("PUT", member, document{"level": "operate"}, 200, nil)
	deny(user, other.ID, 404)
	created := itemResult(t, user, "", body, marker)
	edited := itemResult(t, user, id, document{"key": "SAMPLE", "sensitive": nil}, marker)
	if created["updatedBy"] != uid || edited["updatedBy"] != uid || edited["hasValue"] != true {
		t.Fatal("actor binding or empty update")
	}
	h.API("DELETE", member, nil, 200, nil)
	deny(user, h.EnvID, 404)
	t.Log("authorization before validation: 401/403/404, scoped operator 201/200, cross-environment denial, revocation")
}

// Register a synthetic writer with no encryption material to exercise only
// the field attribution of the existing 422 failure. Do not read any value.
func TestItemWriteSealErrorPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	id := itemWrite(t, h, "", document{"key": "DEMO", "sensitive": true}, false)
	registry := httpx.NewRouteRegistry(nil)
	svc := configcenter.V1API{
		Routes: registry, ControlDB: h.DB,
		OpenEnvDB: func(context.Context, string) (*sql.DB, string, error) { return db, h.EnvServer().LegacyAppID(), nil },
		ProjectAuth: func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "fixture"}, true
		},
	}
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	before := itemWriteVersions(t, db)
	for _, method := range []string{"POST", "PUT"} {
		path := itemPath(h.EnvID)
		if method == "PUT" {
			path += "/" + id
		}
		for _, key := range []string{"secretValue", "value"} {
			marker := rand.Text()
			data, err := json.Marshal(document{"key": "DEMO", "sensitive": true, key: marker})
			if err != nil {
				t.Fatal("encode failed")
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(method, path, bytes.NewReader(data)))
			var out struct {
				Error struct {
					Code    string
					Details struct{ Fields []httpx.FieldError }
				}
			}
			if w.Code != 422 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Error.Code != httpx.ErrCodeValidationFailed || len(out.Error.Details.Fields) != 1 || out.Error.Details.Fields[0].Field != key || bytes.Contains(w.Body.Bytes(), []byte(marker)) {
				t.Fatalf("unexpected %s %s error status or field: %d", method, key, w.Code)
			}
			if before != itemWriteVersions(t, db) {
				t.Fatal("failed write changed state")
			}
		}
	}
}
