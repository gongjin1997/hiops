package configcenter_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

type catalogDoc = map[string]any

func catalogURL(env string) string { return "/api/v1/environments/" + env }

func catalogCall(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any, status int) catalogDoc {
	t.Helper()
	res := h.DoRaw(method, path, body, nil)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	var out catalogDoc
	if err != nil || res.StatusCode != status || json.Unmarshal(raw, &out) != nil {
		t.Fatalf("%s %s status=%d, want %d and JSON", method, path, res.StatusCode, status)
	}
	if status >= 400 && bytes.Contains(raw, []byte("private-marker")) {
		t.Fatal("input echoed in rejection")
	}
	return out
}

// An invalid update must preserve the old document as well as the row count.
// Include both domain audit actions across all environments.
func catalogState(t *testing.T, db *sql.DB) string {
	t.Helper()
	var state string
	if err := db.QueryRowContext(t.Context(), `SELECT jsonb_build_array(
  (SELECT jsonb_agg(to_jsonb(l) ORDER BY id) FROM config_labels l),
  (SELECT jsonb_agg(to_jsonb(m) ORDER BY id) FROM config_master_data m),
  (SELECT jsonb_agg(to_jsonb(a) ORDER BY id) FROM audit_env_events a
   WHERE action IN ('config.label.create','config.master_data.save')))::text`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func savedCatalogDoc(t *testing.T, h *sampleproduct.ClusterHarness, doc catalogDoc, actor string, audits int) {
	t.Helper()
	id := doc["id"].(string)
	if id == "" || doc["appId"] != h.EnvServer().LegacyAppID() {
		t.Fatal("invalid server identity")
	}
	query, action, by, stamp := "SELECT payload FROM config_master_data WHERE id=$1", "config.master_data.save", "updatedBy", "createDate"
	if _, label := doc["confId"]; label {
		query, action, by, stamp = "SELECT payload FROM config_labels WHERE id=$1", "config.label.create", "lastUpdatedBy", "lastUpdatedDate"
		if len(doc) != 8 || doc["confId"] != id {
			t.Fatal("wrong label keys")
		}
	} else if len(doc) != 11 || doc["sourceId"] != id || doc["parentId"] != doc["sourceParentId"] {
		t.Fatal("master data aliases")
	}
	if _, err := time.Parse(time.RFC3339, doc[stamp].(string)); err != nil {
		t.Fatal("invalid timestamp")
	}
	if doc[by] == "" || actor != "" && doc[by] != actor {
		t.Fatal("wrong actor")
	}
	var raw []byte
	var stored catalogDoc
	if err := h.EnvDB().QueryRowContext(t.Context(), query, id).Scan(&raw); err != nil || json.Unmarshal(raw, &stored) != nil || !reflect.DeepEqual(doc, stored) {
		t.Fatal("response and storage differ")
	}
	var count int
	err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events
  WHERE project_id=$1 AND action=$2 AND resource_id=$3 AND resource_type='config' AND actor_id=$4 AND outcome='success'`, h.EnvID, action, id, doc[by]).Scan(&count)
	if err != nil || count != audits {
		t.Fatalf("audit count %d, want %d, err=%v", count, audits, err)
	}
}

func TestLabelMasterCompatibilityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := catalogURL(h.EnvID)
	labels, master := base+"/config-center/labels", base+"/master-data"
	label := catalogCall(t, h, http.MethodPost, labels, catalogDoc{"name": " 生产组 ", "environment": " stage-x ", "description": " 样例说明 "}, 201)
	if label["name"] != "生产组" || label["environment"] != "stage-x" || label["description"] != "样例说明" {
		t.Fatal("label trimming")
	}
	savedCatalogDoc(t, h, label, "", 1)
	simple := catalogCall(t, h, "POST", labels, catalogDoc{"name": "独立标签"}, 201)
	if simple["description"] != "" || simple["environment"] != "" {
		t.Fatal("optional label fields")
	}
	savedCatalogDoc(t, h, simple, "", 1)
	n := catalogCall(t, h, "POST", master, catalogDoc{"sourceType": " region ", "sourceName": " 区域 "}, 201)
	if n["sourceName"] != "区域" || n["sourceType"] != "region" || n["code"] != "" || n["description"] != "" || n["parentId"] != "" {
		t.Fatal("master data defaults")
	}
	savedCatalogDoc(t, h, n, "", 1)
	id := n["id"].(string)
	for i, parent := range []string{"0", "default", "sample-parent", ""} {
		x := catalogCall(t, h, "PUT", master+"/"+id, catalogDoc{"sourceName": " 本地节点 ", "sourceType": " Custom.Kind ", "parentId": " " + parent + " ", "code": " X-Y ", "description": " 新说明 "}, 200)
		if x["id"] != id || x["sourceName"] != "本地节点" || x["sourceType"] != "Custom.Kind" || x["code"] != "X-Y" || x["description"] != "新说明" || x["parentId"] != parent {
			t.Fatal("update changed an existing input form")
		}
		savedCatalogDoc(t, h, x, "", i+2)
	}
	t.Log("201, 201, 200, aliases, custom types, parent markers, metadata, stored JSON and audits verified")
}

func TestLabelMasterRejectedWritesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := catalogURL(h.EnvID)
	labels, master := base+"/config-center/labels", base+"/master-data"
	n := catalogCall(t, h, "POST", master, catalogDoc{"sourceName": "原值", "sourceType": "region"}, 201)
	id := n["id"].(string)
	db := h.EnvDB()
	initial := catalogState(t, db)
	reject := func(method, path string, body any, status int, fields ...string) {
		t.Helper()
		out := catalogCall(t, h, method, path, body, status)
		problem := out["error"].(catalogDoc)
		if status == 422 {
			if problem["code"] != httpx.ErrCodeValidationFailed || problem["message"] == "" {
				t.Fatal("validation envelope")
			}
			var got []string
			for _, item := range problem["details"].(catalogDoc)["fields"].([]any) {
				field := item.(catalogDoc)
				if strings.TrimSpace(field["message"].(string)) == "" {
					t.Fatal("empty field message")
				}
				got = append(got, field["field"].(string))
			}
			if !slices.Equal(got, fields) {
				t.Fatalf("got fields %v, want %v", got, fields)
			}
		} else if problem["code"] != "BAD_REQUEST" {
			t.Fatal("strict decoding changed")
		}
		if initial != catalogState(t, db) {
			t.Fatal("rejection changed label, master data or audit")
		}
	}
	reject("POST", labels, catalogDoc{}, 422, "name")
	reject("POST", labels, catalogDoc{"name": nil}, 422, "name")
	reject("POST", labels, catalogDoc{"name": " 　 ", "description": "private-marker"}, 422, "name")
	reject("POST", labels, catalogDoc{"name": "private-marker\x00", "environment": "x\x00", "description": "x\x00"}, 422, "name", "environment", "description")
	reject("POST", labels, catalogDoc{"name": 123}, 400)
	reject("POST", labels, catalogDoc{"name": strings.Repeat("x", 32<<10)}, 400)
	for _, method := range []string{"POST", "PUT"} {
		url := master
		if method == "PUT" {
			url += "/" + id
		}
		reject(method, url, catalogDoc{}, 422, "sourceName", "sourceType")
		reject(method, url, catalogDoc{"sourceName": nil, "sourceType": nil}, 422, "sourceName", "sourceType")
		reject(method, url, catalogDoc{"sourceType": "  ", "sourceName": "private-marker"}, 422, "sourceType")
		reject(method, url, catalogDoc{"sourceType": "private-marker", "sourceName": "　"}, 422, "sourceName")
		reject(method, url, catalogDoc{"sourceType": " \t", "sourceName": "  ", "description": "private-marker"}, 422, "sourceName", "sourceType")
		reject(method, url, catalogDoc{"sourceName": "private-marker\x00", "sourceType": "x\x00", "parentId": "x\x00", "description": "x\x00", "code": "x\x00"}, 422, "sourceName", "sourceType", "parentId", "code", "description")
		reject(method, url, catalogDoc{"sourceName": false}, 400)
		reject(method, url, catalogDoc{"sourceType": 42}, 400)
		reject(method, url, catalogDoc{"sourceName": strings.Repeat("x", 64<<10)}, 400)
	}
	reject("PUT", master+"/%20", catalogDoc{"sourceName": "demo", "sourceType": "region"}, 422, "id")
	for _, tc := range []struct{ method, url string }{{"POST", labels}, {"POST", master}, {"PUT", master + "/" + id}} {
		reject(tc.method, tc.url, nil, 400)
		for _, raw := range []string{`{"private-marker"`, `{} {}`} {
			req, err := http.NewRequestWithContext(t.Context(), tc.method, h.HTTP.URL+tc.url, strings.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(h.AdminCookie)
			req.AddCookie(h.CSRFCookie)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
			res, err := h.HTTP.Client().Do(req)
			if err != nil {
				t.Fatal("request failed")
			}
			data, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || res.StatusCode != 400 || bytes.Contains(data, []byte("private-marker")) || !bytes.Contains(data, []byte("BAD_REQUEST")) || catalogState(t, db) != initial {
				t.Fatal("invalid or trailing JSON was not rejected safely")
			}
		}
		for _, key := range []string{"appId", "id", "updatedBy", "unknown"} {
			reject(tc.method, tc.url, catalogDoc{key: "private-marker"}, 400)
		}
	}
	t.Log("three routes: 400 shape and size, 422 single and aggregate paths, zero changes to both tables and domain audits")
}

func TestLabelMasterAuthorityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	var env struct{ ID string }
	h.API("POST", "/api/v1/system/environments", catalogDoc{"name": "catalog-second", "class": "staging", "stageRoot": filepath.Join(t.TempDir(), "stage")}, 201, &env)
	if env.ID == "" || env.ID == h.EnvID {
		t.Fatal("second environment missing")
	}
	other.EnvID = env.ID
	a, b := h.EnvDB(), other.EnvDB()
	global := catalogDoc{"sourceType": "enterprise", "sourceName": "样例企业"}
	path := "/master-data/shared-record"
	local := catalogCall(t, h, "PUT", catalogURL(h.EnvID)+path, global, 200)
	remote := catalogCall(t, &other, "PUT", catalogURL(other.EnvID)+path, catalogDoc{"sourceName": "独立企业", "sourceType": "enterprise"}, 200)
	savedCatalogDoc(t, h, local, "", 1)
	savedCatalogDoc(t, &other, remote, "", 1)
	deny := func(user *sampleproduct.ClusterHarness, project string, status int) {
		t.Helper()
		beforeA, beforeB := catalogState(t, a), catalogState(t, b)
		prefix := catalogURL(project)
		catalogCall(t, user, "POST", prefix+"/config-center/labels", catalogDoc{"name": "private-marker"}, status)
		catalogCall(t, user, "POST", prefix+"/master-data", global, status)
		catalogCall(t, user, "PUT", prefix+path, global, status)
		if beforeA != catalogState(t, a) || beforeB != catalogState(t, b) {
			t.Fatal("unauthorized write or audit")
		}
	}
	anonymous := *h
	anonymous.AdminCookie, anonymous.CSRFCookie = nil, nil
	deny(&anonymous, h.EnvID, 401)
	user, uid := loginCandidateUser(t, h, "config-editor")
	deny(user, h.EnvID, 404)
	member := "/api/v1/system/environments/" + h.EnvID + "/members/" + uid
	h.API("PUT", member, catalogDoc{"level": "read"}, 200, nil)
	deny(user, h.EnvID, 403)
	h.API("PUT", member, catalogDoc{"level": "operate"}, 200, nil)
	deny(user, other.EnvID, 404)
	// Compare the other environment's record directly: the audit table is shared.
	prefix := catalogURL(h.EnvID)
	label := catalogCall(t, user, "POST", prefix+"/config-center/labels", catalogDoc{"name": "分组", "environment": other.EnvID}, 201)
	savedCatalogDoc(t, h, label, uid, 1)
	n := catalogCall(t, user, "POST", prefix+"/master-data", global, 201)
	savedCatalogDoc(t, h, n, uid, 1)
	changed := catalogCall(t, user, "PUT", prefix+path, catalogDoc{"sourceType": "company", "sourceName": "新名称"}, 200)
	savedCatalogDoc(t, h, changed, uid, 1)
	savedCatalogDoc(t, &other, remote, "", 1)
	var foreign int
	if err := b.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM config_labels WHERE id=$1)+(SELECT count(*) FROM config_master_data WHERE id=$2)`, label["id"], n["id"]).Scan(&foreign); err != nil || foreign != 0 {
		t.Fatal("write crossed environment")
	}
	h.API("DELETE", member, nil, 200, nil)
	deny(user, h.EnvID, 404)
	t.Log("all three: anonymous 401, reader 403, operator 201/201/200, non-member and revoked 404, path-scoped owner, actor and duplicate IDs isolated")
}

func TestLabelMasterScopedUpdatePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	own := h.EnvServer().LegacyAppID()
	for _, key := range []string{"appId", "appid", "envId", "environmentId", "projectId", "legacy", "local"} {
		doc := catalogDoc{"id": key, "sourceName": "旧记录", "sourceType": "region"}
		switch key {
		case "local":
			doc["appid"] = own
		case "legacy": // No recorded owner in the current environment.
		default:
			doc["appId"] = own
			doc[key] = "foreign"
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.ExecContext(t.Context(), `INSERT INTO config_master_data(id,payload) VALUES($1,$2::jsonb)`, key, string(raw)); err != nil {
			t.Fatal(err)
		}
		url := catalogURL(h.EnvID) + "/master-data/" + key
		next := catalogDoc{"sourceName": "更新", "sourceType": "region"}
		if key == "local" || key == "legacy" {
			savedCatalogDoc(t, h, catalogCall(t, h, "PUT", url, next, 200), "", 1)
		} else {
			before := catalogState(t, db)
			catalogCall(t, h, "PUT", url, next, 404)
			if catalogState(t, db) != before {
				t.Fatal("foreign ownership overwritten")
			}
		}
	}
}

// PUT replaces the document. Seed a nonempty field before every case so a
// successful clear cannot be mistaken for preserving an already empty value.
func TestLabelMasterOptionalStringsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	label := catalogDoc{"name": "样例标签", "environment": "stage", "description": "原说明"}
	node := catalogDoc{"sourceName": "样例节点", "sourceType": "region", "parentId": "default", "code": "A", "description": "原说明"}
	masterFields := []string{"parentId", "code", "description"}
	for _, op := range []struct {
		method, path string
		status       int
		seed         catalogDoc
		fields       []string
	}{
		{"POST", "/config-center/labels", 201, label, []string{"environment", "description"}},
		{"POST", "/master-data", 201, node, masterFields},
		{"PUT", "/master-data", 200, node, masterFields},
	} {
		for _, key := range op.fields {
			t.Run(op.method+op.path+"/"+key, func(t *testing.T) {
				base := catalogURL(h.EnvID) + op.path
				for _, mode := range []string{"null", "omitted", "empty", "text", "invalid"} {
					url := base
					audits := 1
					if op.method == "PUT" {
						seed := catalogCall(t, h, "POST", base, op.seed, 201)
						savedCatalogDoc(t, h, seed, "", 1)
						if seed[key] == "" || seed[key] != op.seed[key] {
							t.Fatal("missing initial value")
						}
						url += "/" + seed["id"].(string)
						audits++
					}
					body := maps.Clone(op.seed)
					want := ""
					switch mode {
					case "null":
						body[key] = nil
					case "omitted":
						delete(body, key)
					case "empty":
						body[key] = ""
					case "text":
						body[key] = " value "
						want = "value"
					case "invalid":
						before := catalogState(t, db)
						for _, bad := range []any{false, 42, []string{"private-marker"}, catalogDoc{"private-marker": true}} {
							body[key] = bad
							out := catalogCall(t, h, op.method, url, body, 400)
							if out["error"].(catalogDoc)["code"] != "BAD_REQUEST" || before != catalogState(t, db) {
								t.Fatal("invalid type changed state or decoding error")
							}
						}
						continue
					}
					result := catalogCall(t, h, op.method, url, body, op.status)
					savedCatalogDoc(t, h, result, "", audits)
					if result[key] != want {
						t.Fatalf("%s normalization", mode)
					}
					if key == "parentId" && result["sourceParentId"] != want {
						t.Fatalf("%s parent alias", mode)
					}
					for peer, original := range op.seed {
						if peer != key && result[peer] != original {
							t.Fatalf("%s changed sibling %s", mode, peer)
						}
					}
				}
			})
		}
	}
}
