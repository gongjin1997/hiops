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

type topologyDoc map[string]any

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

func topoSeed(t *testing.T, h *sampleproduct.ClusterHarness, id string, extras topologyDoc) {
	t.Helper()
	doc := topologyDoc{"name": "name-" + id, "id": id, "appid": h.EnvServer().LegacyAppID()}
	for key, v := range extras {
		doc[key] = v
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	topoExec(t, h.EnvDB(), `INSERT INTO cmdb_topology_nodes(id,payload) VALUES($1,$2::jsonb)`, id, b)
}

// Compare complete stored topology documents and the successful operation count.
// Never include the payload or response body in test diagnostics.
func topologyState(t *testing.T, h *sampleproduct.ClusterHarness) string {
	t.Helper()
	var result string
	if err := h.EnvDB().QueryRow(`SELECT md5(coalesce(string_agg(seq::text||payload::text,',' ORDER BY id),''))||':'||
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action IN('cmdb.topology.create','cmdb.topology.delete'))::text
 FROM cmdb_topology_nodes`, h.EnvID).Scan(&result); err != nil {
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
	db := h.EnvDB()
	app := h.EnvServer().LegacyAppID()
	for _, tc := range []struct {
		id, reason string
		extra      topologyDoc
	}{
		{"nested", "topology_nested", topologyDoc{"child": []any{topologyDoc{"instId": "legacy", "propertyName": "private-marker", "child": []any{topologyDoc{"large": json.Number("9007199254740995")}}}}}},
		{"object", "topology_nested", topologyDoc{"child": topologyDoc{"old": "private-marker"}}},
		{"unreadable", "topology_nested", topologyDoc{"child": "private-marker"}},
		{"children", "topology_nested", topologyDoc{"children": []any{topologyDoc{"name": "private-marker"}}}},
		{"bound", "topology_referenced", topologyDoc{"hostIds": []string{"private-marker"}}},
		{"bad-host-list", "topology_referenced", topologyDoc{"hostIds": "private-marker"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			topoSeed(t, h, tc.id, tc.extra)
			denyRemoval(t, h, tc.id, tc.reason)
		})
	}
	denyParent(t, h, "legacy")
	topoCall(t, h, "DELETE", topoURL(h)+"/legacy", nil, 404)
	for _, tc := range []struct {
		id, key string
		byName  bool
	}{
		{"host-node", "topology_node", false}, {"host-name", "topology_node", true}, {"biz-name", "business_group", true}, {"biz-id", "business_group", false}, {"group-ref", "group_id", false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			topoSeed(t, h, tc.id, nil)
			ref := tc.id
			if tc.byName {
				ref = "name-" + ref
			}
			topoExec(t, db, `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t',$1,jsonb_build_object('id',$1::text,'appid',$2::text,$3::text,$4::text))`, "ref-"+tc.id, app, tc.key, ref)
			denyRemoval(t, h, tc.id, "topology_referenced")
		})
	}
	t.Run("legacy-service-group", func(t *testing.T) {
		topoSeed(t, h, "service", topologyDoc{"instId": "legacy-service"})
		topoExec(t, db, `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t','service-host',jsonb_build_object('id','service-host','appid',$1::text,'service_group','[{"group_id":"legacy-service"}]'::jsonb))`, app)
		denyRemoval(t, h, "service", "topology_referenced")
	})
	t.Run("dynamic-criterion", func(t *testing.T) {
		topoSeed(t, h, "criterion", nil)
		topoExec(t, db, `INSERT INTO cmdb_dynamic_groups(id,payload) VALUES('filter',jsonb_build_object('id','filter','appid',$1::text,'conditions','[{"field":"topologyNode","op":"equals","value":"name-criterion"}]'::jsonb))`, app)
		denyRemoval(t, h, "criterion", "topology_referenced")
	})
	t.Run("snake-parent", func(t *testing.T) {
		topoSeed(t, h, "p", nil)
		topoSeed(t, h, "c", topologyDoc{"parent_id": "\tp\n"})
		denyRemoval(t, h, "p", "topology_children")
		addTopo(t, h, "grandchild", "c")
	})
	t.Run("region-rule", func(t *testing.T) {
		topoSeed(t, h, "rule", nil)
		topoExec(t, h.DB, `INSERT INTO cmdb_region_rules(id,environment_id,name,target_topology_node,enabled) VALUES('r',$1,'r','name-rule',false)`, h.EnvID)
		denyRemoval(t, h, "rule", "topology_referenced")
	})
	t.Run("dynamic", func(t *testing.T) {
		topoSeed(t, h, "biz", topologyDoc{"instId": "old-biz"})
		topoExec(t, db, `INSERT INTO cmdb_dynamic_groups(id,payload) VALUES('g',jsonb_build_object('id','g','appId',$1::text,'businessId','old-biz'))`, app)
		denyRemoval(t, h, "biz", "topology_referenced")
	})
	t.Run("instance", func(t *testing.T) {
		topoSeed(t, h, "legacy-root", topologyDoc{"instId": "original-biz", "objId": "m_biz"})
		topoExec(t, db, `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_m_set_t','cluster',jsonb_build_object('id','cluster','appid',$1::text,'belong','original-biz'))`, app)
		denyRemoval(t, h, "legacy-root", "topology_referenced")
	})
	t.Run("dynamic-condition", func(t *testing.T) {
		topoSeed(t, h, "condition", nil)
		topoExec(t, db, `INSERT INTO cmdb_dynamic_groups(id,payload) VALUES('by-id',jsonb_build_object('id','by-id','appid',$1::text,
 'conditions','[{"field":"topologyNode","op":"equals","value":"condition"}]'::jsonb))`, app)
		denyRemoval(t, h, "condition", "topology_referenced")
	})
	t.Run("nested-reference", func(t *testing.T) {
		topoSeed(t, h, "also-flat", nil)
		topoSeed(t, h, "owner", topologyDoc{"child": []any{topologyDoc{"child": []any{topologyDoc{"instId": "also-flat"}}}}})
		denyRemoval(t, h, "also-flat", "topology_referenced")
	})
	t.Run("later-page", func(t *testing.T) {
		parent := addTopo(t, h, "many", "")
		topoExec(t, db, `INSERT INTO cmdb_topology_nodes(id,payload) SELECT 'n'||i,jsonb_build_object('id','n'||i,'appid',$1::text,'name','row') FROM generate_series(1,205) i`, app)
		addTopo(t, h, "child-past-200", parent)
		denyRemoval(t, h, parent, "topology_children")
	})
	topoSeed(t, h, "empty", topologyDoc{"hostIds": []string{}, "child": []any{}})
	topoCall(t, h, "DELETE", topoURL(h)+"/empty", nil, 200)
}

func TestTopologyWriteScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = "main"
	local := h.EnvServer().LegacyAppID()
	topoSeed(t, &other, "elsewhere", nil)
	topoSeed(t, &other, "same", nil)
	topoSeed(t, h, "same", nil)
	addTopo(t, &other, "other-child", "same")
	otherBefore := topologyState(t, &other)
	before := topologyState(t, h)
	denyParent(t, h, "elsewhere")
	absent := topoCall(t, h, "DELETE", topoURL(h)+"/elsewhere", nil, 404)
	if before != topologyState(t, h) {
		t.Fatal("foreign environment deletion had side effects")
	}
	for _, tc := range []struct {
		id  string
		doc topologyDoc
	}{
		{"other-app", topologyDoc{"appid": "private-marker"}},
		{"bad-alias", topologyDoc{"appId": "private-marker"}},
		{"foreign-env", topologyDoc{"envId": "private-marker"}},
		{"foreign-project", topologyDoc{"projectId": "private-marker"}},
		{"foreign-long", topologyDoc{"environmentId": "private-marker"}},
		{"unbound", topologyDoc{"appid": nil}},
		{"malformed", topologyDoc{"appid": []string{local}}},
		{"system", topologyDoc{"appid": "cmdb_system"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			topoSeed(t, h, tc.id, tc.doc)
			denyParent(t, h, tc.id)
			snapshot := topologyState(t, h)
			raw := topoCall(t, h, "DELETE", topoURL(h)+"/"+tc.id, nil, 404)
			if !bytes.Equal(raw, absent) || snapshot != topologyState(t, h) {
				t.Fatal("outside owner distinguishable or modified")
			}
		})
	}
	// Text in other applications and references in a different environment
	// cannot turn an unreferenced local record into a group.
	topoExec(t, h.EnvDB(), `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t','foreign','{"id":"foreign","appid":"other","business_group":"name-same"}')`)
	topoExec(t, h.DB, `INSERT INTO cmdb_region_rules(id,environment_id,name,target_topology_node) VALUES('other',$1,'other','same')`, other.EnvID)
	topoCall(t, h, "DELETE", topoURL(h)+"/same", nil, 200)
	if topologyState(t, &other) != otherBefore {
		t.Fatal("cross-environment change")
	}
	topoSeed(t, h, "legacy-parent", topologyDoc{"appid": nil, "appId": local, "instId": "source-id"})
	topoSeed(t, h, "legacy-child", topologyDoc{"parentId": "source-id"})
	denyRemoval(t, h, "legacy-parent", "topology_children")
	topoSeed(t, h, "orphan", topologyDoc{"parentId": "lost"})
	topoSeed(t, h, "cycle", topologyDoc{"parentId": "cycle"})
	denyParent(t, h, "orphan")
	denyParent(t, h, "cycle")
	t.Log("environment boundaries, same identifiers, app aliases, missing owner, system nodes, orphans and cycles verified")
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
			if err := db.QueryRow(`SELECT count(*) FILTER(WHERE id=$1),count(*) FILTER(WHERE payload->>'parentId'=$1)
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
