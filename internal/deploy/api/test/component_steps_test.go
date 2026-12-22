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
	"hiops/internal/deploy/contract"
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

func seedComponent(t *testing.T, db *sql.DB, family, id string, doc stepMap) {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES($1,$2,$3::jsonb)`, family, id, raw)
}

func componentSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	var result string
	if err := db.QueryRow(`SELECT md5(coalesce(string_agg(family||id||payload::text,',' ORDER BY family,id),''))
 FROM deploy_templates WHERE family IN ('dp_component_t','ops_component_template_t')`).Scan(&result); err != nil {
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
	if !bytes.Equal(raw, again) || replay.ID != c.ID || c.Revision != 1 || c.ID == "" || c.Name != "双步" || c.Code != "A_100%" || c.StepCount != 2 || !c.Insertable || c.UpdatedBy == "" || c.UpdatedAt == "" {
		t.Fatal("create or replay mismatch")
	}
	var correct bool
	if err := db.QueryRow(`SELECT jsonb_typeof(payload->'steps')='array' AND payload->'steps'->1->>'stepType'='startStep'
 AND payload->'steps'->1->'dependsOn'->>0='a' AND NOT (payload ? 'content') AND NOT (payload->'steps'->0 ? 'config')
 FROM deploy_templates WHERE family='dp_component_t' AND id=$1`, c.ID).Scan(&correct); err != nil || !correct {
		t.Fatal("missing flat step storage", err)
	}
	path := base + "/" + c.ID
	componentIssue(t, h, "POST", base, exampleComponent("copy", c.Code), 409, "code")
	componentIssue(t, h, "POST", base, exampleComponent(c.Name, "newcode"), 409, "name")
	before := componentSnapshot(t, db)
	bad := exampleComponent("bad", "invalid")
	bad["steps"] = []stepMap{{"type": "sendFile", "key": "f", "config": stepMap{"hosts": []string{"n"}, "execUser": "svc", "filePath": "one", "targetPath": "relative"}}}
	bad["revision"] = 1
	componentIssue(t, h, "PUT", path, bad, 422, "steps[0].config.targetPath")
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
	missing := exampleComponent("legacy caller", "missing")
	delete(missing, "code")
	componentIssue(t, h, "POST", base, missing, 422, "code")
	componentIssue(t, h, "POST", base, stepMap{"name": "empty", "code": "empty"}, 422, "steps")
	componentIssue(t, h, "PUT", path, candidate, 422, "revision")
	if before != componentSnapshot(t, db) {
		t.Fatal("failed validation changed stored records")
	}
	var exported deployapi.ComponentArchive
	resp := h.DoRaw("GET", path+"/export", nil, nil)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") || json.NewDecoder(resp.Body).Decode(&exported) != nil {
		t.Fatal("archive response")
	}
	resp.Body.Close()
	if exported.FormatVersion != 1 || exported.Component.ID != c.ID || exported.Component.Steps[1].DependsOn[0] != "a" {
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
	// D61: the row stays under the deleted family, says who removed it when,
	// and no longer holds its name or code.
	var family, deletedBy, deletedAt string
	if err := db.QueryRow(`SELECT family, coalesce(payload->>'deletedBy',''), coalesce(payload->>'deletedAt','') FROM deploy_templates WHERE id=$1`, c.ID).Scan(&family, &deletedBy, &deletedAt); err != nil ||
		family != contract.DeletedComponentFamily || deletedBy != updated.UpdatedBy || deletedAt == "" {
		t.Fatalf("soft delete family=%q by=%q at=%q err=%v", family, deletedBy, deletedAt, err)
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
	if err := db.QueryRow(`SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND resource_id=$2 AND action LIKE 'deploy.component.%'`, h.EnvID, c.ID).Scan(&count); err != nil || count != 3 {
		t.Fatalf("audit count=%d err=%v", count, err)
	}
	t.Log("array storage, idempotent replay, 64-character limits, conflict, field locations, file import/export, revision, pagination, soft delete frees name and code, three audit events")
}

func TestD26ComponentLegacyProtectionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := componentsPath(h.EnvID)
	db := h.EnvDB()
	const yamlSteps = "steps:\n  - stepType: startStep\n    stepName: prepare\n    key: a\n  - stepType: startStep\n    stepName: done\n    dependsOn: [a]\n    disable: false\n"
	cases := []struct {
		id, typ, kind, content string
		count                  int
	}{
		{"shared", "通用", "YAML", yamlSteps, 2},
		{"json-list", httpx.LegacyComponentType, "JSON", `[{"stepType":"startStep","stepName":"hello","disable":false}]`, 1},
		{"single", "general", "JSON", `{"type":"startStep","name":"single"}`, 1},
		{"broken", "general", "YAML", "steps: [\n", 0},
		{"partial", "general", "JSON", `{"steps":[{"type":"startStep"},{"type":"unknown"}]}`, 0},
		{"bad-config", "general", "JSON", `{"steps":[{"type":"sendFile","name":"incomplete"}]}`, 0},
		{"other", "IAC", "JSON", `{"stepType":"startStep"}`, 0},
		{"document", "通用", "YAML", "kind: ConfigMap\nmetadata: {}\n", 0},
		{"many", "通用", "YAML", "stepType: startStep\n---\nstepType: startStep\n", 0},
		{"alias", "通用", "YAML", "steps: [&first {stepType: startStep}, *first]", 0},
		{"dup", "通用", "JSON", `{"stepType":"updateConfig","stepType":"startStep"}`, 0},
		{"secret", "通用", "JSON", `{"stepType":"sqlTool","password":"fixture-sensitive"}`, 0},
		{"escaped", "通用", "JSON", `{"stepType":"startStep","pass\u0077ord":"fixture-sensitive"}`, 0},
	}
	for _, x := range cases {
		seedComponent(t, db, contract.ComponentTemplateFamily, x.id, stepMap{"id": x.id, "name": "old " + x.id, "code": "old-" + x.id, "type": x.typ, "contentType": x.kind, "content": x.content, "group": "group", "desc": "desc", "lastUpdatedBy": "prior"})
	}
	seedComponent(t, db, "dp_component_t", "shared", stepMap{"name": "prior array", "steps": []stepMap{{"type": "startStep", "name": "go"}}})
	seedComponent(t, db, "dp_component_t", "foreign", stepMap{"name": "wrong owner", "appId": "different", "steps": []stepMap{{"type": "startStep"}}})
	before := componentSnapshot(t, db)
	var list deployapi.ComponentList
	raw := componentReply(t, h, "GET", base, nil, 200, &list)
	if list.Total != len(cases)+1 || bytes.Contains(raw, []byte("legacySource")) || bytes.Contains(raw, []byte("fixture-sensitive")) {
		t.Fatal("legacy list scope or source exposed")
	}
	byCode := map[string]deployapi.ComponentRecord{}
	for _, it := range list.Items {
		byCode[it.Code] = it
	}
	for _, x := range cases {
		old := byCode["old-"+x.id]
		if old.ID == "" || old.ID == x.id || old.StepCount != x.count || old.Insertable != (x.count > 0) || old.Category != "group" || old.Description != "desc" || old.UpdatedBy != "prior" {
			t.Fatalf("bad projection %s count=%d", x.id, old.StepCount)
		}
		path := base + "/" + old.ID
		var detail deployapi.ComponentRecord
		componentReply(t, h, "GET", path, nil, 200, &detail)
		var archive deployapi.ComponentArchive
		raw := componentReply(t, h, "GET", path+"/export", nil, 200, &archive)
		if detail.LegacySource == nil || archive.Component.LegacySource == nil || detail.LegacySource.ContentType != x.kind || bytes.Contains(raw, []byte("fixture-sensitive")) {
			t.Fatal("source or redaction", x.id)
		}
		if x.id == "secret" || x.id == "escaped" {
			if !detail.LegacySource.Redacted || detail.LegacySource.Content != "" {
				t.Fatal("legacy secret exposed")
			}
		} else if detail.LegacySource.Content != x.content || archive.Component.LegacySource.Content != x.content {
			t.Fatal("original not preserved", x.id)
		}
		if x.count == 0 {
			if !detail.Disabled || !detail.ReadOnly || detail.DisabledReason == "" || len(detail.Steps) > 0 {
				t.Fatal("partial steps exposed", x.id)
			}
			body := exampleComponent("overwrite", "blocked")
			body["revision"] = 1
			componentIssue(t, h, "PUT", path, body, 409, "steps")
			componentIssue(t, h, "DELETE", path, nil, 409, "steps")
			componentIssue(t, h, "POST", path+"/expand", stepMap{"revision": 1}, 409, "steps")
			componentIssue(t, h, "POST", base+"/import", archive, 409, "steps")
		}
	}
	componentReply(t, h, "GET", base+"?usableOnly=true", nil, 200, &list)
	if list.Total != 4 {
		t.Fatalf("insertable total=%d", list.Total)
	}
	componentReply(t, h, "GET", base+"/foreign", nil, 404, nil)
	if componentSnapshot(t, db) != before {
		t.Fatal("legacy reads or failed requests changed originals")
	}
	old := byCode["old-shared"]
	componentIssue(t, h, "POST", base, exampleComponent("duplicate", old.Code), 409, "code")
	componentIssue(t, h, "POST", base, exampleComponent(old.Name, "other"), 409, "name")
	old.Description = "converted"
	var edited deployapi.ComponentRecord
	componentReply(t, h, "PUT", base+"/"+old.ID, old, 200, &edited)
	if edited.Revision != 2 || edited.LegacySource == nil || edited.LegacySource.Content != yamlSteps || edited.ID != old.ID {
		t.Fatal("lost legacy source on edit")
	}
	var correct bool
	if err := db.QueryRow(`SELECT payload->'originalPayload'->>'content'=$1 AND jsonb_array_length(payload->'steps')=2 AND NOT payload ? 'content' FROM deploy_templates WHERE family='ops_component_template_t' AND id='shared'`, yamlSteps).Scan(&correct); err != nil || !correct {
		t.Fatal("first edit not persisted as steps", err)
	}
	native := byCode[""]
	if native.ID != "shared" || native.Revision != 1 || native.ReadOnly {
		t.Fatal("native identity or default revision")
	}
	native.Code = "filled"
	componentReply(t, h, "PUT", base+"/shared", native, 200, &edited)
	if edited.ID != "shared" || edited.Revision != 2 {
		t.Fatal("missing code upgrade failed")
	}
	componentReply(t, h, "DELETE", base+"/shared", nil, 200, nil)
	componentReply(t, h, "GET", base+"/"+old.ID, nil, 200, &edited)
	if edited.Name != old.Name || edited.LegacySource.Content != yamlSteps {
		t.Fatal("ID collision affected old source")
	}
	t.Log("native and old IDs disambiguated, 3 JSON/YAML conversions, 10 protected cases, all reads and blocked writes preserve originals, native missing-code edit and explicit legacy conversion")
}

func TestD26ComponentExpansionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := componentsPath(h.EnvID)
	templates := strings.TrimSuffix(base, "components") + "templates"
	in := exampleComponent("Origin", "snapshot")
	registerAvailabilityDatabase(t, h, h.EnvID)
	in["steps"] = []stepMap{
		{"type": "startStep", "key": "a", "name": "first"},
		{"type": "script", "key": "b", "name": "disabled", "disable": true, "dependsOn": []string{"a"}, "config": stepMap{"note": "retained"}},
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
		if len(exp.Steps) != 3 || !exp.Steps[1].Disable {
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
	componentReply(t, h, "POST", templates, deployapi.TemplateRecord{Name: "owner", Steps: steps}, 201, &tpl)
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
	base := "/environments/{project}/deploy/components"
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
	componentReply(t, h, "DELETE", base+"/"+other.ID, nil, 404, nil)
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
	for _, suffix := range []string{"", "/" + local.ID, "/" + local.ID + "/export"} {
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

func TestD26ComponentLocksAndOldEntryPostgres(t *testing.T) {
	h := sampleproduct.NewPreviousClusterHarness(t, 0)
	// The harness selects its generated environment for the legacy session too.
	db := h.EnvDB()
	base := componentsPath(h.EnvID)
	legacy := contract.ComponentTemplatePrefix
	oldDoc := func(name, code string) stepMap {
		return stepMap{"name": name, "code": code, "type": contract.ComponentTypeGeneral, "contentType": "JSON", "content": `{"stepType":"startStep","stepName":"old start"}`}
	}
	var created struct{ Code, Data string }
	componentReply(t, h, "POST", legacy+"/save", oldDoc("prior", "prior-code"), 200, &created)
	if created.Code != "200" {
		t.Fatal("legacy save rejected")
	}
	var list deployapi.ComponentList
	componentReply(t, h, "GET", base+"?q=prior-code", nil, 200, &list)
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].Revision != 1 {
		t.Fatal("old entry missing in native list")
	}
	edit := oldDoc("next", "prior-code")
	edit["id"] = created.Data
	var reply struct{ Code string }
	componentReply(t, h, "POST", legacy+"/update", edit, 200, &reply)
	if reply.Code != "200" {
		t.Fatal("legacy edit failed")
	}
	path := base + "/" + list.Items[0].ID
	componentIssue(t, h, "PUT", path, list.Items[0], 409, "revision")
	var latest deployapi.ComponentRecord
	componentReply(t, h, "GET", path, nil, 200, &latest)
	if latest.Revision != 2 || latest.Name != "next" {
		t.Fatal("legacy edit stale revision")
	}
	componentReply(t, h, "PUT", path, latest, 200, &latest)
	componentReply(t, h, "POST", legacy+"/update", edit, 200, &reply)
	if reply.Code == "200" {
		t.Fatal("old update replaced converted component")
	}
	componentReply(t, h, "DELETE", legacy+"/delete/"+created.Data, nil, 200, &reply)
	if reply.Code == "200" {
		t.Fatal("old delete removed converted component")
	}
	// D61: the legacy delete keeps the row under its deleted family too.
	componentReply(t, h, "POST", legacy+"/save", oldDoc("gone", "gone-code"), 200, &created)
	componentReply(t, h, "DELETE", legacy+"/delete/"+created.Data, nil, 200, &reply)
	var family, deletedBy, deletedAt string
	if err := db.QueryRow(`SELECT family, coalesce(payload->>'deletedBy',''), coalesce(payload->>'deletedAt','') FROM deploy_templates WHERE id=$1`, created.Data).Scan(&family, &deletedBy, &deletedAt); err != nil ||
		reply.Code != "200" || family != contract.DeletedComponentTemplateFamily || deletedBy == "" || deletedAt == "" {
		t.Fatalf("legacy soft delete code=%s family=%q by=%q at=%q err=%v", reply.Code, family, deletedBy, deletedAt, err)
	}
	componentReply(t, h, "GET", base+"?q=gone-code", nil, 200, &list)
	componentReply(t, h, "POST", legacy+"/save", oldDoc("gone", "gone-code"), 200, &created)
	if list.Total != 0 || created.Code != "200" {
		t.Fatal("deleted legacy component still listed or holds its code")
	}
	var newRec deployapi.ComponentRecord
	componentReply(t, h, "POST", base, exampleComponent("native", "native-code"), 201, &newRec)
	componentReply(t, h, "POST", legacy+"/save", oldDoc("other", "native-code"), 200, &reply)
	if reply.Code == "200" {
		t.Fatal("legacy save reused current code")
	}
	var imported struct {
		Data struct{ Imported, Updated, Failed int }
	}
	componentReply(t, h, "POST", legacy+"/import", []stepMap{oldDoc("other", "native-code"), oldDoc("native", "other-code")}, 200, &imported)
	if imported.Data.Failed != 2 || imported.Data.Imported+imported.Data.Updated != 0 {
		t.Fatal("legacy import reused code or name")
	}
	// Contend for the same namespace from both HTTP protocols.
	type result struct {
		status int
		code   string
	}
	both := func(a, b func() result) (result, result) {
		gate := make(chan struct{})
		out := make(chan result, 2)
		for _, f := range []func() result{a, b} {
			go func() { <-gate; out <- f() }()
		}
		close(gate)
		return <-out, <-out
	}
	post := func(method, path string, data stepMap) func() result {
		return func() result {
			resp := h.DoRaw(method, path, data, nil)
			defer resp.Body.Close()
			var data struct{ Code string }
			_ = json.NewDecoder(resp.Body).Decode(&data)
			return result{resp.StatusCode, data.Code}
		}
	}
	first, second := both(post("POST", base, exampleComponent("one", "concurrent")), post("POST", legacy+"/save", oldDoc("two", "concurrent")))
	wins := 0
	for _, r := range []result{first, second} {
		if r.status == 201 || r.status == 200 && r.code == "200" {
			wins++
		} else if r.status != 409 && !(r.status == 200 && r.code == "201") {
			t.Fatalf("unexpected response %v", r)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM deploy_templates WHERE family IN ('dp_component_t','ops_component_template_t') AND payload->>'code'='concurrent'`).Scan(&n); err != nil || n != 1 || wins != 1 {
		t.Fatalf("two protocols winners=%d persisted=%d err=%v", wins, n, err)
	}
	a, b := exampleComponent("same-A", "native-code"), exampleComponent("same-B", "native-code")
	a["revision"], b["revision"] = 1, 1
	update := base + "/" + newRec.ID
	x, y := both(post("PUT", update, a), post("PUT", update, b))
	if !(x.status == 200 && y.status == 409 || x.status == 409 && y.status == 200) {
		t.Fatalf("concurrent edits=%v %v", x, y)
	}
	componentReply(t, h, "GET", update, nil, 200, &latest)
	if latest.Revision != 2 {
		t.Fatal("wrong revision after race")
	}
	t.Log("legacy write vs current create produces one row; update and import guard new namespace; stale revisions 409; converted source protected; concurrent PUTs 200 and 409")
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
	writeFixture(t, h.DB, `UPDATE env_database_connections SET name='another' WHERE env_id=$1 AND name='本地测试库'`, h.EnvID)
	// A dangling reference must be repairable, but cannot be expanded.
	var get deployapi.ComponentRecord
	componentReply(t, h, "GET", path, nil, 200, &get)
	if get.ReadOnly || get.StepCount != 1 {
		t.Fatal("lost editable steps")
	}
	componentIssue(t, h, "POST", path+"/expand", stepMap{"revision": 1}, 422, "steps[0].config.connectionRef")
	componentIssue(t, h, "PUT", path, get, 422, "steps[0].config.connectionRef")
	get.Steps[0].Config["connectionRef"] = "another"
	componentReply(t, h, "PUT", path, get, 200, &get)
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
		{"PUT", path, get}, {"DELETE", path + "?revision=2", nil},
	} {
		raw := componentReply(t, h, tc.method, tc.path, tc.body, 500, nil)
		if bytes.Contains(raw, []byte("fixture audit failure")) || componentSnapshot(t, db) != before {
			t.Fatal("audit failure leaked or committed")
		}
	}
	t.Log("stale SQL reference blocks edit/expand until repaired; audit failures return generic 500 and roll back all three mutations")
}
