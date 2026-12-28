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
	query, action, by, stamp := `SELECT jsonb_build_object('id',id,'appId',app_id,'sourceName',source_name,'sourceType',source_type,
 'parentId',COALESCE(parent_id,''),'code',code,'description',description,'updatedBy',updated_by,'createDate',created_at)
 FROM config_master_data WHERE id=$1`, "config.master_data.save", "updatedBy", "createDate"
	if _, label := doc["confId"]; label {
		query, action, by, stamp = "SELECT payload FROM config_labels WHERE id=$1", "config.label.create", "lastUpdatedBy", "lastUpdatedDate"
		if len(doc) != 7 || doc["confId"] != id {
			t.Fatal("wrong label keys")
		}
	} else if len(doc) != 9 || doc["sourceId"] != nil || doc["sourceParentId"] != nil {
		t.Fatal("unexpected master data fields")
	}
	if _, err := time.Parse(time.RFC3339, doc[stamp].(string)); err != nil {
		t.Fatal("invalid timestamp")
	}
	if doc[by] == "" || actor != "" && doc[by] != actor {
		t.Fatal("wrong actor")
	}
	var raw []byte
	var stored catalogDoc
	if err := h.EnvDB().QueryRowContext(t.Context(), query, id).Scan(&raw); err != nil || json.Unmarshal(raw, &stored) != nil {
		t.Fatal("missing stored record", err)
	}
	if stamp == "createDate" {
		saved, err := time.Parse(time.RFC3339Nano, stored[stamp].(string))
		if err != nil {
			t.Fatal(err)
		}
		sent, _ := time.Parse(time.RFC3339Nano, doc[stamp].(string))
		if !sent.Equal(saved) {
			t.Fatal("creation timestamp changed")
		}
		stored[stamp] = doc[stamp]
	}
	if !reflect.DeepEqual(doc, stored) {
		t.Fatal("response and storage differ")
	}
	var count int
	err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events
  WHERE environment_id=$1 AND action=$2 AND resource_id=$3 AND resource_type='config' AND actor_id=$4 AND outcome='success'`, h.EnvID, action, id, doc[by]).Scan(&count)
	if err != nil || count != audits {
		t.Fatalf("audit count %d, want %d, err=%v", count, audits, err)
	}
}

func TestLabelMasterCreateUpdatePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := catalogURL(h.EnvID)
	labels, master := base+"/config-center/labels", base+"/master-data"
	label := catalogCall(t, h, http.MethodPost, labels, catalogDoc{"name": " 生产组 ", "description": " 样例说明 "}, 201)
	if label["name"] != "生产组" || label["description"] != "样例说明" {
		t.Fatal("label trimming")
	}
	savedCatalogDoc(t, h, label, "", 1)
	simple := catalogCall(t, h, "POST", labels, catalogDoc{"name": "独立标签"}, 201)
	if simple["description"] != "" {
		t.Fatal("optional label fields")
	}
	savedCatalogDoc(t, h, simple, "", 1)
	n := catalogCall(t, h, "POST", master, catalogDoc{"sourceType": " region ", "sourceName": " 区域 "}, 201)
	if n["sourceName"] != "区域" || n["sourceType"] != "region" || n["code"] != "" || n["description"] != "" || n["parentId"] != "" {
		t.Fatal("master data defaults")
	}
	savedCatalogDoc(t, h, n, "", 1)
	id := n["id"].(string)
	p := catalogCall(t, h, "POST", master, catalogDoc{"sourceName": "上级企业", "sourceType": "enterprise"}, 201)
	for i, parent := range []string{p["id"].(string), ""} {
		x := catalogCall(t, h, "PUT", master+"/"+id, catalogDoc{"sourceName": " 本地节点 ", "sourceType": " region ", "parentId": " " + parent + " ", "code": " X-Y ", "description": " 新说明 "}, 200)
		if x["id"] != id || x["sourceName"] != "本地节点" || x["sourceType"] != "region" || x["code"] != "X-Y" || x["description"] != "新说明" || x["parentId"] != parent {
			t.Fatal("update changed unrelated fields")
		}
		if x["createDate"] != n["createDate"] {
			t.Fatal("PUT reset creation date")
		}
		savedCatalogDoc(t, h, x, "", i+2)
	}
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
	reject("POST", labels, catalogDoc{"name": "private-marker\x00", "description": "x\x00"}, 422, "name", "description")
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
		reject(method, url, catalogDoc{"sourceType": "region", "sourceName": "　"}, 422, "sourceName")
		reject(method, url, catalogDoc{"sourceType": "private-marker", "sourceName": "区域"}, 422, "sourceType")
		reject(method, url, catalogDoc{"sourceType": "company", "sourceName": "企业"}, 422, "sourceType")
		reject(method, url, catalogDoc{"sourceType": "region", "sourceName": "区域", "parentId": "missing"}, 422, "parentId")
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
	local := catalogCall(t, h, "POST", catalogURL(h.EnvID)+"/master-data", global, 201)
	path := "/master-data/" + local["id"].(string)
	remote := catalogCall(t, &other, "POST", catalogURL(other.EnvID)+"/master-data", catalogDoc{"sourceName": "独立企业", "sourceType": "enterprise"}, 201)
	catalogCall(t, &other, "PUT", catalogURL(other.EnvID)+path, global, 404)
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
	label := catalogCall(t, user, "POST", prefix+"/config-center/labels", catalogDoc{"name": "分组"}, 201)
	savedCatalogDoc(t, h, label, uid, 1)
	n := catalogCall(t, user, "POST", prefix+"/master-data", global, 201)
	savedCatalogDoc(t, h, n, uid, 1)
	changed := catalogCall(t, user, "PUT", prefix+path, catalogDoc{"sourceType": "enterprise", "sourceName": "新名称"}, 200)
	savedCatalogDoc(t, h, changed, uid, 1)
	savedCatalogDoc(t, &other, remote, "", 1)
	var foreign int
	if err := b.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM config_labels WHERE id=$1)+(SELECT count(*) FROM config_master_data WHERE id=$2)`, label["id"], n["id"]).Scan(&foreign); err != nil || foreign != 0 {
		t.Fatal("write crossed environment")
	}
	h.API("DELETE", member, nil, 200, nil)
	deny(user, h.EnvID, 404)
	t.Log("all three: anonymous 401, reader 403, operator 201/201/200, non-member and revoked 404, path-scoped owner, actor and environment scope isolated")
}

func TestLabelMasterScopedUpdatePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	own := h.EnvServer().LegacyAppID()
	base := catalogURL(h.EnvID) + "/master-data/"
	if _, err := db.ExecContext(t.Context(), `INSERT INTO config_master_data(id,app_id,source_type,source_name,updated_by)
 VALUES ('local',$1,'region','本地','test'),('foreign','other-app','enterprise','外部','test'),('builtin','cmdb_system','enterprise','内置','test')`, own); err != nil {
		t.Fatal(err)
	}
	next := catalogDoc{"sourceName": "更新", "sourceType": "region"}
	before := catalogState(t, db)
	for _, tc := range []struct {
		id     string
		status int
	}{{"missing", 404}, {"foreign", 404}, {"builtin", 409}} {
		catalogCall(t, h, "PUT", base+tc.id, next, tc.status)
	}
	for _, parent := range []string{"foreign", "missing", "local", "0", "default"} {
		catalogCall(t, h, "PUT", base+"local", catalogDoc{"sourceType": "region", "sourceName": "更新", "parentId": parent}, 422)
	}
	catalogCall(t, h, "PUT", base+"local", catalogDoc{"sourceType": "enterprise", "sourceName": "层级错误"}, 422)
	if before != catalogState(t, db) {
		t.Fatal("rejected change wrote data or audit")
	}
	savedCatalogDoc(t, h, catalogCall(t, h, "PUT", base+"local", next, 200), "", 1)
}

// PUT replaces the document. Seed a nonempty field before every case so a
// successful clear cannot be mistaken for preserving an already empty value.
func TestLabelMasterOptionalStringsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	label := catalogDoc{"name": "样例标签", "description": "原说明"}
	parent := catalogCall(t, h, "POST", catalogURL(h.EnvID)+"/master-data", catalogDoc{"sourceType": "enterprise", "sourceName": "测试企业"}, 201)["id"].(string)
	node := catalogDoc{"sourceName": "样例节点", "sourceType": "region", "parentId": parent, "code": "A", "description": "原说明"}
	masterFields := []string{"parentId", "code", "description"}
	for _, op := range []struct {
		method, path string
		status       int
		seed         catalogDoc
		fields       []string
	}{
		{"POST", "/config-center/labels", 201, label, []string{"description"}},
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
						if key == "parentId" {
							want = parent
							body[key] = " " + want + " "
						}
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

func TestMasterDataWriteAuditRollbackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := catalogURL(h.EnvID) + "/master-data"
	body := catalogDoc{"sourceName": "保留", "sourceType": "enterprise"}
	id := catalogCall(t, h, "POST", base, body, 201)["id"].(string)
	db := h.EnvDB()
	before := catalogState(t, db)
	if _, err := h.DB.ExecContext(t.Context(), `CREATE FUNCTION reject_resource_audit() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.action LIKE 'config.master_data.%' THEN RAISE EXCEPTION 'synthetic audit failure'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER reject_resource BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION reject_resource_audit()`); err != nil {
		t.Fatal(err)
	}
	body["sourceName"] = "未提交"
	catalogCall(t, h, "POST", base, body, 500)
	catalogCall(t, h, "PUT", base+"/"+id, body, 500)
	catalogCall(t, h, "DELETE", base+"/"+id, nil, 500)
	if catalogState(t, db) != before {
		t.Fatal("partial change after audit failure")
	}
}
