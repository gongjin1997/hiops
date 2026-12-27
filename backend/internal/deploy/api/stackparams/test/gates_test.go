package stackparams_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/deploy/api/stackparams"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func newOperator(t *testing.T, h *sampleproduct.ClusterHarness) (*sampleproduct.ClusterHarness, string) {
	t.Helper()
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	call(t, h, "POST", "/api/v1/accounts", obj{"username": "source-editor", "name": "测试操作员"}, 201, &account, nil)
	role := "/api/v1/system/environments/" + h.EnvID + "/members/" + account.Account.ID
	call(t, h, "PUT", role, obj{"level": "operate"}, 200, nil, nil)
	user := *h
	login := func(pass string) {
		user.AdminCookie, user.CSRFCookie = nil, nil
		res := user.DoRaw("POST", "/api/v1/login", obj{"username": "source-editor", "password": pass}, nil)
		defer res.Body.Close()
		for _, c := range res.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				user.AdminCookie = c
			case httpx.CSRFCookieName:
				user.CSRFCookie = c
			}
		}
		if res.StatusCode != 200 || user.AdminCookie == nil || user.CSRFCookie == nil {
			t.Fatal("login")
		}
	}
	login(account.TemporaryPassword)
	next := "Next!7b" + store.UID()
	call(t, &user, "POST", "/api/v1/me/password", obj{"current": account.TemporaryPassword, "new": next}, 200, nil, nil)
	login(next)
	return &user, role
}
func TestStackSourcesAccessPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	u, role := newOperator(t, h)
	in := ordinary(t, h)
	label(t, h, "L1", "scope")
	item(t, h, "row", "L1", "region", "string", "east")
	in.ConfigLabelIDs = []string{"L1"}
	p := read(t, h, in)
	userPreview := read(t, u, in)
	if p.ParameterSourceRevision == userPreview.ParameterSourceRevision {
		t.Fatal("unbound revision")
	}
	anon := *h
	anon.AdminCookie, anon.CSRFCookie = nil, nil
	call(t, &anon, "POST", endpoint(h), in, 401, nil, nil)
	call(t, u, "POST", stacks(h), submit(in, p, obj{}), 409, nil, nil)
	wrong := *h
	wrong.EnvID = "main"
	call(t, u, "POST", endpoint(&wrong), in, 404, nil, nil)
	call(t, &wrong, "POST", endpoint(&wrong), in, 404, nil, nil)
	call(t, h, "PUT", role, obj{"level": "read"}, 200, nil, nil)
	call(t, u, "POST", endpoint(h), in, 403, nil, nil)
	call(t, u, "POST", stacks(h), submit(in, userPreview, obj{}), 403, nil, nil)
	exec(t, h.DB, `DELETE FROM iam_memberships WHERE project_id=$1 AND user_id=(SELECT id FROM iam_users WHERE username='source-editor')`, h.EnvID)
	call(t, u, "POST", endpoint(h), in, 404, nil, nil)
	exec(t, h.EnvDB(), `UPDATE config_labels SET payload=payload||'{"appId":"foreign"}'::jsonb WHERE id='L1'`)
	call(t, h, "POST", endpoint(h), in, 404, nil, nil)
	call(t, h, "POST", stacks(h), submit(in, p, obj{}), 409, nil, nil)
	t.Log("evidence 401 anonymous, 403 viewer, 404 foreign environment or revoked or wrong label owner, 409 cross-actor token and source removed")
}

func TestStackSourcesValidationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	in := ordinary(t, h)
	label(t, h, "one", "a")
	label(t, h, "two", "b")
	item(t, h, "one", "one", "region", "string", "east")
	item(t, h, "two", "two", "region", "string", "west")
	before := count(t, h)
	check := func(path string, body any, field string) {
		t.Helper()
		b := call(t, h, "POST", path, body, 422, nil, nil)
		if !bytes.Contains(b, []byte(`"field":"`+field+`"`)) {
			t.Fatal("wrong error location", field)
		}
	}
	for _, labels := range [][]string{nil, {""}, {"one", "one"}, {"global"}, {"one", "global"}} {
		in.ConfigLabelIDs = labels
		check(endpoint(h), in, "configLabelIds")
	}
	in.ConfigLabelIDs = []string{"one", "two"}
	for _, keys := range [][]string{nil, {"absent"}, {"region", "region"}} {
		in.ManualKeys = keys
		check(endpoint(h), in, "manualKeys")
	}
	in.ManualKeys = []string{}
	p := read(t, h, in)
	check(stacks(h), submit(in, p, obj{}), "parameters.region")
	in.ManualKeys = []string{"region", "enabled"}
	p = read(t, h, in)
	check(stacks(h), submit(in, p, obj{"region": "west", "enabled": 1}), "parameters.enabled")
	check(stacks(h), submit(in, p, obj{"region": "", "enabled": false}), "parameters.region")
	check(stacks(h), submit(in, p, obj{"region": nil, "enabled": false}), "parameters.region")
	partial := submit(in, p, obj{})
	delete(partial, "parameterSourceRevision")
	check(stacks(h), partial, "parameterSourceRevision")
	call(t, h, "POST", endpoint(h), json.RawMessage(`{"configLabelIds":[],"configLabelIds":["one"]}`), 400, nil, nil)
	call(t, h, "POST", endpoint(h), obj{"parameters": obj{"x": "private-marker"}}, 400, nil, nil)
	call(t, h, "POST", stacks(h), json.RawMessage(`{"configLabelIds":[],"parameters":{"x":true,"x":false}}`), 400, nil, nil)
	call(t, h, "POST", stacks(h), submit(in, p, obj{"region": "manual"}), 409, nil, nil)
	drift := in
	drift.TemplateRevision = "old"
	call(t, h, "POST", endpoint(h), drift, 409, nil, nil)
	missing := seed(t, h, []obj{{"key": "required", "type": "bool", "required": true}})
	p = read(t, h, missing)
	expect(t, p, "required", "missing", "")
	check(stacks(h), submit(missing, p, obj{}), "parameters.required")
	if before != count(t, h) {
		t.Fatal("rejection persisted")
	}
	t.Log("evidence duplicate keys, wrong types, conflict, missing or null and partial fields fail closed, stale template and changed manual set 409, no writes")
}

func TestStackSourcesChangePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	in := ordinary(t, h)
	label(t, h, "old", "label")
	label(t, h, "other", "label")
	item(t, h, "value", "old", "region", "string", "east")
	item(t, h, "same", "other", "region", "string", "east")
	global(t, h, "region", "global", "0")
	local(t, h, false)
	before := count(t, h)
	p := read(t, h, in)
	local(t, h, true)
	call(t, h, "POST", stacks(h), submit(in, p, obj{}), 409, nil, nil)
	p = read(t, h, in)
	global(t, h, "region", "changed", "0")
	call(t, h, "POST", stacks(h), submit(in, p, obj{}), 409, nil, nil)
	in.ConfigLabelIDs = []string{"old"}
	p = read(t, h, in)
	in.ConfigLabelIDs = []string{"other"}
	call(t, h, "POST", stacks(h), submit(in, p, obj{}), 409, nil, nil)
	in.ConfigLabelIDs = []string{"old"}
	item(t, h, "value", "old", "region", "string", "west")
	call(t, h, "POST", stacks(h), submit(in, p, obj{}), 409, nil, nil)
	p = read(t, h, in)
	exec(t, h.EnvDB(), `UPDATE config_items SET payload=payload||'{"sensitive":true,"value":"private-marker"}'::jsonb WHERE id='value'`)
	call(t, h, "POST", stacks(h), submit(in, p, obj{}), 409, nil, nil)
	p = read(t, h, in)
	call(t, h, "POST", stacks(h), submit(in, p, obj{}), 422, nil, nil)
	if before != count(t, h) {
		t.Fatal("drift persisted")
	}
	call(t, h, "POST", base(h)+"/templates/"+in.TemplateID+"/versions", obj{"version": "v2"}, 201, nil, nil)
	expect(t, read(t, h, in), "region", "conflict", "")
	in.TemplateVersion = "v2"
	call(t, h, "POST", endpoint(h), in, 409, nil, nil)
	exec(t, h.EnvDB(), `ALTER TABLE config_items RENAME TO unavailable_items`)
	in.TemplateVersion = "v1"
	call(t, h, "POST", endpoint(h), in, 500, nil, nil)
	t.Log("evidence switch, version, selected label, value, global or protection change invalidates token, pinned history independent, storage failure sanitized")
}

// A real request blocks on the existing model lock while another transaction
// changes the source or role. A stale preflight cannot create a run.
func TestStackSourcesWaitPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	u, _ := newOperator(t, h)
	in := ordinary(t, h)
	label(t, h, "L", "label")
	in.ConfigLabelIDs = []string{"L"}
	for _, tc := range []struct {
		change string
		status int
	}{
		{`INSERT INTO config_items(id,payload) SELECT 'i',jsonb_build_object('key','region','appId',payload->>'appId','confId','L','name','region','sensitive',false,'type','string','value','east') FROM config_labels WHERE id='L'`, 409},
		{`UPDATE config_items SET payload=payload||'{"value":"west"}'::jsonb WHERE id='i'`, 409},
		{`DELETE FROM iam_memberships WHERE user_id=(SELECT id FROM iam_users WHERE username='source-editor')`, 403},
	} {
		before := count(t, h)
		p := read(t, u, in)
		tx, err := h.EnvDB().BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err = contract.LockModelWrites(t.Context(), tx); err != nil {
			t.Fatal(err)
		}
		done := make(chan int, 1)
		go func() {
			res := u.DoRaw("POST", stacks(u), submit(in, p, obj{}), nil)
			res.Body.Close()
			done <- res.StatusCode
		}()
		end := time.Now().Add(12 * time.Second)
		for {
			select {
			case code := <-done:
				t.Fatal("did not reach admission lock", code)
			default:
			}
			var waiting bool
			if err = tx.QueryRow(`SELECT EXISTS(SELECT FROM pg_locks l JOIN pg_locks b USING(locktype,database,classid,objid,objsubid)
 WHERE l.locktype='advisory' AND NOT l.granted AND b.granted AND b.pid=pg_backend_pid())`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				break
			}
			if time.Now().After(end) {
				t.Fatal("no waiter")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err = tx.Exec(tc.change); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if code := <-done; code != tc.status || count(t, h) != before {
			t.Fatal("locked admission", code)
		}
	}
	t.Log("evidence insert after preview, update and revocation while model lock held yielded 409/409/403 and zero stack, run, job, replay or success audit changes")
}

func TestStackSourcesOpenAPIPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	doc, specs := app.CollectOpenAPIWithSpecs()
	n := 0
	for _, s := range specs {
		if s.Pattern == stackparams.Route {
			n++
			if s.Method != "POST" || s.EnvParam != "project" || s.Scope != httpx.ScopeEnvironment || s.Permission != "deploy.stack:execute" || s.Idempotent || s.Request == nil || s.Response == nil {
				t.Fatal("preview route")
			}
		}
	}
	if n != 1 {
		t.Fatal("duplicate route")
	}
	for _, d := range []openapi.Document{doc, live} {
		raw, _ := json.Marshal(d.Paths[stackparams.Route]["post"])
		for _, x := range []string{"StackParameterPreviewRequest", "StackParameterPreview", "deploy.template:read", "config.item:read", "delivery.param:read"} {
			if !strings.Contains(string(raw), x) {
				t.Fatal("contract", x)
			}
		}
		raw, _ = json.Marshal(d.Paths["/environments/{project}/deploy/stacks"]["post"])
		if !bytes.Contains(raw, []byte("DeployStackCreateRequest")) || !bytes.Contains(raw, []byte(`"202"`)) {
			t.Fatal("create convention")
		}
	}
	t.Log("evidence live and offline preview POST and existing 202 stack contract, no idempotency cache on preview")
}
