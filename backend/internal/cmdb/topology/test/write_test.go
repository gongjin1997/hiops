package topology_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

type topologyDoc = map[string]any

func topoURL(h *sampleproduct.ClusterHarness) string {
	return "/api/v1/environments/" + h.EnvID + "/cmdb/topology"
}

func topoCall(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, in any, status int) []byte {
	t.Helper()
	r := h.DoRaw(method, path, in, nil)
	defer r.Body.Close()
	raw, err := io.ReadAll(r.Body)
	if err != nil || r.StatusCode != status {
		t.Fatalf("%s returned %d, want %d", method, r.StatusCode, status)
	}
	if status >= 400 && bytes.Contains(raw, []byte("private-marker")) {
		t.Fatal("rejection exposed content")
	}
	return raw
}

func addTopo(t *testing.T, h *sampleproduct.ClusterHarness, name, parent string) string {
	t.Helper()
	var result struct{ ID, Name, ParentID string }
	raw := topoCall(t, h, "POST", topoURL(h), topologyDoc{"name": name, "parentId": parent}, 201)
	if json.Unmarshal(raw, &result) != nil || result.ID == "" || result.ParentID != strings.TrimSpace(parent) || result.Name != strings.TrimSpace(name) {
		t.Fatal("invalid create reply")
	}
	return result.ID
}

func topoExec(t *testing.T, db *sql.DB, stmt string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), stmt, args...); err != nil {
		t.Fatalf("fixture setup failed: %v", err)
	}
}

func topoSeed(t *testing.T, h *sampleproduct.ClusterHarness, id, app string) {
	t.Helper()
	if app == "" {
		app = h.EnvServer().LegacyAppID()
	}
	topoExec(t, h.EnvDB(), `INSERT INTO cmdb_topology_nodes(app_id,id,name,updated_by) VALUES($1,$2,$2,'fixture')`, app, id)
}

func topologyState(t *testing.T, h *sampleproduct.ClusterHarness) string {
	t.Helper()
	var result string
	if err := h.EnvDB().QueryRow(`SELECT md5(coalesce(string_agg(to_jsonb(n)::text,',' ORDER BY app_id,id),''))||':'||
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action IN('cmdb.topology.create','cmdb.topology.delete'))::text
 FROM cmdb_topology_nodes n`, h.EnvID).Scan(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func denyParent(t *testing.T, h *sampleproduct.ClusterHarness, parent string) {
	t.Helper()
	before := topologyState(t, h)
	raw := topoCall(t, h, "POST", topoURL(h), topologyDoc{"name": "private-marker", "parentId": parent}, 422)
	var env struct {
		Error struct {
			Code    string
			Details struct{ Fields []httpx.FieldError }
		}
	}
	if json.Unmarshal(raw, &env) != nil || env.Error.Code != httpx.ErrCodeValidationFailed || len(env.Error.Details.Fields) != 1 || env.Error.Details.Fields[0].Field != "parentId" {
		t.Fatal("parentId needs a field error")
	}
	if before != topologyState(t, h) {
		t.Fatal("refused child mutated topology or audit")
	}
}

func denyRemoval(t *testing.T, h *sampleproduct.ClusterHarness, id, reason string) {
	t.Helper()
	before := topologyState(t, h)
	var result struct {
		Error struct {
			Code    string
			Details struct{ Violations []httpx.GateViolation }
		}
	}
	raw := topoCall(t, h, "DELETE", topoURL(h)+"/"+id, nil, 409)
	if json.Unmarshal(raw, &result) != nil || result.Error.Code != httpx.ErrCodeGateUnsatisfied || len(result.Error.Details.Violations) != 1 || result.Error.Details.Violations[0].Code != reason {
		t.Fatalf("missing rejection reason %s", reason)
	}
	if before != topologyState(t, h) {
		t.Fatal("refused delete changed topology or audit")
	}
}

func TestTopologyWriteTreePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	parent := addTopo(t, h, " root ", "")
	child := addTopo(t, h, "child", " "+parent+" ")
	leaf := addTopo(t, h, "leaf", child)
	denyRemoval(t, h, parent, "topology_children")
	denyRemoval(t, h, child, "topology_children")
	denyParent(t, h, "private-marker")
	for _, id := range []string{leaf, child, parent} {
		raw := topoCall(t, h, "DELETE", topoURL(h)+"/"+id, nil, 200)
		var result struct {
			Deleted bool
			ID      string
		}
		if json.Unmarshal(raw, &result) != nil || !result.Deleted || result.ID != id {
			t.Fatal("delete response changed")
		}
		topoCall(t, h, "DELETE", topoURL(h)+"/"+id, nil, 404)
	}
	denyParent(t, h, parent)
	var ok bool
	if h.DB.QueryRow(`SELECT count(*)=6 AND count(DISTINCT resource_id)=3 AND count(*) FILTER(WHERE action='cmdb.topology.delete')=3 FROM audit_env_events WHERE environment_id=$1 AND action LIKE 'cmdb.topology.%'`, h.EnvID).Scan(&ok) != nil || !ok {
		t.Fatal("unexpected audit count")
	}
	t.Log("root/child/leaf 201, parent removal 409, leaf-first 200, repeated delete 404, missing parent 422, six audited changes")
}

func TestTopologyWriteReferencesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	app, db := h.EnvServer().LegacyAppID(), h.EnvDB()
	// 子节点落在第二页以外，删除检查仍需覆盖整棵树。
	root := addTopo(t, h, "parent", "")
	topoExec(t, db, `INSERT INTO cmdb_topology_nodes(app_id,id,parent_id,name,updated_by)
 SELECT $1,'n'||i,CASE WHEN i=303 THEN $2::text END,'节点'||i,'seed' FROM generate_series(1,303) i`, app, root)
	denyRemoval(t, h, root, "topology_children")
	base := "/api/v1/environments/" + h.EnvID
	h.API("POST", base+"/hosts", topologyDoc{"hostName": "node-1", "address": "192.0.2.5", "topologyNodeId": "n301"}, 201, nil)
	denyRemoval(t, h, "n301", "topology_referenced")
	h.API("POST", base+"/cmdb/dynamic-groups", topologyDoc{"name": "业务主机", "conditions": []topologyDoc{
		{"field": "topologyNode", "key": "", "op": "equals", "value": "n302"},
	}}, 201, nil)
	denyRemoval(t, h, "n302", "topology_referenced")
	h.API("POST", base+"/region-rules", topologyDoc{"name": "网关归类", "targetTopologyNode": "n303", "hostnamePatterns": []string{"web-*"}}, 201, nil)
	denyRemoval(t, h, "n303", "topology_referenced")
	// 名称相同但编号不同的节点不能相互阻塞。
	sameName := addTopo(t, h, "节点301", "")
	topoCall(t, h, "DELETE", topoURL(h)+"/"+sameName, nil, 200)
}

func TestTopologyWriteScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = "main"
	topoSeed(t, &other, "elsewhere", "")
	topoSeed(t, &other, "same", "")
	topoSeed(t, h, "same", "")
	addTopo(t, &other, "other-child", "same")
	otherBefore := topologyState(t, &other)
	topoSeed(t, h, "foreign", "elsewhere")
	topoSeed(t, h, "system", catalog.SystemApp)
	before := topologyState(t, h)
	absent := topoCall(t, h, "DELETE", topoURL(h)+"/missing", nil, 404)
	for _, id := range []string{"elsewhere", "foreign", "system"} {
		denyParent(t, h, id)
		raw := topoCall(t, h, "DELETE", topoURL(h)+"/"+id, nil, 404)
		if !bytes.Equal(raw, absent) || before != topologyState(t, h) {
			t.Fatal("其他应用或环境的记录被修改")
		}
	}
	for _, parent := range []string{"missing", "foreign", "self"} {
		if _, err := h.EnvDB().ExecContext(t.Context(), `INSERT INTO cmdb_topology_nodes(app_id,id,parent_id,name,updated_by)
 VALUES($1,'self',$2,'测试','seed')`, h.EnvServer().LegacyAppID(), parent); err == nil {
			t.Fatalf("不应接受上级 %s", parent)
		}
	}
	topoExec(t, h.EnvDB(), `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t','foreign','{"id":"foreign","appid":"other","topology_node":"same"}')`)
	topoExec(t, h.DB, `INSERT INTO cmdb_region_rules(id,environment_id,name,target_topology_node) VALUES('other',$1,'other','same')`, other.EnvID)
	topoCall(t, h, "DELETE", topoURL(h)+"/same", nil, 200)
	if topologyState(t, &other) != otherBefore {
		t.Fatal("跨环境修改了记录")
	}
}

func TestTopologyWritePermissionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := topoURL(h)
	id := addTopo(t, h, "admin-root", "")
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", topologyDoc{"username": "tree-user", "name": "tree-user"}, 201, &account)
	user := *h
	user.AdminCookie, user.CSRFCookie = nil, nil
	member := "/api/v1/system/environments/" + h.EnvID + "/members/" + account.Account.ID
	h.API("PUT", member, topologyDoc{"level": "read"}, 200, nil)
	login := func(pass string) {
		user.AdminCookie, user.CSRFCookie = nil, nil
		res := user.DoRaw("POST", "/api/v1/login", topologyDoc{"username": "tree-user", "password": pass}, nil)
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
	refuse := func(code int) {
		t.Helper()
		before := topologyState(t, h)
		topoCall(t, &user, "POST", base, topologyDoc{"name": "private-marker", "parentId": id}, code)
		topoCall(t, &user, "DELETE", base+"/"+id, nil, code)
		if topologyState(t, h) != before {
			t.Fatal("unauthorized mutation")
		}
	}
	refuse(401)
	login(account.TemporaryPassword)
	newPass := "Read!6" + account.Account.ID
	topoCall(t, &user, "POST", "/api/v1/me/password", topologyDoc{"current": account.TemporaryPassword, "new": newPass}, 200)
	login(newPass)
	topoCall(t, &user, "GET", base, nil, 200)
	refuse(403)
	h.API("PUT", member, topologyDoc{"level": "operate"}, 200, nil)
	child := addTopo(t, &user, "operator", id)
	denyRemoval(t, &user, id, "topology_children")
	topoCall(t, &user, "DELETE", base+"/"+child, nil, 200)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	gate, err := h.EnvDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback()
	if err := catalog.CatalogLock(ctx, gate, h.EnvServer().LegacyAppID()); err != nil {
		t.Fatal(err)
	}
	before := topologyState(t, h)
	queued := queuedTopologyRequest(t, ctx, &user, id, "delete")
	waitTopologyQueue(t, ctx, gate, queued, 1)
	h.API("DELETE", member, nil, 200, nil)
	if err := gate.Commit(); err != nil {
		t.Fatal("gate release failed")
	}
	if code := <-queued; code != 403 || topologyState(t, h) != before {
		t.Fatalf("queued write after revocation status=%d", code)
	}
	refuse(404)
	t.Log("anonymous 401, viewer GET 200 and writes 403, operator 201/409/200, revoked in queue 403, revoked 404, unchanged on denial")
}

func queuedTopologyRequest(t *testing.T, ctx context.Context, h *sampleproduct.ClusterHarness, id, action string) <-chan int {
	t.Helper()
	base := topoURL(h)
	method, path, body := "DELETE", base+"/"+id, ""
	if action == "group" {
		method, path, body = "POST", "/api/v1/environments/"+h.EnvID+"/cmdb/dynamic-groups", fmt.Sprintf(`{"name":"主机组","conditions":[{"field":"topologyNode","op":"notEquals","value":"%s"}]}`, id)
	} else if action == "rule" {
		method, path, body = "POST", "/api/v1/environments/"+h.EnvID+"/region-rules", fmt.Sprintf(`{"name":"归类","hostnamePatterns":["web-*"],"targetTopologyNode":"%s"}`, id)
	} else if action == "create" {
		method, path, body = "POST", base, fmt.Sprintf(`{"name":"concurrent","parentId":"%s"}`, id)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.HTTP.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(h.AdminCookie)
	req.AddCookie(h.CSRFCookie)
	req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
	ch := make(chan int, 1)
	go func() {
		resp, err := h.HTTP.Client().Do(req)
		if err != nil {
			ch <- 0
			return
		}
		_ = resp.Body.Close()
		ch <- resp.StatusCode
	}()
	return ch
}

// Queue both HTTP requests behind the existing catalog lock, not
// behind a timing assumption about which goroutine starts first.
func waitTopologyQueue(t *testing.T, ctx context.Context, gate *sql.Tx, ch <-chan int, want int) {
	t.Helper()
	for {
		var n int
		err := gate.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks l JOIN pg_locks w USING(locktype,database,classid,objid,objsubid)
 WHERE l.pid=pg_backend_pid() AND l.locktype='advisory' AND l.granted AND NOT w.granted`).Scan(&n)
		if err != nil {
			t.Fatal("unable to confirm lock queue")
		}
		if n >= want {
			return
		}
		select {
		case status := <-ch:
			t.Fatalf("operation bypassed catalog lock, HTTP %d", status)
		case <-ctx.Done():
			t.Fatal("catalog lock queue timed out")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestTopologyWriteConcurrencyPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	for _, actions := range [][2]string{{"create", "delete"}, {"delete", "create"}, {"rule", "delete"}, {"delete", "rule"}, {"group", "delete"}, {"delete", "group"}} {
		first, second := actions[0], actions[1]
		t.Run(first+"-"+second, func(t *testing.T) {
			id := addTopo(t, h, first+"-"+second, "")
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			gate, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback()
			if err := catalog.CatalogLock(ctx, gate, h.EnvServer().LegacyAppID()); err != nil {
				t.Fatal(err)
			}

			one := queuedTopologyRequest(t, ctx, h, id, first)
			waitTopologyQueue(t, ctx, gate, one, 1)
			two := queuedTopologyRequest(t, ctx, h, id, second)
			waitTopologyQueue(t, ctx, gate, two, 2)
			if err := gate.Commit(); err != nil {
				t.Fatal("cannot release gate")
			}
			a, b := <-one, <-two
			var parents, children int
			if err := db.QueryRow(`SELECT count(*) FILTER(WHERE id=$1),count(*) FILTER(WHERE parent_id=$1)
 + (SELECT count(*) FROM cmdb_region_rules WHERE target_topology_node=$1 AND environment_id=$2)
 + (SELECT count(*) FROM cmdb_dynamic_groups WHERE payload#>>'{conditions,0,value}'=$1)
 FROM cmdb_topology_nodes`, id, h.EnvID).Scan(&parents, &children); err != nil {
				t.Fatal(err)
			}
			if first != "delete" && (a != 201 || b != 409 || parents != 1 || children != 1) || first == "delete" && (a != 200 || b != 422 || parents != 0 || children != 0) {
				t.Fatalf("status %d/%d, parents=%d children=%d", a, b, parents, children)
			}
			t.Logf("HTTP %d/%d, parents=%d children=%d", a, b, parents, children)
		})
	}
}

func TestTopologyWriteAuditRollbackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	root := addTopo(t, h, "retained", "")
	before := topologyState(t, h)
	topoExec(t, h.DB, `CREATE FUNCTION reject_topo_audit() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.action LIKE 'cmdb.topology.%' THEN RAISE EXCEPTION 'synthetic audit error'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER reject_topo BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION reject_topo_audit()`)
	topoCall(t, h, "POST", topoURL(h), topologyDoc{"parentId": root, "name": "refused"}, 500)
	topoCall(t, h, "DELETE", topoURL(h)+"/"+root, nil, 500)
	if topologyState(t, h) != before {
		t.Fatal("audit error left a partial write")
	}
	t.Log("audit error rolled back create and delete")
}
