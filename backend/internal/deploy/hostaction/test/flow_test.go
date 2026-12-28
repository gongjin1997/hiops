package hostaction_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

type doc map[string]any

const base = "/api/v1/environments/main/deploy/"
const secret = "Synthetic-D27-only"
const private = "synthetic-node-text"

type fixture struct {
	t      *testing.T
	server *app.Server
	db     *sql.DB
	h      http.Handler
	cookie *http.Cookie
}

func setup(t *testing.T, withKey bool) *fixture {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := testkit.FreshDB(t, dsn)
	opts := app.Options{EnvironmentDSN: dsn, AdminPassword: "Synthetic-Flow-Test!27"}
	if withKey {
		opts.Delivery.CredentialKey = strings.Repeat("69", 32)
	}
	s, err := app.New(t.Context(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	env, err := s.OpenEnvironmentDB(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, server: s, db: env, h: s.Handler(nil)}
	login := f.http("POST", httpx.APIV1Prefix+"/login", doc{"username": "admin", "password": opts.AdminPassword}, nil, 200)
	f.cookie = login.Result().Cookies()[0]
	return f
}

func (f *fixture) sql(q string, args ...any) {
	f.t.Helper()
	if _, err := f.db.ExecContext(f.t.Context(), q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) http(method, path string, body any, headers map[string]string, want int) *httptest.ResponseRecorder {
	f.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	req := httptest.NewRequest(method, "https://test.invalid"+path, bytes.NewReader(raw))
	if headers == nil && f.cookie != nil {
		req.AddCookie(f.cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	if w.Code != want {
		var r struct {
			Error struct {
				Message string
				Details struct {
					Fields []struct{ Field, Message string }
				}
			}
		}
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		f.t.Fatalf("%s %s got %d want %d error %s fields %v", method, path, w.Code, want, r.Error.Message, r.Error.Details.Fields)
	}
	return w
}

func (f *fixture) api(label, method, path string, body any, want int) map[string]any {
	f.t.Helper()
	raw := f.http(method, base+path, body, nil, want).Body.Bytes()
	clean(f.t, raw)

	var res map[string]any
	if json.Unmarshal(raw, &res) != nil {
		f.t.Fatalf("decode %s %s", label, path)
	}
	return res
}

func clean(t *testing.T, raw []byte) {
	t.Helper()
	for _, bad := range []string{secret, private, "v1HostCredential", "HIOPS_BUILTIN_SECRET_PASS", `"password":`, `"sealed":`, "chpasswd"} {
		if bytes.Contains(raw, []byte(bad)) {
			t.Fatal("private field in public response")
		}
	}
}

func actions() []doc {
	var list []doc
	file := func(kind string, row doc) {
		list = append(list, doc{"type": kind, "config": doc{"fileParams": []doc{row}}})
	}
	file("copyFile", doc{"srcPath": "/srv/demo/a", "destPath": "/srv/demo/b"})
	file("deleteFile", doc{"filePath": "/srv/demo/cache"})
	file("sedProfile", doc{"filePath": "/srv/demo/profile", "oldStr": "before", "newStr": ""})
	file("uncompress", doc{"filePath": "/srv/demo/data.zip", "destPath": "/srv/demo/data"})
	file("updatePermissions", doc{"filePath": "/srv/demo/data", "mode": "0640", "owner": "appuser:appops"})
	list = append(list, doc{"type": "addGroup", "config": doc{"groupName": "appops", "gid": "2001"}},
		doc{"type": "addUser", "config": doc{"userName": "appuser", "groupName": "appops", "password": secret}},
		doc{"type": "updateUser", "config": doc{"userName": "appuser", "password": secret}},
		doc{"type": "delUser", "config": doc{"userName": "appuser"}}, doc{"type": "delGroup", "config": doc{"groupName": "appops"}})
	for _, st := range list {
		st["key"], st["name"] = st["type"], st["type"]
		c := st["config"].(doc)
		c["hosts"] = []string{"node-a", "node-b"}
		c["execUser"] = "runner"
	}
	return list
}

// Register via the platform route, sign and verify in memory, acknowledge
// via the node route. No listener, agent process or command execution.
func (f *fixture) registerScript(name, script string, password bool) ops.ScriptRecord {
	f.t.Helper()
	rules := map[string]string{}
	if password {
		rules["HIOPS_BUILTIN_SECRET_PASS"] = ".+"
	}
	w := f.http("POST", "/api/v1/environments/main/ops/scripts", ops.OpsScriptMutationRequest{
		Name: name, Type: "shell", Content: script, ExecuteUser: "runner", ParamRules: rules,
	}, nil, 201)
	var rec ops.ScriptRecord
	if json.Unmarshal(w.Body.Bytes(), &rec) != nil || rec.ID == "" || rec.Status != "approved" ||
		rec.Digest != agentproto.ScriptContentDigest(script) || strings.Contains(rec.Content, secret) {
		f.t.Fatalf("registration mismatch for %s", name)
	}
	return rec
}

func (f *fixture) register(list []doc) []ops.ScriptRecord {
	f.t.Helper()
	var digests []string
	var records []ops.ScriptRecord
	for i, st := range list {
		raw, _ := json.Marshal(st["config"])
		var m contract.Document
		if json.Unmarshal(raw, &m) != nil {
			f.t.Fatal("fixture format")
		}
		m["stepType"] = st["type"]
		script, err := step.CompileRegisteredAction(m)
		if err != nil {
			f.t.Fatal(err)
		}
		created := f.registerScript(fmt.Sprintf("act-%d", i), script, m["password"] != nil)
		digests = append(digests, created.Digest)
		records = append(records, created)
	}
	for i, h := range []string{"node-a", "node-b"} {
		f.sql(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen) VALUES($1,'main',$1,$2,$3,now())`, h, fmt.Sprintf("192.0.2.%d", i+1), store.TokenDigest("fixture-"+h))
	}
	f.syncRegistry([]string{"node-a", "node-b"}, digests)
	return records
}

func (f *fixture) syncRegistry(hosts, digests []string) {
	f.t.Helper()
	for i, h := range hosts {
		key := bytes.Repeat([]byte{byte(i + 1)}, agentproto.ScriptSigningKeyBytes)
		tx, err := f.db.BeginTx(f.t.Context(), nil)
		if err != nil {
			f.t.Fatal(err)
		}
		bundle, err := ops.BuildSignedScriptRegistryTx(f.t.Context(), tx, "main", "main", h, key, 1)
		tx.Rollback()
		if err != nil || agentproto.VerifyScriptRegistry(&bundle, h, key, 1) != nil {
			f.t.Fatal("signature")
		}
		signed := map[string]bool{}
		for _, entry := range bundle.Scripts {
			signed[entry.Digest] = true
		}
		for _, d := range digests {
			if !signed[d] {
				f.t.Fatal("missing signed digest")
			}
		}
		headers := map[string]string{"X-Node-ID": h, "Authorization": "Bearer fixture-" + h}
		f.http("POST", agentproto.ScriptRegistryAckPath, agentproto.ScriptRegistryAck{Revision: bundle.Revision, KeyVersion: 1, Digests: digests}, headers, 200)
	}
}

func (f *fixture) claim(host string) *agentproto.OperationWork {
	f.t.Helper()
	headers := map[string]string{"X-Node-ID": host, "Authorization": "Bearer fixture-" + host}
	w := f.http("POST", agentproto.OperationPrefix+"claim", nil, headers, 200)
	var result struct{ Work *agentproto.OperationWork }
	if json.Unmarshal(w.Body.Bytes(), &result) != nil {
		f.t.Fatal("claim format")
	}
	return result.Work
}

func (f *fixture) receipt(host string, work *agentproto.OperationWork, success bool) {
	f.t.Helper()
	headers := map[string]string{"X-Node-ID": host, "Authorization": "Bearer fixture-" + host, "X-Lease-Token": work.Lease}
	body := doc{"success": success, "message": private + secret}
	for range 2 {
		raw := f.http("POST", agentproto.OperationPrefix+work.ID+"/result", body, headers, 200).Body.Bytes()
		clean(f.t, raw)
	}
}

func (f *fixture) advance(run string) {
	f.t.Helper()
	if _, err := f.server.ExecutionService().AdvanceRun(f.t.Context(), run); err != nil {
		f.t.Fatal(err)
	}
}
func (f *fixture) checkCatalog(label string, ready bool) map[string]map[string]any {
	f.t.Helper()
	data := f.api(label, "GET", "step-types", nil, 200)
	seen := map[string]map[string]any{}
	for _, item := range data["items"].([]any) {
		m := item.(map[string]any)
		seen[m["type"].(string)] = m
	}
	if seen["fileOps"] != nil || seen["userOps"] != nil {
		f.t.Fatal("aggregate")
	}
	for _, d := range hoststep.Definitions() {
		m := seen[d.Type]
		if m["targetsHosts"] != true || m["available"] != ready || len(m["inputFields"].([]any)) != len(d.Fields) || !ready && (m["unavailableReason"] == nil || m["fixPath"] == nil) {
			f.t.Fatal("catalog", d.Type)
		}
	}
	return seen
}

func TestD27FlowPostgres(t *testing.T) {
	f := setup(t, true)
	list := actions()
	f.checkCatalog("missing", false)
	saved := f.api("created", "POST", "templates", doc{"name": "D27", "version": "1.0", "steps": list}, 201)
	id := saved["id"].(string)
	basePath := "templates/" + id
	selectV1 := doc{"templateId": id, "templateVersion": "1.0"}
	f.api("blocked", "POST", "stacks", selectV1, 422)
	f.register(list)
	f.checkCatalog("types", true)
	t.Log("evidence 10 ops/scripts registration requests; 2 in-memory signed bundles verified and acknowledged")
	prior := f.api("original", "GET", basePath+"/versions/1.0", nil, 200)
	edit := doc{"steps": prior["steps"], "expectedRevision": prior["revision"], "baseVersion": "1.0", "description": "edited"}
	updated := f.api("edited", "PUT", basePath, edit, 200)
	edit["version"], edit["expectedRevision"] = "2.0", updated["revision"]
	branch := f.api("branch", "POST", basePath+"/versions", edit, 201)
	if branch["version"] != "2.0" {
		t.Fatal("branch")
	}
	for _, version := range []string{"1.0", "2.0"} {
		tpl := f.api("version"+version, "GET", basePath+"/versions/"+version, nil, 200)
		steps := tpl["steps"].([]any)
		for i, v := range steps {
			st := v.(map[string]any)
			if st["type"] != list[i]["type"] {
				t.Fatal("type changed")
			}
			if (i == 6 || i == 7) && st["config"].(map[string]any)["passwordSet"] != true {
				t.Fatal("password presence lost")
			}
		}
	}
	f.api("export", "GET", basePath+"/export", nil, 200)
	st := f.api("accepted", "POST", "stacks", selectV1, 202)
	run := st["executionRunId"].(string)
	path := "stacks/" + st["id"].(string)
	if st["templateVersion"] != "1.0" || st["templateRevision"] != updated["revision"] || run == "" {
		t.Fatal("fixed version selection")
	}
	f.api("initial", "GET", path, nil, 200)
	for i, a := range list {
		f.advance(run)
		for _, host := range []string{"node-a", "node-b"} {
			work := f.claim(host)
			if work == nil {
				t.Fatalf("no work at %d %s", i, host)
			}
			if work.User != "runner" || work.ScriptType != "shell" || work.Kind != "runscript" || len(work.ScriptDigest) != 64 {
				t.Fatal("wrong registration")
			}
			if i == 6 || i == 7 {
				if work.Parameters["HIOPS_BUILTIN_SECRET_PASS"] != secret {
					t.Fatal("claim credential missing")
				}
			} else if len(work.Parameters) != 0 {
				t.Fatal("extra parameters")
			}
			f.receipt(host, work, true)
		}
		if i == 0 {
			f.api("running", "GET", path, nil, 200)
		}
		f.advance(run)
		t.Log("evidence checked two intercepted claims with first and replayed receipt", a["type"])
	}
	for range 2 {
		f.advance(run)
	}
	for _, label := range []string{"done", "reopen"} {
		result := f.api(label, "GET", path, nil, 200)
		r := result["run"].(map[string]any)
		if r["id"] != run || r["status"] != "succeeded" || len(r["steps"].([]any)) != 10 {
			t.Fatal("incomplete", r["status"])
		}
		for i, x := range r["steps"].([]any) {
			s := x.(map[string]any)
			if s["executorType"] != list[i]["type"] || s["input"] != nil || s["status"] != "succeeded" || len(s["targets"].([]any)) != 2 {
				t.Fatal("step details")
			}
			for _, y := range s["targets"].([]any) {
				tgt := y.(map[string]any)
				if tgt["status"] != "succeeded" || tgt["runId"] != run || tgt["stepId"] != s["id"] || tgt["finishedAt"] == nil {
					t.Fatal("target details")
				}
			}
		}
	}
	f.api("logs", "GET", path+"/logs", nil, 200)
	var count int
	if err := f.db.QueryRow(`SELECT count(*) FROM ops_jobs o JOIN ops_basic_jobs j ON j.job=o.job_oid WHERE o.content='{}' AND o.four_name=$1`, run).Scan(&count); err != nil || count != 20 {
		t.Fatal("private jobs", count, err)
	}
	for _, table := range []string{"deploy_templates", "exec_steps", "exec_runs", "exec_targets", "exec_attempts", "ops_jobs", "ops_basic_jobs", "ops_basic_targets"} {
		if err := f.db.QueryRow("SELECT count(*) FROM "+table+" m WHERE strpos(to_jsonb(m)::text,$1)>0 OR strpos(to_jsonb(m)::text,$2)>0", secret, private).Scan(&count); err != nil || count != 0 {
			t.Fatal("private text in", table, err)
		}
	}
	t.Log("evidence exact v1 after v2, 10 typed steps and 20 terminal hosts same run, empty job content, no clear password or node text")
}

func TestD27MissingKeyPostgres(t *testing.T) {
	f := setup(t, false)
	list := actions()
	group := doc{"key": "only-group", "name": "修改组", "type": "updateUser", "config": doc{"hosts": []string{"node-a", "node-b"}, "execUser": "runner", "userName": "appuser", "groupName": "appops"}}
	f.register([]doc{group})
	catalog := f.api("no-key", "GET", "step-types", nil, 200)
	seen := 0
	for _, v := range catalog["items"].([]any) {
		m := v.(map[string]any)
		if m["type"] != "addUser" && m["type"] != "updateUser" {
			continue
		}
		if m["available"] != (m["type"] == "updateUser") {
			t.Fatal("wrong availability", m["type"])
		}
		for _, item := range m["inputFields"].([]any) {
			field := item.(map[string]any)
			if field["type"] == "password" && field["unavailableReason"] == hoststep.MissingKey {
				seen++
			}
		}
	}
	if seen != 2 {
		t.Fatal("missing warning")
	}
	f.api("rejected-key", "POST", "templates", doc{"name": "no key", "steps": list[6:8]}, 422)
	f.api("rejected-row", "POST", "templates", doc{"name": "bad path", "steps": []doc{{"type": "copyFile", "name": "copy", "config": doc{"execUser": "runner", "hosts": []string{"node-a"}, "fileParams": []doc{{"srcPath": "/srv/demo/a", "destPath": "/etc/."}}}}}}, 422)
	v := f.api("group-only", "POST", "templates", doc{"name": "group only", "steps": []doc{group}}, 201)
	st := f.api("group-accepted", "POST", "stacks", doc{"templateId": v["id"], "templateVersion": v["version"]}, 202)
	f.advance(st["executionRunId"].(string))
	for _, h := range []string{"node-a", "node-b"} {
		work := f.claim(h)
		if work == nil || len(work.Parameters) > 0 {
			t.Fatal("missing group-only claim")
		}
		f.receipt(h, work, h == "node-a")
	}
	f.advance(st["executionRunId"].(string))
	final := f.api("mixed", "GET", "stacks/"+st["id"].(string), nil, 200)
	checkMixed(t, final)
	t.Log("evidence invalid paths, no-key password disabled and group-only accepted, success and failure on distinct hosts")
}
func checkMixed(t *testing.T, d map[string]any) {
	t.Helper()
	r := d["run"].(map[string]any)
	if r["status"] != execution.StatusFailed {
		t.Fatal("wrong mixed result", r["status"])
	}
	targets := r["steps"].([]any)[0].(map[string]any)["targets"].([]any)
	statuses := map[string]any{}
	for _, item := range targets {
		tg := item.(map[string]any)
		statuses[tg["targetKey"].(string)] = tg["status"]
	}
	if len(targets) != 2 || statuses["node-a"] != "succeeded" || statuses["node-b"] != "failed" {
		t.Fatal("host identity")
	}
}
