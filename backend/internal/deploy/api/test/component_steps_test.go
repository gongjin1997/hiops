package api_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"testing"

	"hiops/internal/app"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func componentsPath(env string) string { return "/api/v1/environments/" + env + "/deploy/components" }

func exampleComponent(name, code string) stepMap {
	return stepMap{"name": name, "code": code, "category": "local", "description": "sample", "steps": []stepMap{
		{"type": "startStep", "name": "one", "key": "a"},
		{"type": "startStep", "name": "two", "key": "b", "dependsOn": []string{"a"}},
	}}
}

func componentReply(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, in any, status int, out any, headers ...map[string]string) []byte {
	t.Helper()
	var extra map[string]string
	if len(headers) > 0 {
		extra = headers[0]
	}
	res := h.DoRaw(method, path, in, extra)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status {
		t.Fatalf("%s %s status %d want %d, read error %v", method, path, res.StatusCode, status, err)
	}
	if out != nil {
		if err = json.Unmarshal(raw, out); err != nil {
			t.Fatal("component response", err)
		}
	}
	return raw
}

func componentIssue(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, in any, status int, field string) {
	t.Helper()
	var e httpx.ErrorEnvelope
	raw := componentReply(t, h, method, path, in, status, &e)
	var errEnv apiErrorEnvelope
	if json.Unmarshal(raw, &errEnv) != nil || !hasFieldError(errEnv.Error.Details.Fields, field) || e.Error.Code != httpx.DefaultErrorCode(status) {
		t.Fatalf("%s expected %d at %s, got %s %v", path, status, field, e.Error.Code, errEnv.Error.Details.Fields)
	}
}

func componentSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	var result string
	if err := db.QueryRow(`SELECT coalesce(jsonb_agg(c ORDER BY seq)::text,'') FROM deploy_components c`).Scan(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestD26ComponentArrayLifecyclePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := componentsPath(h.EnvID)
	db := h.EnvDB()
	candidate := exampleComponent("  双步  ", "  A_100%  ")
	key := map[string]string{httpx.IdempotencyKeyHeader: store.UID()}
	var c, replay deployapi.ComponentRecord
	raw := componentReply(t, h, "POST", base, candidate, 201, &c, key)
	again := componentReply(t, h, "POST", base, candidate, 201, &replay, key)
	if !bytes.Equal(raw, again) || replay.ID != c.ID || c.Revision != 1 || c.ID == "" || c.Name != "双步" || c.Code != "A_100%" || len(c.Steps) != 2 || c.Disabled || c.UpdatedBy == "" || c.UpdatedAt.IsZero() {
		t.Fatal("create or replay mismatch")
	}
	var correct bool
	if err := db.QueryRow(`SELECT steps->1->>'type'='startStep' AND steps->1->'dependsOn'->>0='a'
 FROM deploy_components WHERE id=$1`, c.ID).Scan(&correct); err != nil || !correct {
		t.Fatal("missing canonical component steps", err)
	}
	path := base + "/" + c.ID
	componentIssue(t, h, "POST", base, exampleComponent("copy", c.Code), 409, "code")
	componentIssue(t, h, "POST", base, exampleComponent(c.Name, "newcode"), 409, "name")
	before := componentSnapshot(t, db)
	bad := exampleComponent("bad", "invalid")
	bad["steps"] = []stepMap{{"type": "sendFile", "key": "f", "config": stepMap{"hosts": []string{"n"}, "execUser": "svc", "filePath": "one", "targetPath": "relative"}}}
	bad["revision"] = 1
	componentIssue(t, h, "PUT", path, bad, 422, "steps[0].config.targetPath")
	delete(bad, "revision")
	componentIssue(t, h, "POST", base+"/import", stepMap{"formatVersion": 1, "component": bad}, 422, "steps[0].config.targetPath")
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"name", "  "}, {"code", " "}, {"code", strings.Repeat("甲", 65)}, {"name", strings.Repeat("乙", 65)},
		{"steps", []stepMap{}}, {"category", strings.Repeat("类", 65)}, {"disabled", "false"},
	} {
		in := exampleComponent("try", "test")
		in[tc.key] = tc.value
		componentIssue(t, h, "POST", base, in, 422, tc.key)
	}
	missing := exampleComponent("missing code", "missing")
	delete(missing, "code")
	componentIssue(t, h, "POST", base, missing, 422, "code")
	componentIssue(t, h, "POST", base, stepMap{"name": "empty", "code": "empty"}, 422, "steps")
	componentIssue(t, h, "PUT", path, candidate, 422, "revision")
	if before != componentSnapshot(t, db) {
		t.Fatal("failed validation changed stored records")
	}
	var exported deployapi.ComponentArchive
	resp := h.DoRaw("GET", path+"/export?revision=1", nil, nil)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") || json.NewDecoder(resp.Body).Decode(&exported) != nil {
		t.Fatal("archive response")
	}
	resp.Body.Close()
	if exported.FormatVersion != 1 || exported.Component.Code != c.Code || exported.Component.Steps[1].DependsOn[0] != "a" {
		t.Fatal("lost data in export")
	}
	componentIssue(t, h, "POST", base+"/import", exported, 409, "code")
	exported.Component.Name, exported.Component.Code = "new", "other"
	var copied deployapi.ComponentRecord
	componentReply(t, h, "POST", base+"/import", exported, 201, &copied)
	if copied.ID == c.ID || copied.Revision != 1 || len(copied.Steps) != 2 {
		t.Fatal("import overwrote source")
	}
	candidate["revision"] = 1
	candidate["description"] = "roundtrip"
	var updated deployapi.ComponentRecord
	componentReply(t, h, "PUT", path, candidate, 200, &updated)
	if updated.Revision != 2 || updated.Description != "roundtrip" {
		t.Fatal("revision did not advance")
	}
	componentIssue(t, h, "PUT", path, candidate, 409, "revision")
	componentIssue(t, h, "DELETE", path+"?revision=1", nil, 409, "revision")
	componentIssue(t, h, "POST", path+"/expand", stepMap{"revision": 1}, 409, "revision")
	var list deployapi.ComponentList
	componentReply(t, h, "GET", base+"?q="+url.QueryEscape("a_100%"), nil, 200, &list)
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].ID != c.ID {
		t.Fatal("literal search")
	}
	componentReply(t, h, "GET", base+"?page=2&pageSize=1", nil, 200, &list)
	if list.Total != 2 || len(list.Items) != 1 || list.Items[0].ID != c.ID {
		t.Fatal("unstable paging")
	}
	componentReply(t, h, "DELETE", path+"?revision=2", nil, 200, nil)
	componentReply(t, h, "GET", path, nil, 404, nil)
	// D61 保留删除人和删除时间，名称与编码可以重新使用。
	var deletedBy string
	var deletedAt bool
	if err := db.QueryRow(`SELECT deleted_by,deleted_at IS NOT NULL FROM deploy_components WHERE id=$1`, c.ID).Scan(&deletedBy, &deletedAt); err != nil || deletedBy != updated.UpdatedBy || !deletedAt {
		t.Fatalf("soft delete by=%q at=%t err=%v", deletedBy, deletedAt, err)
	}
	componentReply(t, h, "GET", base, nil, 200, &list)
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].ID != copied.ID {
		t.Fatal("deleted component still listed")
	}
	var reused deployapi.ComponentRecord
	componentReply(t, h, "POST", base, exampleComponent(c.Name, c.Code), 201, &reused)
	if reused.ID == c.ID || reused.Revision != 1 {
		t.Fatal("deleted component blocked its name and code")
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND resource_id=$2 AND action LIKE 'deploy.component.%'`, h.EnvID, c.ID).Scan(&count); err != nil || count != 3 {
		t.Fatalf("audit count=%d err=%v", count, err)
	}
	t.Log("array storage, idempotent replay, 64-character limits, conflict, field locations, file import/export, revision, pagination, soft delete frees name and code, three audit events")
}

func TestComponentActiveCatalogAndArchivePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := componentsPath(h.EnvID)
	var kept deployapi.ComponentRecord
	componentReply(t, h, "POST", base, exampleComponent("在用", "active"), 201, &kept)
	for _, name := range []string{"later", "latest"} {
		body := exampleComponent(name, name)
		body["disabled"] = true
		componentReply(t, h, "POST", base, body, 201, nil)
	}
	var page deployapi.ComponentList
	raw := componentReply(t, h, "GET", base+"?usableOnly=true&pageSize=1", nil, 200, &page)
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != kept.ID || !slices.Equal(page.Items[0].StepNames, []string{"one", "two"}) ||
		bytes.Contains(raw, []byte(`"steps"`)) || bytes.Contains(raw, []byte(`"config"`)) {
		t.Fatalf("expected one active summary without step payload: %s", raw)
	}
	componentReply(t, h, "GET", base+"?page=5&pageSize=1", nil, 200, &page)
	if page.Total != 3 || len(page.Items) != 0 {
		t.Fatalf("last page: %+v", page)
	}
	path := base + "/" + kept.ID
	for _, query := range []string{"", "?revision=1&revision=1", "?revision=0"} {
		componentIssue(t, h, "GET", path+"/export"+query, nil, 422, "revision")
	}
	componentIssue(t, h, "GET", path+"/export?revision=2", nil, 409, "revision")
	doc := exampleComponent("保留长编号", "number")
	steps := doc["steps"].([]stepMap)
	steps[0]["stepId"] = json.Number("9007199254740993")
	archiveBody := stepMap{"formatVersion": 1, "component": doc}
	componentIssue(t, h, "POST", base+"/import", archiveBody, 422, "steps[0].stepId")
	delete(steps[0], "stepId")
	const key = "9007199254740993"
	steps[0]["key"] = key
	steps[1]["dependsOn"] = []string{key}
	var imported deployapi.ComponentRecord
	componentReply(t, h, "POST", base+"/import", archiveBody, 201, &imported)
	archive := componentReply(t, h, "GET", base+"/"+imported.ID+"/export?revision=1", nil, 200, nil)
	if !bytes.Contains(archive, []byte(`"key":"9007199254740993"`)) || !bytes.Contains(archive, []byte(`"dependsOn":["9007199254740993"]`)) {
		t.Fatalf("导入后步骤编号变化 %s", archive)
	}
	componentIssue(t, h, "DELETE", path, nil, 422, "revision")
	componentIssue(t, h, "DELETE", path+"?revision=1&revision=1", nil, 422, "revision")
	for _, field := range []string{"content", "originalPayload", "revision", "id", "updatedBy"} {
		body := exampleComponent("bad", "bad")
		body[field] = "not allowed"
		componentIssue(t, h, "POST", base+"/import", stepMap{"formatVersion": 1, "component": body}, 422, "component")
	}
	componentIssue(t, h, "POST", base+"/import", stepMap{"formatVersion": 2, "component": exampleComponent("bad", "bad")}, 422, "component")
	var same deployapi.ComponentRecord
	componentReply(t, h, "GET", path, nil, 200, &same)
	if same.Revision != 1 {
		t.Fatal("rejected import or delete changed original component")
	}
}

func TestComponentStoredStepFieldsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := componentsPath(h.EnvID)
	var comp deployapi.ComponentRecord
	componentReply(t, h, "POST", base, exampleComponent("Stored", "stored"), 201, &comp)
	path := base + "/" + comp.ID
	writeFixture(t, h.EnvDB(), `UPDATE deploy_components SET steps='[{"type":"startStep","key":"a","name":"step","config":{"removed":"obsolete-marker"}}]'::jsonb WHERE id=$1`, comp.ID)
	for _, suffix := range []string{"", "/export?revision=1"} {
		raw := componentReply(t, h, "GET", path+suffix, nil, 200, nil)
		if strings.Contains(string(raw), "obsolete-marker") || strings.Contains(string(raw), "removed") {
			t.Errorf("returned undeclared input for %q", suffix)
		}
	}
	componentIssue(t, h, "POST", path+"/expand", stepMap{"revision": 1}, 422, "steps[0].config.removed")
}

func TestD26ComponentExpansionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := componentsPath(h.EnvID)
	templates := strings.TrimSuffix(base, "components") + "templates"
	in := exampleComponent("Origin", "snapshot")
	registerAvailabilityDatabase(t, h, h.EnvID)
	in["steps"] = []stepMap{
		{"type": "startStep", "key": "a", "name": "first"},
		{"type": "script", "key": "b", "name": "disabled", "disable": true, "dependsOn": []string{"a"}, "config": stepMap{"scriptName": "retained"}},
		{"type": "sqlTool", "key": "c", "name": "db", "dependsOn": []string{"b"}, "config": stepMap{"connectionRef": "本地测试库", "sqlContent": "SELECT 1", "forceExecute": false}},
	}
	var comp deployapi.ComponentRecord
	componentReply(t, h, "POST", base, in, 201, &comp)
	path := base + "/" + comp.ID
	steps := []deployapi.TemplateStep{{Type: "startStep", Key: "a", Name: "existing"}, {Type: "startStep", Key: "b", Name: "existing2"}}
	seen := map[string]bool{"a": true, "b": true, "c": true}
	for n := 0; n < 2; n++ {
		var exp deployapi.ComponentExpansion
		componentReply(t, h, "POST", path+"/expand", stepMap{"revision": 1}, 200, &exp)
		if len(exp.Steps) != 3 || !exp.Steps[1].Disable || exp.Steps[1].Config["scriptName"] != "retained" {
			t.Fatal("disabled child lost")
		}
		for i, step := range exp.Steps {
			if step.Key == "" || seen[step.Key] || step.SourceComponent == nil || step.SourceComponent.ID != comp.ID || step.SourceComponent.Revision != 1 || step.SourceComponent.Name != "Origin" {
				t.Fatal("keys or provenance")
			}
			if i > 0 && !slices.Equal(step.DependsOn, []string{exp.Steps[i-1].Key}) {
				t.Fatal("dependency escaped copy")
			}
			seen[step.Key] = true
		}
		if n == 0 {
			exp.Steps[0].Name = "edit copy"
		}
		steps = append(steps, exp.Steps...)
	}
	componentIssue(t, h, "POST", base, stepMap{"name": "nested", "code": "recursive", "steps": steps}, 422, "steps[2].sourceComponent")
	var tpl deployapi.TemplateRecord
	componentReply(t, h, "POST", templates, deployapi.DeployTemplateCreateRequest{Name: "owner", Steps: steps}, 201, &tpl)
	in["revision"] = 1
	in["name"] = "Edited source"
	in["disabled"] = true
	componentReply(t, h, "PUT", path, in, 200, nil)
	componentIssue(t, h, "POST", path+"/expand", stepMap{"revision": 2}, 409, "steps")
	componentReply(t, h, "DELETE", path+"?revision=2", nil, 200, nil)
	var archive json.RawMessage
	componentReply(t, h, "GET", templates+"/"+tpl.ID+"/export", nil, 200, &archive)
	var imported deployapi.TemplateRecord
	componentReply(t, h, "POST", templates+"/import", archive, 201, &imported)
	var got deployapi.TemplateRecord
	componentReply(t, h, "GET", templates+"/"+imported.ID, nil, 200, &got)
	if len(got.Steps) != 8 || got.Steps[2].Name != "edit copy" || got.Steps[5].Name != "first" {
		t.Fatal("copies no longer independent")
	}
	for i, st := range got.Steps[2:] {
		if st.Key != steps[i+2].Key || !slices.Equal(st.DependsOn, steps[i+2].DependsOn) || st.SourceComponent == nil || st.SourceComponent.Revision != 1 || st.SourceComponent.Name != "Origin" || st.Config["sourceComponent"] != nil {
			t.Fatal("snapshot or SQL input changed")
		}
	}
	t.Log("two insertions preserve original keys a,b, isolate all 6 new keys and dependencies, retain disabled child and SQL provenance after edit, disable, deletion and template reimport")
}

func TestD26ComponentOpenAPI(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	base := "/environments/{environment}/deploy/components"
	for _, op := range []struct{ method, suffix, permission, status string }{
		{"get", "", "deploy.template:read", "200"}, {"get", "/{id}", "deploy.template:read", "200"}, {"get", "/{id}/export", "deploy.template:read", "200"},
		{"post", "", "deploy.component:write", "201"}, {"post", "/import", "deploy.component:write", "201"}, {"put", "/{id}", "deploy.component:write", "200"},
		{"delete", "/{id}", "deploy.component:write", "200"}, {"post", "/{id}/expand", "deploy.template:write", "200"},
	} {
		v, _ := doc.Paths[base+op.suffix][op.method].(map[string]any)
		res, _ := v["responses"].(map[string]any)
		if v["x-hiops-scope"] != "environment" || fmt.Sprint(v["x-hiops-permissions"]) != "["+op.permission+"]" || res[op.status] == nil {
			t.Fatal("incorrect component operation", op)
		}
	}
}

func TestD26ComponentPermissionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := componentsPath(h.EnvID)
	in := exampleComponent("same", "both")
	var local, other deployapi.ComponentRecord
	componentReply(t, h, "POST", base, in, 201, &local)
	componentReply(t, h, "POST", componentsPath("main"), in, 201, &other)
	componentReply(t, h, "GET", base+"/"+other.ID, nil, 404, nil)
	componentReply(t, h, "DELETE", base+"/"+other.ID+"?revision=1", nil, 404, nil)
	componentReply(t, h, "GET", componentsPath("main")+"/"+other.ID, nil, 200, nil)
	var person struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", map[string]string{"username": "component-member", "name": "reader"}, 201, &person)
	member := *h
	member.AdminCookie, member.CSRFCookie = nil, nil
	componentReply(t, &member, "GET", base, nil, 401, nil)
	set := func(level string) {
		h.API("PUT", "/api/v1/system/environments/"+h.EnvID+"/members/"+person.Account.ID, map[string]string{"level": level}, 200, nil)
	}
	set("read")
	login := func(pass string) {
		member.AdminCookie, member.CSRFCookie = nil, nil
		res := member.DoRaw("POST", "/api/v1/login", map[string]string{"username": "component-member", "password": pass}, nil)
		defer res.Body.Close()
		for _, cookie := range res.Cookies() {
			switch cookie.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = cookie
			case httpx.CSRFCookieName:
				member.CSRFCookie = cookie
			}
		}
		if res.StatusCode != 200 || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatal("test login failed")
		}
	}
	login(person.TemporaryPassword)
	pass := "Member9!" + store.UID()[:16]
	member.API("POST", "/api/v1/me/password", map[string]string{"current": person.TemporaryPassword, "new": pass}, 200, nil)
	login(pass)
	db := h.EnvDB()
	before := componentSnapshot(t, db)
	path := base + "/" + local.ID
	for _, suffix := range []string{"", "/" + local.ID, "/" + local.ID + "/export?revision=1"} {
		componentReply(t, &member, "GET", base+suffix, nil, 200, nil)
	}
	componentReply(t, &member, "GET", componentsPath("main")+"/"+other.ID+"/export", nil, 404, nil)
	componentReply(t, &member, "POST", base, in, 403, nil)
	componentReply(t, &member, "POST", base+"/import", stepMap{}, 403, nil)
	componentReply(t, &member, "POST", path+"/expand", stepMap{"revision": 1}, 403, nil)
	componentReply(t, &member, "PUT", path, in, 403, nil)
	componentReply(t, &member, "DELETE", path, nil, 403, nil)
	if componentSnapshot(t, db) != before {
		t.Fatal("reader wrote a row")
	}
	set("operate")
	var changed deployapi.ComponentRecord
	in["revision"] = 1
	componentReply(t, &member, "PUT", path, in, 200, &changed)
	if changed.UpdatedBy != person.Account.ID || changed.Revision != 2 {
		t.Fatal("attribution or revision mismatch")
	}
	componentReply(t, &member, "POST", path+"/expand", stepMap{"revision": 2}, 200, nil)
	h.API("DELETE", "/api/v1/system/environments/"+h.EnvID+"/members/"+person.Account.ID, nil, 200, nil)
	componentReply(t, &member, "GET", path, nil, 404, nil)
	componentReply(t, &member, "POST", path+"/expand", stepMap{"revision": 2}, 404, nil)
	componentReply(t, &member, "DELETE", path, nil, 404, nil)
	t.Log("same codes in separate environments, other ID 404, anonymous 401, read list/detail/export 200, 5 rejected writes 403, operator update and expansion allowed, revocation 404")
}

func TestD26ComponentConcurrentWritesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := componentsPath(h.EnvID)
	both := func(method, path string, x, y stepMap) (int, int) {
		out := make(chan int, 2)
		for _, body := range []stepMap{x, y} {
			go func() {
				resp := h.DoRaw(method, path, body, nil)
				resp.Body.Close()
				out <- resp.StatusCode
			}()
		}
		return <-out, <-out
	}
	x, y := both("POST", base, exampleComponent("one", "concurrent"), exampleComponent("two", "concurrent"))
	var n int
	if err := h.EnvDB().QueryRow(`SELECT count(*) FROM deploy_components WHERE code='concurrent'`).Scan(&n); err != nil || n != 1 || min(x, y) != 201 || max(x, y) != 409 {
		t.Fatalf("two creates with one code: HTTP %d and %d, rows=%d err=%v", x, y, n, err)
	}
	var latest deployapi.ComponentRecord
	componentReply(t, h, "POST", base, exampleComponent("native", "native-code"), 201, &latest)
	a, b := exampleComponent("same-A", "native-code"), exampleComponent("same-B", "native-code")
	a["revision"], b["revision"] = 1, 1
	path := base + "/" + latest.ID
	if x, y = both("PUT", path, a, b); min(x, y) != 200 || max(x, y) != 409 {
		t.Fatalf("two edits of one revision: HTTP %d and %d", x, y)
	}
	componentReply(t, h, "GET", path, nil, 200, &latest)
	if latest.Revision != 2 {
		t.Fatalf("revision after the race: %d", latest.Revision)
	}
}

func TestD26ComponentAuditRollbackAndBindingPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	base := componentsPath(h.EnvID)
	registerAvailabilityDatabase(t, h, h.EnvID)
	var comp deployapi.ComponentRecord
	input := exampleComponent("live", "live")
	input["steps"] = []stepMap{{"name": "db", "type": "sqlTool", "config": stepMap{"connectionRef": "本地测试库", "sqlContent": "SELECT 1"}}}
	componentReply(t, h, "POST", base, input, 201, &comp)
	path := base + "/" + comp.ID
	writeFixture(t, h.DB, `UPDATE env_database_connections SET name='another' WHERE environment_id=$1 AND name='本地测试库'`, h.EnvID)
	// A dangling reference must be repairable, but cannot be expanded.
	var get deployapi.ComponentRecord
	componentReply(t, h, "GET", path, nil, 200, &get)
	if len(get.Steps) != 1 {
		t.Fatal("lost editable steps")
	}
	componentIssue(t, h, "POST", path+"/expand", stepMap{"revision": 1}, 422, "steps[0].config.connectionRef")
	edit := func() deployapi.ComponentUpdate {
		return deployapi.ComponentUpdate{ComponentInput: get.ComponentInput, ComponentVersion: get.ComponentVersion}
	}
	componentIssue(t, h, "PUT", path, edit(), 422, "steps[0].config.connectionRef")
	get.Steps[0].Config["connectionRef"] = "another"
	componentReply(t, h, "PUT", path, edit(), 200, &get)
	componentReply(t, h, "POST", path+"/expand", stepMap{"revision": 2}, 200, nil)
	// Fail the audit insert in this one isolated environment. No deployment
	// document may be committed without its corresponding audit event.
	writeFixture(t, db, `CREATE FUNCTION stop_component_audit() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'fixture audit failure'; END $$;
 CREATE TRIGGER stop_component_audit BEFORE INSERT ON audit_env_events
 FOR EACH ROW WHEN (NEW.action LIKE 'deploy.component.%') EXECUTE FUNCTION stop_component_audit()`)
	before := componentSnapshot(t, db)
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"POST", base, exampleComponent("rollback", "rollback")},
		{"PUT", path, edit()}, {"DELETE", path + "?revision=2", nil},
	} {
		raw := componentReply(t, h, tc.method, tc.path, tc.body, 500, nil)
		if bytes.Contains(raw, []byte("fixture audit failure")) || componentSnapshot(t, db) != before {
			t.Fatal("audit failure leaked or committed")
		}
	}
	t.Log("stale SQL reference blocks edit/expand until repaired; audit failures return generic 500 and roll back all three mutations")
}
