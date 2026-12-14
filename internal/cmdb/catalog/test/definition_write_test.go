package catalog_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

type definitionDoc = map[string]any

func definitionURL(env, resource string) string {
	return "/api/v1/environments/" + env + "/cmdb/" + resource
}

func definitionCall(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any, status int) definitionDoc {
	t.Helper()
	res := h.DoRaw(method, path, body, nil)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	var out definitionDoc
	if err != nil || res.StatusCode != status || json.Unmarshal(data, &out) != nil {
		t.Fatalf("%s %s status=%d, expected %d and JSON", method, path, res.StatusCode, status)
	}
	if status >= 400 && bytes.Contains(data, []byte("private-marker")) {
		t.Fatal("request content reflected in error")
	}
	return out
}

// Include seq, every stored document and the successful domain audits. A
// rejected PUT must leave the old document intact, not just the row count.
func definitionState(t *testing.T, db *sql.DB, env string) string {
	t.Helper()
	var state string
	err := db.QueryRowContext(t.Context(), `SELECT jsonb_build_array(
 (SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM cmdb_processes p WHERE kind='cmdb_process_t'),
 (SELECT jsonb_agg(to_jsonb(g) ORDER BY id) FROM cmdb_dynamic_groups g),
 (SELECT jsonb_agg(to_jsonb(a) ORDER BY id) FROM audit_env_events a WHERE project_id=$1
 AND action IN ('cmdb.process.save','cmdb.dynamic_group.save') AND outcome='success'))::text`, env).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func assertDefinitionFields(t *testing.T, out definitionDoc, want ...string) {
	t.Helper()
	problem := out["error"].(definitionDoc)
	if problem["code"] != httpx.ErrCodeValidationFailed || problem["message"] == "" {
		t.Fatal("missing validation failure")
	}
	var got []string
	for _, entry := range problem["details"].(definitionDoc)["fields"].([]any) {
		field := entry.(definitionDoc)
		if strings.TrimSpace(field["message"].(string)) == "" {
			t.Fatal("missing field message")
		}
		got = append(got, field["field"].(string))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("fields %v, want %v", got, want)
	}
}

func TestCMDBDefinitionRejectedWritesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	for _, resource := range []string{"processes", "dynamic-groups"} {
		base := definitionURL(h.EnvID, resource)
		good := definitionCall(t, h, "POST", base, definitionDoc{"name": "保留记录"}, 201)
		id := good["id"].(string)
		state := definitionState(t, h.EnvDB(), h.EnvID)
		reject := func(method, path string, in any, status int, fields ...string) {
			t.Helper()
			out := definitionCall(t, h, method, path, in, status)
			if status == 422 {
				assertDefinitionFields(t, out, fields...)
			}
			if state != definitionState(t, h.EnvDB(), h.EnvID) {
				t.Fatal("rejected write changed storage or audit")
			}
		}
		for _, method := range []string{"POST", "PUT"} {
			path := base
			if method == "PUT" {
				path += "/" + id
			}
			reject(method, path, definitionDoc{}, 422, "name")
			if resource == "processes" {
				reject(method, path, definitionDoc{"name": "　 ", "port": 65536, "hostNames": []string{"ok", " ", "private-marker\x00"}, "workDir": "private-marker\x00", "processName": "private-marker\x00"}, 422, "name", "processName", "port", "workDir", "hostNames[1]", "hostNames[2]")
				reject(method, path, definitionDoc{"name": "private-marker", "port": -1}, 422, "port")
				reject(method, path, definitionDoc{"name": "private-marker", "port": 1.5}, 400)
				reject(method, path, definitionDoc{"name": "private-marker", "hostNames": "host"}, 400)
			} else {
				reject(method, path, definitionDoc{"name": " ", "matchField": "private-marker", "matchPattern": "private-marker\x00", "description": "private-marker\x00"}, 422, "name", "matchField", "matchPattern", "description")
				reject(method, path, definitionDoc{"name": "正常", "matchField": "private-marker"}, 422, "matchField")
				reject(method, path, definitionDoc{"name": "private-marker", "matchField": 1}, 400)
			}
			for _, key := range []string{"id", "appid", "appId", "projectId", "envId", "updatedBy", "updatedAt", "matchedHosts"} {
				reject(method, path, definitionDoc{"name": "保留记录", key: "private-marker"}, 400)
			}
			reject(method, path, definitionDoc{"name": strings.Repeat("z", 64<<10)}, 400)
			reject(method, path, nil, 400)
		}
		reject("PUT", base+"/%20", definitionDoc{"name": "private-marker"}, 422, "id")
	}
	t.Log("four writes rejected semantic, malformed, oversized and identity inputs with unchanged documents and success audits")
}

func assertDefinitionSaved(t *testing.T, h *sampleproduct.ClusterHarness, resource string, doc definitionDoc, expectedAudits int) {
	t.Helper()
	id := doc["id"].(string)
	if id == "" || doc["appid"] != h.EnvServer().LegacyAppID() || doc["updatedBy"] == "" {
		t.Fatal("server metadata")
	}
	if _, err := time.Parse(time.RFC3339, doc["updatedAt"].(string)); err != nil {
		t.Fatal("update time")
	}
	stmt, action := `SELECT payload FROM cmdb_processes WHERE kind='cmdb_process_t' AND id=$1`, "cmdb.process.save"
	if resource == "dynamic-groups" {
		stmt, action = `SELECT payload FROM cmdb_dynamic_groups WHERE id=$1`, "cmdb.dynamic_group.save"
	}
	var raw []byte
	var stored definitionDoc
	if err := h.EnvDB().QueryRowContext(t.Context(), stmt, id).Scan(&raw); err != nil || json.Unmarshal(raw, &stored) != nil || !reflect.DeepEqual(stored, doc) {
		t.Fatal("stored document differs from write response")
	}
	var count int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action=$2 AND resource_id=$3 AND resource_type='cmdb' AND actor_id=$4 AND outcome='success' AND detail->>'name'=$5`, h.EnvID, action, id, doc["updatedBy"], doc["name"]).Scan(&count); err != nil || count != expectedAudits {
		t.Fatalf("unexpected %s audit count %d, err=%v", resource, count, err)
	}
}

func TestCMDBDefinitionWritesAndDefaultsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	procs := definitionURL(h.EnvID, "processes")
	p := definitionCall(t, h, "POST", procs, definitionDoc{"name": " 订单接口 "}, 201)
	if len(p) != 9 || p["name"] != "订单接口" || p["port"] != float64(0) || p["hostNames"] != nil || p["processName"] != "" || p["workDir"] != "" {
		t.Fatal("process defaults")
	}
	assertDefinitionSaved(t, h, "processes", p, 1)
	pid := p["id"].(string)
	hosts := []any{"node-two", "node-one", "node-two"}
	p = definitionCall(t, h, "PUT", procs+"/"+pid, definitionDoc{"name": "订单接口", "port": 65535, "workDir": " /demo/work ", "processName": " sample worker ", "hostNames": hosts}, 200)
	if p["id"] != pid || p["port"] != float64(65535) || p["workDir"] != "/demo/work" || p["processName"] != "sample worker" || !reflect.DeepEqual(p["hostNames"], hosts) {
		t.Fatal("process input changed")
	}
	assertDefinitionSaved(t, h, "processes", p, 2)
	list := definitionCall(t, h, "GET", procs, nil, 200)
	if list["total"] != float64(1) || !reflect.DeepEqual(list["items"], []any{p}) {
		t.Fatal("process list changed")
	}
	p = definitionCall(t, h, "PUT", procs+"/"+pid, definitionDoc{"name": "订单接口", "port": 0, "hostNames": []string{}}, 200)
	if !reflect.DeepEqual(p["hostNames"], []any{}) || p["port"] != float64(0) || p["workDir"] != "" {
		t.Fatal("empty list or reset")
	}
	assertDefinitionSaved(t, h, "processes", p, 3)

	groups := definitionURL(h.EnvID, "dynamic-groups")
	g := definitionCall(t, h, "POST", groups, definitionDoc{"name": " 业务分组 ", "matchField": "  "}, 201)
	if len(g) != 8 || g["name"] != "业务分组" || g["matchField"] != "hostName" || g["matchPattern"] != "" || g["description"] != "" {
		t.Fatal("group defaults")
	}
	assertDefinitionSaved(t, h, "dynamic-groups", g, 1)
	gid := g["id"].(string)
	for i, field := range definitionMatchFields {
		g = definitionCall(t, h, "PUT", groups+"/"+gid, definitionDoc{"name": "业务分组", "matchField": field, "matchPattern": " [Ab].* ", "description": " 说明 "}, 200)
		if field == "" {
			field = "hostName"
		}
		if g["id"] != gid || g["matchField"] != field || g["matchPattern"] != "[Ab].*" || g["description"] != "说明" {
			t.Fatal("group input changed")
		}
		if _, ok := g["matchedHosts"]; ok {
			t.Fatal("write response included a list projection")
		}
		assertDefinitionSaved(t, h, "dynamic-groups", g, i+2)
	}
	g = definitionCall(t, h, "PUT", groups+"/"+gid, definitionDoc{"name": "业务分组"}, 200)
	if g["matchField"] != "hostName" || g["matchPattern"] != "" {
		t.Fatal("omitted field defaults")
	}
	list = definitionCall(t, h, "GET", groups, nil, 200)
	g["matchedHosts"] = []any{}
	if list["total"] != float64(1) || !reflect.DeepEqual(list["items"], []any{g}) {
		t.Fatal("group list projection")
	}
	t.Log("both 201 and 200 payloads, stored JSON, metadata, audits, host order, nil and empty lists, all supported fields and aliases verified")
}

func TestCMDBDefinitionAuthorityAndScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = createSecondTestEnv(t, h, "definitions-elsewhere")
	a, b := h.EnvDB(), other.EnvDB()
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", definitionDoc{"username": "definition-editor", "name": "定义维护员"}, 201, &account)
	user := *h
	user.AdminCookie, user.CSRFCookie = nil, nil
	member := "/api/v1/system/environments/" + h.EnvID + "/members/" + account.Account.ID
	setLevel := func(level string) { h.API("PUT", member, definitionDoc{"level": level}, 200, nil) }
	login := func(password string) {
		t.Helper()
		user.AdminCookie, user.CSRFCookie = nil, nil
		res := user.DoRaw("POST", "/api/v1/login", definitionDoc{"username": "definition-editor", "password": password}, nil)
		defer res.Body.Close()
		for _, cookie := range res.Cookies() {
			switch cookie.Name {
			case httpx.SessionCookieName:
				user.AdminCookie = cookie
			case httpx.CSRFCookieName:
				user.CSRFCookie = cookie
			}
		}
		if res.StatusCode != 200 || user.AdminCookie == nil || user.CSRFCookie == nil {
			t.Fatal("login failed")
		}
	}
	denied := func(env string, code int, resources ...string) {
		t.Helper()
		beforeA, beforeB := definitionState(t, a, h.EnvID), definitionState(t, b, other.EnvID)
		for _, resource := range resources {
			url := definitionURL(env, resource)
			definitionCall(t, &user, "POST", url, definitionDoc{"name": "private-marker"}, code)
			definitionCall(t, &user, "PUT", url+"/original", definitionDoc{"name": "private-marker"}, code)
		}
		if beforeA != definitionState(t, a, h.EnvID) || beforeB != definitionState(t, b, other.EnvID) {
			t.Fatal("denied request changed state")
		}
	}
	denied(h.EnvID, 401, "processes", "dynamic-groups")
	setLevel("read")
	login(account.TemporaryPassword)
	pass := "Edit!6" + account.Account.ID
	definitionCall(t, &user, "POST", "/api/v1/me/password", definitionDoc{"current": account.TemporaryPassword, "new": pass}, 200)
	login(pass)
	denied(h.EnvID, 403, "processes", "dynamic-groups")
	setLevel("operate")
	denied(h.EnvID, 403, "dynamic-groups")
	for _, resource := range []string{"processes", "dynamic-groups"} {
		if resource == "dynamic-groups" {
			setLevel("manage")
		}
		url := definitionURL(h.EnvID, resource)
		doc := definitionCall(t, &user, "POST", url, definitionDoc{"name": "本人登记"}, 201)
		id := doc["id"].(string)
		// The same record key in a different authorized schema is independent.
		remote := definitionCall(t, &other, "PUT", definitionURL(other.EnvID, resource)+"/"+id, definitionDoc{"name": "另一环境"}, 200)
		assertDefinitionSaved(t, &other, resource, remote, 1)
		beforeB := definitionState(t, b, other.EnvID)
		headers := map[string]string{"X-User-Id": "private-marker", "X-Project-Id": other.EnvID}
		res := user.DoRaw("PUT", url+"/"+id, definitionDoc{"name": "本人登记"}, headers)
		var updated definitionDoc
		err := json.NewDecoder(res.Body).Decode(&updated)
		res.Body.Close()
		if res.StatusCode != 200 || err != nil || updated["id"] != id || updated["updatedBy"] != account.Account.ID || doc["updatedBy"] != account.Account.ID {
			t.Fatal("wrong actor or resource")
		}
		assertDefinitionSaved(t, h, resource, updated, 2)
		if beforeB != definitionState(t, b, other.EnvID) {
			t.Fatal("other environment changed")
		}
	}
	denied(other.EnvID, 404, "processes", "dynamic-groups")
	h.API("DELETE", member, nil, 200, nil)
	denied(h.EnvID, 404, "processes", "dynamic-groups")
	t.Log("anonymous 401, read 403, operate process only, manage both, foreign and revoked 404, same keys isolated and actor-bound audits")
}

func TestCMDBDefinitionLegacyOwnershipPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	for _, resource := range []string{"processes", "dynamic-groups"} {
		insert := `INSERT INTO cmdb_processes(kind,id,payload) VALUES('cmdb_process_t',$1,$2::jsonb)`
		if resource == "dynamic-groups" {
			insert = `INSERT INTO cmdb_dynamic_groups(id,payload) VALUES($1,$2::jsonb)`
		}
		for _, key := range []string{"appid", "appId", "envId", "environmentId", "projectId", "local", "legacy"} {
			doc := definitionDoc{"id": key, "name": "旧记录"}
			switch key {
			case "local":
				doc["appId"] = h.EnvServer().LegacyAppID()
			case "legacy":
			default:
				doc["appid"] = h.EnvServer().LegacyAppID()
				doc[key] = "foreign"
			}
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.ExecContext(t.Context(), insert, key, string(raw)); err != nil {
				t.Fatal(err)
			}
			before := definitionState(t, db, h.EnvID)
			path := definitionURL(h.EnvID, resource) + "/" + key
			if key == "local" || key == "legacy" {
				saved := definitionCall(t, h, "PUT", path, definitionDoc{"name": "更新记录"}, 200)
				assertDefinitionSaved(t, h, resource, saved, 1)
			} else {
				definitionCall(t, h, "PUT", path, definitionDoc{"name": "private-marker"}, 404)
				if before != definitionState(t, db, h.EnvID) {
					t.Fatal("foreign owner overwritten")
				}
			}
		}
	}
}
