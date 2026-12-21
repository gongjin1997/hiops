package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/model"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type versionView struct {
	ID, Name, Version, Revision, Description, SourceVersionID, UpdatedBy string
	ReadOnly, Current                                                    bool
	DeployCount, StepCount                                               int
	RunGroups                                                            []struct{ ID, Version string }
	Steps                                                                []struct{ Name, Key string }
	Parameters                                                           []struct{ Key, DefaultValue string }
}
type versionStack struct {
	ID, ExecutionRunID, TemplateVersion, TemplateRevision, TemplateName string
	Members                                                             []struct{ Key, TemplateID, TemplateVersion, TemplateRevision string }
	Run                                                                 struct{ Steps []struct{ StepKey string } }
}

func versionInput(key string) stepMap {
	return stepMap{"name": "version-fixture", "version": "one", "description": "initial",
		"steps":      []stepMap{{"key": key, "name": key, "type": "startStep"}},
		"parameters": []stepMap{{"key": "enabled", "type": "bool", "defaultValue": "false"}}}
}

func versionState(t *testing.T, h *sampleproduct.ClusterHarness) string {
	t.Helper()
	var digest string
	err := h.EnvDB().QueryRow(`SELECT md5(jsonb_build_array(
 (SELECT jsonb_agg(to_jsonb(d) ORDER BY family,id) FROM deploy_templates d),
 (SELECT jsonb_agg(to_jsonb(d) ORDER BY id) FROM deploy_template_versions d),
 (SELECT jsonb_agg(to_jsonb(d) ORDER BY family,id) FROM deploy_run_groups d),
 (SELECT jsonb_agg(to_jsonb(d) ORDER BY family,id) FROM deploy_stacks d),
 (SELECT jsonb_agg(to_jsonb(d) ORDER BY id) FROM exec_runs d),
 (SELECT jsonb_agg(to_jsonb(d) ORDER BY id) FROM audit_env_events d WHERE action LIKE 'deploy.%' AND outcome='success')
 )::text)`).Scan(&digest)
	if err != nil {
		t.Fatal(err)
	}
	return digest + deploymentState(t, h.EnvDB())
}

func unchangedVersions(t *testing.T, h *sampleproduct.ClusterHarness, before string) {
	t.Helper()
	if after := versionState(t, h); before != after {
		t.Fatalf("changed documents/execution/audit %s -> %s", before, after)
	}
}

func versionsOf(t *testing.T, h *sampleproduct.ClusterHarness, path, current string) map[string]versionView {
	t.Helper()
	var v struct {
		CurrentVersion, Revision string
		Items                    []versionView
	}
	configHTTP(t, h, "GET", path+"/versions", nil, 200, &v, nil)
	out := map[string]versionView{}
	for _, x := range v.Items {
		if len(x.Revision) != 64 || x.Current != (current == x.Version) || x.StepCount != 1 || x.RunGroups == nil {
			t.Fatalf("invalid version row %s", x.Version)
		}
		out[x.Version] = x
	}
	if len(out) != len(v.Items) || v.CurrentVersion != current || v.Revision == "" || v.Revision != out[current].Revision {
		t.Fatal("wrong current revision or duplicate row")
	}
	return out
}

func TestTemplateVersionsBindingPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	var a, b, c versionView
	configHTTP(t, h, "POST", base+"/templates", versionInput("first"), 201, &a, nil)
	path := base + "/templates/" + a.ID
	versions := versionsOf(t, h, path, "one")
	if a.Revision != versions["one"].Revision || versions["one"].UpdatedBy == "" {
		t.Fatal("missing initial revision or actor")
	}
	var group versionStack
	configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "pair", "members": []stepMap{{"key": "a", "templateId": a.ID}, {"key": "b", "templateId": a.ID, "templateVersion": "one", "dependsOn": []string{"a"}}}}, 201, &group, nil)
	if len(group.Members) != 2 || group.Members[0].TemplateVersion != "one" {
		t.Fatal("version not pinned at group save")
	}
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "two", "expectedRevision": a.Revision}, 201, &b, nil)
	if b.Version != "two" || b.Revision == a.Revision || b.Description != "initial" || len(b.Parameters) != 1 || b.Parameters[0].DefaultValue != "false" {
		t.Fatal("same content switch lost data or identity")
	}
	before := versionState(t, h)
	for _, v := range []any{nil, "", " ", false, 1} {
		badStep(t, h, "PUT", path, stepMap{"version": v, "description": "must not change"}, "version")
	}
	configHTTP(t, h, "PUT", path, stepMap{"expectedRevision": a.Revision, "description": "stale"}, 409, nil, nil)
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "two"}, 409, nil, nil)
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "three", "baseVersion": "missing"}, 404, nil, nil)
	configHTTP(t, h, "PUT", path, stepMap{"version": "one"}, 409, nil, nil)
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "bad", "steps": []stepMap{{"type": "bogus"}}}, 422, nil, nil)
	for _, suffix := range []string{"/versions/absent", "?version=absent", "/graph?version=absent", "/export?version=absent", "/versions/one?revision=missing"} {
		configHTTP(t, h, "GET", path+suffix, nil, 404, nil, nil)
	}
	configHTTP(t, h, "POST", base+"/stacks", stepMap{"templateId": a.ID, "templateVersion": "missing"}, 404, nil, nil)
	badStep(t, h, "POST", base+"/run-groups", stepMap{"name": "bad", "members": []stepMap{{"templateId": a.ID, "templateVersion": "none"}}}, "members[0].templateVersion")
	unchangedVersions(t, h, before)

	var old versionStack
	configHTTP(t, h, "POST", base+"/stacks", stepMap{"templateId": a.ID}, 202, &old, nil)
	if old.TemplateVersion != "two" || old.TemplateRevision != b.Revision || old.TemplateName != a.Name || len(old.Run.Steps) != 1 || old.Run.Steps[0].StepKey != "first" {
		t.Fatal("default stack binding")
	}
	body := versionInput("changed")
	delete(body, "version")
	body["expectedRevision"] = b.Revision
	configHTTP(t, h, "PUT", path, body, 200, &c, nil)
	if c.Revision == b.Revision || c.Version != "two" {
		t.Fatal("same number edit not reflected")
	}
	var prior versionView
	configHTTP(t, h, "GET", path+"/versions/two?revision="+old.TemplateRevision, nil, 200, &prior, nil)
	if prior.Revision != b.Revision || len(prior.Steps) != 1 || prior.Steps[0].Key != "first" {
		t.Fatal("original revision not retrievable")
	}
	var got versionStack
	configHTTP(t, h, "GET", base+"/stacks/"+old.ID, nil, 200, &got, nil)
	if got.TemplateRevision != old.TemplateRevision || got.Run.Steps[0].StepKey != "first" {
		t.Fatal("stack changed with current template")
	}
	var explicit versionStack
	configHTTP(t, h, "POST", base+"/stacks", stepMap{"templateId": a.ID, "templateVersion": "one"}, 202, &explicit, nil)
	if explicit.TemplateRevision != a.Revision || explicit.Run.Steps[0].StepKey != "first" {
		t.Fatal("explicit stack used latest")
	}
	key := map[string]string{httpx.IdempotencyKeyHeader: "version-replay-pair-01"}
	var pair versionStack
	url := base + "/run-groups/" + group.ID + "/execute"
	first := configHTTP(t, h, "POST", url, stepMap{}, 202, &pair, key)
	if !bytes.Equal(first, configHTTP(t, h, "POST", url, stepMap{}, 202, nil, key)) || len(pair.Members) != 2 || pair.Members[1].TemplateRevision != a.Revision || pair.Run.Steps[1].StepKey != "b:first" {
		t.Fatal("replay or group binding mismatch")
	}
	// A lost HTTP replay entry must leave the committed deployment intact.
	writeFixture(t, h.EnvDB(), `DELETE FROM api_idempotency_keys WHERE idem_key=$1`, key[httpx.IdempotencyKeyHeader])
	state := versionState(t, h)
	configHTTP(t, h, "POST", url, stepMap{}, 409, nil, key)
	unchangedVersions(t, h, state)
	var read versionStack
	configHTTP(t, h, "GET", base+"/stacks/"+pair.ID, nil, 200, &read, nil)
	if len(read.Members) != 2 || read.Members[0].TemplateRevision != a.Revision {
		t.Fatal("lost member binding")
	}
	versions = versionsOf(t, h, path, "two")
	if len(versions) != 2 || len(versions["one"].RunGroups) != 1 || versions["one"].DeployCount != 2 || versions["two"].DeployCount != 1 || versions["two"].Revision != c.Revision {
		t.Fatal("reference/count/revision mismatch")
	}
	var exported struct{ Template versionView }
	configHTTP(t, h, "GET", path+"/export?version=one", nil, 200, &exported, nil)
	if exported.Template.Revision != a.Revision {
		t.Fatal("wrong export")
	}
	var graph struct{ Nodes []struct{ ID string } }
	configHTTP(t, h, "GET", path+"/graph?version=one", nil, 200, &graph, nil)
	if len(graph.Nodes) != 1 || graph.Nodes[0].ID != "first" {
		t.Fatal("wrong graph")
	}
	var next versionView
	configHTTP(t, h, "POST", path+"/versions", stepMap{"baseVersion": "one", "version": "three", "expectedRevision": c.Revision, "description": "copy"}, 201, &next, nil)
	if next.Description != "copy" || next.Steps[0].Key != "first" {
		t.Fatal("base version ignored")
	}
	configHTTP(t, h, "PUT", path, stepMap{"version": "four"}, 200, nil, nil)
	if len(versionsOf(t, h, path, "four")) != 4 {
		t.Fatal("PUT changed history")
	}
}

func TestTemplateVersionsIsolationPostgres(t *testing.T) {
	h := sampleproduct.NewPreviousClusterHarness(t, 0)
	var other struct{ ID string }
	configHTTP(t, h, "POST", "/api/v1/system/environments", stepMap{"name": "other-template", "class": "staging", "stageRoot": filepath.Join(t.TempDir(), "stage")}, 201, &other, nil)
	base := configURL(h)
	otherBase := "/api/v1/environments/" + other.ID + "/deploy"
	var b versionView
	configHTTP(t, h, "POST", otherBase+"/templates", versionInput("other"), 201, &b, nil)
	a := configSave(t, h, versionInput("local"))
	in := versionInput("product")
	in["sourceVersionId"] = "product-source"
	p := configSave(t, h, in)
	path := base + "/templates/" + p
	writeFixture(t, h.EnvDB(), `INSERT INTO deploy_templates(family,id,payload) VALUES ('dp_appmodel_t','foreign','{"appId":"different","name":"hidden","amVersion":"1"}')`)
	db := h.EnvDB()
	writeFixture(t, db, `INSERT INTO deploy_template_versions(id,payload) VALUES ('nested',jsonb_build_object('amId','nested','latestVersion','one','versions','[{"amVersion":"one","appId":"different"}]'::jsonb))`)
	writeFixture(t, db, `INSERT INTO deploy_stacks(family,id,payload) VALUES ('dp_stack_v1','foreign-stack','{"appId":"different","name":"hidden"}')`)
	writeFixture(t, db, `INSERT INTO deploy_run_groups(family,id,payload) VALUES ('dp_appgroup_t','foreign-group','{"environmentId":"different","name":"hidden"}')`)
	before := versionState(t, h)
	for _, url := range []string{"/stacks/foreign-stack", "/stacks/foreign-stack/logs", "/run-groups/foreign-group/graph"} {
		configHTTP(t, h, "GET", base+url, nil, 404, nil, nil)
	}
	for _, url := range []string{"/stacks", "/run-groups"} {
		if bytes.Contains(configHTTP(t, h, "GET", base+url, nil, 200, nil, nil), []byte("hidden")) {
			t.Fatal("foreign record leak")
		}
	}
	configHTTP(t, h, "POST", base+"/run-groups/foreign-group/execute", stepMap{}, 404, nil, nil)
	for _, id := range []string{b.ID, "foreign", "nested"} {
		for _, tail := range []string{"", "/versions", "/versions/one", "/export", "/graph"} {
			configHTTP(t, h, "GET", base+"/templates/"+id+tail, nil, 404, nil, nil)
		}
		configHTTP(t, h, "POST", base+"/templates/"+id+"/versions", stepMap{"version": "new"}, 404, nil, nil)
		configHTTP(t, h, "POST", base+"/stacks", stepMap{"templateId": id, "templateVersion": "one"}, 404, nil, nil)
	}
	if bytes.Contains(configHTTP(t, h, "GET", base+"/templates", nil, 200, nil, nil), []byte("hidden")) {
		t.Fatal("foreign list leak")
	}
	configHTTP(t, h, "GET", otherBase+"/templates/"+a+"/versions", nil, 404, nil, nil)
	configHTTP(t, h, "PUT", path, stepMap{"readOnly": false}, 409, nil, nil)
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "new"}, 409, nil, nil)
	legacyVersionSave(t, h, p, "overwrite", false)
	unchangedVersions(t, h, before)
	var cp versionView
	configHTTP(t, h, "POST", path+"/save-as", stepMap{"name": "editable"}, 201, &cp, nil)
	if cp.ID == p || cp.ReadOnly || cp.SourceVersionID != "" || !versionsOf(t, h, path, "one")["one"].ReadOnly {
		t.Fatal("product ownership lost")
	}
	user, member := configUser(t, h)
	configHTTP(t, h, "PUT", member, stepMap{"level": "read"}, 200, nil, nil)
	before = versionState(t, h)
	configHTTP(t, user, "GET", path+"/versions", nil, 200, nil, nil)
	configHTTP(t, user, "POST", base+"/templates/"+a+"/versions", stepMap{"version": "denied"}, 403, nil, nil)
	configHTTP(t, user, "POST", base+"/stacks", stepMap{"templateId": a}, 403, nil, nil)
	unchangedVersions(t, h, before)
}

func legacyVersionSave(t *testing.T, h *sampleproduct.ClusterHarness, id, v string, ok bool) string {
	t.Helper()
	var resp struct {
		Code string
		Data json.RawMessage
	}
	in := stepMap{"amId": id, "amName": "old-model", "amType": "app", "amVersion": v, "share": "Y", "descInfo": "legacy-" + v,
		"declaredVars": []stepMap{{"key": "flag", "varType": "boolean", "defaultVal": false}},
		"steps":        []stepMap{{"stepName": "old-" + v, "stepType": "startStep"}}}
	configHTTP(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/save", in, 200, &resp, nil)
	if (resp.Code == "200") != ok {
		t.Fatalf("legacy save accepted=%t want %t", resp.Code == "200", ok)
	}
	if ok {
		var obj struct{ AmID string }
		if json.Unmarshal(resp.Data, &obj) != nil || obj.AmID == "" {
			t.Fatal("no legacy ID")
		}
		return obj.AmID
	}
	return ""
}

func TestTemplateVersionsLegacyPostgres(t *testing.T) {
	h := sampleproduct.NewPreviousClusterHarness(t, 0)
	id := legacyVersionSave(t, h, "", "old", true)
	legacyVersionSave(t, h, id, "latest", true)
	db := h.EnvDB()
	app := h.EnvServer().LegacyAppID()
	writeFixture(t, db, `UPDATE deploy_template_versions SET payload=jsonb_set(payload,'{versions,0,deployNum}','7')||'{"extra":9007199254740993}'::jsonb WHERE id=$1`, id)
	writeFixture(t, db, `INSERT INTO deploy_run_group_versions(id,payload) VALUES ('legacy',jsonb_build_object('appId',$1::text,'groupName','prior','versions',jsonb_build_array(jsonb_build_object('groupVersion','g1','amMembers',jsonb_build_array(jsonb_build_object('amId',$2::text,'amVersion','old'))))))`, app, id)
	writeFixture(t, db, `INSERT INTO deploy_run_groups(family,id,payload) VALUES ('dp_appgroup_t','unpinned',jsonb_build_object('name','dynamic','members',jsonb_build_array(jsonb_build_object('templateId',$1::text))))`, id)
	writeFixture(t, db, `INSERT INTO deploy_template_versions(id,payload) VALUES ('only',jsonb_build_object('appId',$1::text,'amId','only','amName','only','latestVersion','prior','versions','[{"amId":"only","amVersion":"prior","steps":[{"stepName":"one","stepType":"startStep"}]}]'::jsonb))`, app)
	base := configURL(h)
	path := base + "/templates/" + id
	before := versionState(t, h)
	v := versionsOf(t, h, path, "latest")
	if len(v) != 2 || v["old"].DeployCount != 7 || len(v["old"].RunGroups) != 1 || v["old"].RunGroups[0].Version != "g1" || len(v["latest"].RunGroups) != 1 {
		t.Fatal("legacy groups or count")
	}
	var old versionView
	configHTTP(t, h, "GET", path+"?version=old", nil, 200, &old, nil)
	if old.Steps[0].Name != "old-old" || old.Parameters[0].DefaultValue != "false" {
		t.Fatal("flat steps or bool lost")
	}
	versionsOf(t, h, base+"/templates/only", "prior")
	unchangedVersions(t, h, before)
	var stack versionStack
	configHTTP(t, h, "POST", base+"/stacks", stepMap{"templateId": id, "templateVersion": "old"}, 202, &stack, nil)
	if stack.TemplateRevision != v["old"].Revision {
		t.Fatal("legacy explicit stack")
	}
	var group versionStack
	configHTTP(t, h, "POST", base+"/run-groups/unpinned/execute", stepMap{}, 202, &group, nil)
	if len(group.Members) != 1 || group.Members[0].TemplateVersion != "latest" {
		t.Fatal("unpinned group lost default")
	}
	configHTTP(t, h, "PUT", path, stepMap{"version": "next", "expectedRevision": v["latest"].Revision}, 200, nil, nil)
	now := versionsOf(t, h, path, "next")
	if now["old"].DeployCount != 8 || now["old"].Revision != v["old"].Revision || now["latest"].Revision != v["latest"].Revision {
		t.Fatal("legacy version changed or count doubled")
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = model.IncrementVersionedModelDeployNum(t.Context(), tx, app, id, "old"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	changed := versionsOf(t, h, path, "next")
	if changed["old"].DeployCount != 9 || changed["old"].Revision != now["old"].Revision {
		t.Fatal("legacy counter invalidated revision")
	}
	var intact bool
	if err := db.QueryRow(`SELECT v.payload->>'extra'='9007199254740993' AND v.payload#>>'{versions,0,deployNum}'='8'
 AND t.payload->>'amType'='app' AND t.payload->>'share'='Y' AND v.payload->>'latestVersion'='next'
 FROM deploy_template_versions v JOIN deploy_templates t USING(id) WHERE v.id=$1`, id).Scan(&intact); err != nil || !intact {
		t.Fatal("legacy metadata or count rewritten")
	}
}

func TestTemplateVersionsRollbackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	id := configSave(t, h, versionInput("first"))
	var g versionStack
	configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "group", "members": []stepMap{{"templateId": id}}}, 201, &g, nil)
	db := h.EnvDB()
	writeFixture(t, db, `CREATE FUNCTION reject_version_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'private-fault-marker'; END $$`)
	for _, tc := range []struct {
		table, path string
		body        stepMap
	}{
		{"deploy_templates", "/templates/" + id + "/versions", stepMap{"version": "failure"}},
		{"deploy_template_versions", "/templates/" + id + "/versions", stepMap{"version": "failure"}},
		{"audit_env_events", "/templates/" + id + "/versions", stepMap{"version": "failure"}},
		{"deploy_stacks", "/stacks", stepMap{"templateId": id}},
		{"deploy_stacks", "/run-groups/" + g.ID + "/execute", stepMap{}},
		{"audit_env_events", "/run-groups/" + g.ID + "/execute", stepMap{}},
	} {
		t.Run(tc.table, func(t *testing.T) {
			before := versionState(t, h)
			writeFixture(t, db, `CREATE TRIGGER fail_write BEFORE INSERT OR UPDATE ON `+tc.table+` FOR EACH ROW EXECUTE FUNCTION reject_version_write()`)
			defer writeFixture(t, db, `DROP TRIGGER fail_write ON `+tc.table)
			raw := configHTTP(t, h, "POST", base+tc.path, tc.body, 500, nil, nil)
			if bytes.Contains(raw, []byte("private-fault-marker")) {
				t.Fatal("database error exposed")
			}
			unchangedVersions(t, h, before)
		})
	}
}

func TestTemplateVersionsConcurrentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	id := configSave(t, h, versionInput("first"))
	path := base + "/templates/" + id
	db := h.EnvDB()
	user, member := configUser(t, h)
	var g versionStack
	configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "waiting", "members": []stepMap{{"templateId": id}}}, 201, &g, nil)
	for _, scenario := range []string{"same_number", "edit", "revoke", "stale_stack", "old_put", "group", "pinned"} {
		t.Run(scenario, func(t *testing.T) {
			v := "two"
			if scenario == "same_number" {
				v = "one"
			}
			current := versionsOf(t, h, path, v)
			method, url, body := "POST", path+"/versions", stepMap{"version": "two"}
			n, want := 2, 409
			caller := h
			switch scenario {
			case "edit":
				method, url, body = "PUT", path, stepMap{"description": "winner", "expectedRevision": current["two"].Revision}
			case "revoke":
				caller = user
				n, want = 1, 403
				url = base + "/stacks"
				body = stepMap{"templateId": id}
			case "stale_stack":
				n = 1
				url = base + "/stacks"
				body = stepMap{"templateId": id}
			case "group", "pinned":
				n = 1
				url = base + "/run-groups/" + g.ID + "/execute"
				body = stepMap{}
			case "old_put":
				n = 1
				method, url, body = "PUT", path, stepMap{"description": "loser"}
			}
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err = contract.LockModelWrites(t.Context(), tx); err != nil {
				t.Fatal(err)
			}
			statuses := make(chan int, n)
			for i := 0; i < n; i++ {
				go func() { r := caller.DoRaw(method, url, body, nil); r.Body.Close(); statuses <- r.StatusCode }()
			}
			deadline := time.Now().Add(8 * time.Second)
			for {
				var waiting int
				if err := db.QueryRow(`SELECT count(*) FROM pg_locks l JOIN pg_locks b USING(locktype,database,classid,objid,objsubid) WHERE l.locktype='advisory' AND NOT l.granted AND b.granted AND b.pid IN (SELECT pid FROM pg_stat_activity WHERE query LIKE '%:hiops-appmodel%' AND state='idle in transaction')`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting >= n {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("request did not wait on model lock")
				}
				time.Sleep(15 * time.Millisecond)
			}
			if scenario == "revoke" {
				configHTTP(t, h, "PUT", member, stepMap{"level": "read"}, 200, nil, nil)
			}
			if scenario == "stale_stack" || scenario == "old_put" {
				if _, err := tx.Exec(`UPDATE deploy_templates SET payload=payload||jsonb_build_object('description',$2::text) WHERE id=$1`, id, scenario); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "group" {
				if _, err := tx.Exec(`UPDATE deploy_run_groups SET payload=payload||'{"name":"changed"}' WHERE id=$1`, g.ID); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "pinned" {
				if _, err := tx.Exec(`UPDATE deploy_template_versions SET payload=jsonb_set(payload,'{versions,0,description}','"amended"') WHERE id=$1`, id); err != nil {
					t.Fatal(err)
				}
			}
			before := versionState(t, h)
			baseline := deploymentState(t, db)
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			counts := map[int]int{}
			for i := 0; i < n; i++ {
				counts[<-statuses]++
			}
			if counts[want] != 1 || counts[201]+counts[200] != n-1 {
				t.Fatalf("unexpected statuses %v", counts)
			}
			if scenario == "group" || scenario == "pinned" {
				if deploymentState(t, db) != baseline {
					t.Fatal("stale group created a run")
				}
			}
			if scenario == "revoke" {
				unchangedVersions(t, h, before)
			}
			if scenario == "stale_stack" || scenario == "old_put" {
				var ok bool
				if err := db.QueryRow(`SELECT payload->>'description'=$2 AND NOT EXISTS(SELECT FROM deploy_stacks) AND NOT EXISTS(SELECT FROM exec_runs) FROM deploy_templates WHERE id=$1`, id, scenario).Scan(&ok); err != nil || !ok {
					t.Fatal("stale write committed")
				}
			}
		})
	}
}

func TestTemplateVersionsMixedGroupPostgres(t *testing.T) {
	h := sampleproduct.NewPreviousClusterHarness(t, 0)
	base := configURL(h)
	id := configSave(t, h, versionInput("a"))
	path := base + "/templates/" + id
	db := h.EnvDB()
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "two", "steps": versionInput("b")["steps"]}, 201, nil, nil)
	before := versionState(t, h)
	for _, value := range []any{nil, "", " ", 1} {
		configHTTP(t, h, "POST", base+"/stacks", stepMap{"templateId": id, "templateVersion": value}, 422, nil, nil)
		configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "invalid", "members": []stepMap{{"templateId": id, "templateVersion": value}}}, 422, nil, nil)
	}
	for _, suffix := range []string{"?version=", "?version=one&version=two", "/versions/one?version=two"} {
		configHTTP(t, h, "GET", path+suffix, nil, 404, nil, nil)
	}
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "bad/name"}, 422, nil, nil)
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "three", "expectedRevision": nil}, 422, nil, nil)
	unchangedVersions(t, h, before)
	var g, st versionStack
	configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "mixed", "members": []stepMap{
		{"key": "old", "templateId": id, "templateVersion": "one"}, {"key": "new", "templateId": id, "templateVersion": "two"}}}, 201, &g, nil)
	configHTTP(t, h, "POST", base+"/run-groups/"+g.ID+"/execute", stepMap{}, 202, &st, nil)
	if len(st.Members) != 2 || st.Members[0].TemplateRevision == st.Members[1].TemplateRevision || len(st.Run.Steps) != 2 || st.Run.Steps[0].StepKey != "old:a" || st.Run.Steps[1].StepKey != "new:b" {
		t.Fatal("mixed version group resolved the wrong steps")
	}
	var same bool
	err := db.QueryRow(`SELECT r.inputs_json->'members'=s.payload->'members' AND r.source_ref=s.payload->>'runGroupId' AND r.env_id=$2 FROM deploy_stacks s JOIN exec_runs r ON r.id=s.payload->>'executionRunId' WHERE s.id=$1`, st.ID, h.EnvID).Scan(&same)
	if err != nil || !same {
		t.Fatal("kernel and stack disagree")
	}
	writeFixture(t, db, `INSERT INTO deploy_stacks(family,id,payload) VALUES ('dp_stack_v1','unknown',jsonb_build_object('templateId',$1::text)),('dp_stack_v1','other',jsonb_build_object('templateId',$1::text,'appId','foreign','templateVersion','one'))`, id)
	for _, v := range versionsOf(t, h, path, "two") {
		if len(v.RunGroups) != 1 || v.RunGroups[0].ID != g.ID || v.DeployCount != 1 {
			t.Fatal("mixed references or unknown stack counted")
		}
	}
	before = versionState(t, h)
	var legacy struct{ Code string }
	configHTTP(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/delete", stepMap{"amId": id, "amVersion": "one"}, 200, &legacy, nil)
	if legacy.Code == "200" {
		t.Fatal("legacy deleted a bound version")
	}
	unchangedVersions(t, h, before)
}

func TestTemplateVersionsSkippedWritesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	base := configURL(h)
	id := configSave(t, h, versionInput("a"))
	writeFixture(t, db, `CREATE FUNCTION skip_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$`)
	for _, table := range []string{"deploy_template_versions", "deploy_templates", "audit_env_events", "deploy_stacks", "deploy_run_groups"} {
		t.Run(table, func(t *testing.T) {
			before := versionState(t, h)
			writeFixture(t, db, "CREATE TRIGGER skip_write BEFORE INSERT OR UPDATE ON "+table+" FOR EACH ROW EXECUTE FUNCTION skip_write()")
			defer writeFixture(t, db, "DROP TRIGGER skip_write ON "+table)
			path, body := "/templates/"+id+"/versions", stepMap{"version": "next"}
			switch table {
			case "deploy_stacks", "audit_env_events":
				path, body = "/stacks", stepMap{"templateId": id}
			case "deploy_run_groups":
				path, body = "/run-groups", stepMap{"name": "g", "members": []stepMap{{"templateId": id}}}
			}
			configHTTP(t, h, "POST", base+path, body, 500, nil, nil)
			unchangedVersions(t, h, before)
		})
	}
}

func TestTemplateVersionsConfigPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	base := configURL(h)
	id := configSave(t, h, configTemplate(0, configRow("first", "old-input")))
	path := base + "/templates/" + id
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "modified", "steps": versionInput("b")["steps"]}, 201, nil, nil)
	configStack(t, h, id)
	assertConfigRow(t, h.EnvDB(), "first", "initial", 0)
	raw := configHTTP(t, h, "POST", base+"/stacks", stepMap{"templateId": id, "templateVersion": "1.0.0"}, 202, nil, nil)
	if bytes.Contains(raw, []byte("old-input")) || bytes.Contains(raw, []byte("sealed")) {
		t.Fatal("configuration material exposed")
	}
	assertConfigRow(t, h.EnvDB(), "first", "old-input", 1)
}

func TestTemplateVersionsControlledAPI(t *testing.T) {
	f := newAPIFixture(t)
	mux, _ := f.routes()
	id := saveAPI(t, mux, apiTemplate(apiInput()))
	path := "deploy/templates/" + id
	var old versionView
	if json.Unmarshal(invokeAPI(t, mux, "GET", path, nil, 200), &old) != nil || old.Revision == "" {
		t.Fatal("missing original revision")
	}
	invokeAPI(t, mux, "POST", path+"/versions", stepMap{"version": "clone", "baseVersion": old.Version, "expectedRevision": old.Revision}, 201)
	f.ruleApp = "other-app"
	input := stepMap{"templateId": id, "templateVersion": old.Version}
	invokeAPI(t, mux, "POST", "deploy/stacks", input, 422)
	if f.run.ID != "" || f.sends.Load() != 0 {
		t.Fatal("stale API authorization admitted")
	}
	f.ruleApp = apiApp
	raw := invokeAPI(t, mux, "POST", "deploy/stacks", input, 202)
	if f.sends.Load() != 1 || bytes.Contains(raw, []byte(testMarker)) || bytes.Contains(raw, []byte(apiBase)) {
		t.Fatal("controlled API response or dispatch mismatch")
	}
}

func TestTemplateVersionsLegacyWritersPostgres(t *testing.T) {
	h := sampleproduct.NewPreviousClusterHarness(t, 0)
	base := configURL(h)
	product := versionInput("owned")
	product["readOnly"] = true
	p := configSave(t, h, product)
	id := legacyVersionSave(t, h, "", "prior", true)
	configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "pinned", "members": []stepMap{{"templateId": id, "templateVersion": "prior"}}}, 201, nil, nil)
	before := versionState(t, h)
	var del struct{ Code string }
	configHTTP(t, h, "POST", contract.AppModelVersionPrefix+"/delete", stepMap{"amId": id, "amVersion": "prior"}, 200, &del, nil)
	if del.Code == "200" {
		t.Fatal("legacy deleted template referenced by V1 group")
	}
	unchangedVersions(t, h, before)
	path := base + "/templates/" + id
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "live"}, 201, nil, nil)
	stack := configStack(t, h, id)
	for _, tc := range []struct {
		route string
		body  stepMap
	}{
		{contract.Prefix + "/update", stepMap{"amId": id, "amName": "overwrite", "steps": []stepMap{{"stepType": "startStep", "stepName": "replaced"}}}},
		{contract.Prefix + "/delete", stepMap{"amIds": []string{p, id}}},
		{contract.VersionedModelPrefix + "/delete", stepMap{"amId": p}},
		{contract.AppModelVersionPrefix + "/delete", stepMap{"amId": id, "amVersion": "live"}},
	} {
		t.Run(tc.route, func(t *testing.T) {
			before := versionState(t, h)
			var resp struct{ Code string }
			configHTTP(t, h, "POST", tc.route, tc.body, 200, &resp, nil)
			if resp.Code == "200" {
				t.Error("legacy route accepted protected write")
			}
			unchangedVersions(t, h, before)
		})
	}
	configHTTP(t, h, "GET", base+"/stacks/"+stack.ID, nil, 200, nil, nil)
}

// Exercise the two persisted key formats without the middleware cache.
// A group pins a number, but a same-number edit may change its step types.
func TestTemplateVersionsReplayAfterStepChange(t *testing.T) {
	for _, group := range []bool{false, true} {
		for _, firstAPI := range []bool{false, true} {
			name := "stack"
			if group {
				name = "group"
			}
			if firstAPI {
				name += "-api-first"
			} else {
				name += "-plain-first"
			}
			t.Run(name, func(t *testing.T) {
				f := newAPIFixture(t)
				mux, _ := f.routes()
				start := versionInput("local")
				call := apiTemplate(apiInput())
				call["version"] = "one"
				first, second := start, call
				if firstAPI {
					first, second = second, first
				}
				id := saveAPI(t, mux, first)
				path := "deploy/stacks"
				in := stepMap{"templateId": id}
				if group {
					var saved versionStack
					raw := invokeAPI(t, mux, "POST", "deploy/run-groups", stepMap{"name": "pinned", "members": []stepMap{{"templateId": id}}}, 201)
					if json.Unmarshal(raw, &saved) != nil || saved.ID == "" {
						t.Fatal("missing group")
					}
					path = "deploy/run-groups/" + saved.ID + "/execute"
					in = stepMap{}
				}
				route := "/api/v1/environments/" + apiEnv + "/" + path
				const key = "test-version-replay"
				body, _ := json.Marshal(in)
				post := func() int {
					req := httptest.NewRequest(http.MethodPost, route, bytes.NewReader(body))
					req.Header.Set(httpx.IdempotencyKeyHeader, key)
					res := httptest.NewRecorder()
					mux.ServeHTTP(res, req)
					return res.Code
				}
				if post() != 202 || f.run.ID == "" {
					t.Fatal("initial stack not admitted")
				}
				expected := "stack-run:" + store.TokenDigest(apiActor+"\x00"+route+"\x00"+key)
				if firstAPI {
					expected = "api-run:" + store.TokenDigest(apiActor+"\x00"+key)
				}
				if f.run.IdempotencyKey != expected {
					t.Fatal("changed persisted key format")
				}
				original := f.run.ID
				sends := f.sends.Load()
				invokeAPI(t, mux, "PUT", "deploy/templates/"+id, stepMap{"steps": second["steps"]}, 200)
				if post() != 409 || f.run.ID != original || f.sends.Load() != sends {
					t.Fatal("replay after same-number edit changed execution")
				}
			})
		}
	}
}

func boundVersionStack(t *testing.T, h *sampleproduct.ClusterHarness, id string) versionStack {
	t.Helper()
	var st versionStack
	configHTTP(t, h, "POST", configURL(h)+"/stacks", stepMap{"templateId": id}, 202, &st, nil)
	if st.TemplateRevision == "" || st.ExecutionRunID == "" {
		t.Fatal("missing frozen version binding")
	}
	return st
}

func TestTemplateVersionsBridgeHistoryPostgres(t *testing.T) {
	h := sampleproduct.NewPreviousClusterHarness(t, 0)
	db := h.EnvDB()
	base := configURL(h)
	const id = "before-versions"
	writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES ('dp_appmodel_t',$1,
 jsonb_build_object('appId',$2::text,'name','prior','amName','prior','version','prior','amVersion','prior',
 'parameters','[{"key":"flag","type":"bool","defaultValue":"false"}]'::jsonb,
 'steps','[{"stepName":"before","stepType":"startStep"}]'::jsonb))`, id, h.EnvServer().LegacyAppID())
	stack := boundVersionStack(t, h, id)
	before := versionState(t, h)
	legacyVersionSave(t, h, id, "next", false)
	unchangedVersions(t, h, before)
	path := base + "/templates/" + id
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "next"}, 201, nil, nil)
	var old versionView
	configHTTP(t, h, "GET", path+"/versions/prior?revision="+stack.TemplateRevision, nil, 200, &old, nil)
	if old.Revision != stack.TemplateRevision || len(old.Parameters) != 1 || old.Parameters[0].DefaultValue != "false" {
		t.Fatal("bound revision lost")
	}

	// An existing versioned parent can preserve a sibling. Float conversion
	// anywhere in the parent rewrite must not change the old step or revision.
	other := legacyVersionSave(t, h, "", "one", true)
	writeFixture(t, db, `UPDATE deploy_template_versions SET payload=jsonb_set(payload,'{versions,0,steps,0,ext}','9007199254740993') WHERE id=$1`, other)
	writeFixture(t, db, `UPDATE deploy_templates SET payload=jsonb_set(payload,'{steps,0,ext}','9007199254740993') WHERE id=$1`, other)
	original := boundVersionStack(t, h, other)
	legacyVersionSave(t, h, other, "two", true)
	configHTTP(t, h, "GET", base+"/templates/"+other+"/versions/one?revision="+original.TemplateRevision, nil, 200, nil, nil)
	var intact bool
	if err := db.QueryRow(`SELECT payload#>>'{versions,0,steps,0,ext}'='9007199254740993' FROM deploy_template_versions WHERE id=$1`, other).Scan(&intact); err != nil || !intact {
		t.Fatal("legacy sibling changed a large extension")
	}
}

func TestTemplateVersionsBridgeGroupPostgres(t *testing.T) {
	h := sampleproduct.NewPreviousClusterHarness(t, 0)
	base := configURL(h)
	in := stepMap{"amType": "app", "share": "N", "amVersion": "before", "amName": "group-member",
		"steps": []stepMap{{"stepName": "first", "stepType": "startStep"}}}
	var model struct{ Code, Data string }
	configHTTP(t, h, "POST", contract.Prefix+"/save", in, 200, &model, nil)
	if model.Code != "200" || model.Data == "" {
		t.Fatal("legacy model not saved")
	}
	id := model.Data
	in["amId"], in["amVersion"] = id, "fixed"
	var result struct{ Code string }
	configHTTP(t, h, "POST", contract.Prefix+"/update", in, 200, &result, nil)
	if result.Code != "200" {
		t.Fatal("unreferenced update rejected")
	}
	var g versionStack
	configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "pinned", "members": []stepMap{{"templateId": id}}}, 201, &g, nil)
	if len(g.Members) != 1 || g.Members[0].TemplateVersion != "fixed" {
		t.Fatal("group pin missing")
	}
	before := versionState(t, h)
	in["amVersion"] = "moved"
	configHTTP(t, h, "POST", contract.Prefix+"/update", in, 200, &result, nil)
	if result.Code == "200" {
		t.Fatal("pinned bridge moved")
	}
	legacyVersionSave(t, h, id, "another", false)
	unchangedVersions(t, h, before)
	var old versionView
	configHTTP(t, h, "GET", base+"/templates/"+id+"/versions/fixed", nil, 200, &old, nil)
	var st versionStack
	configHTTP(t, h, "POST", base+"/run-groups/"+g.ID+"/execute", stepMap{}, 202, &st, nil)
	if len(st.Members) != 1 || st.Members[0].TemplateRevision != old.Revision {
		t.Fatal("first stack resolved a different version")
	}
}

// A matching number in the parent alone does not prove that a deployed
// bridge can be reconstructed. Earlier model-only updates could drift.
func TestTemplateVersionsDivergedBridgePostgres(t *testing.T) {
	h := sampleproduct.NewPreviousClusterHarness(t, 0)
	id := legacyVersionSave(t, h, "", "one", true)
	writeFixture(t, h.EnvDB(), `UPDATE deploy_templates SET payload=jsonb_set(payload,'{steps,0,stepName}','"bridge-only"') WHERE family='dp_appmodel_t' AND id=$1`, id)
	st := boundVersionStack(t, h, id)
	before := versionState(t, h)
	legacyVersionSave(t, h, id, "two", false)
	unchangedVersions(t, h, before)
	var prior versionView
	configHTTP(t, h, "GET", configURL(h)+"/templates/"+id+"/versions/one?revision="+st.TemplateRevision, nil, 200, &prior, nil)
	if len(prior.Steps) != 1 || prior.Steps[0].Name != "bridge-only" {
		t.Fatal("bound bridge content lost")
	}
}

// Use the ordinary viewer authorization path without creating any actual runs.
func TestTemplateListUsagePermissionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	member, role := configUser(t, h)
	configHTTP(t, h, "PUT", role, stepMap{"level": "read"}, 200, nil, nil)
	writeFixture(t, h.EnvDB(), `INSERT INTO deploy_templates(family,id,payload) VALUES ('dp_appmodel_t','visible','{"version":"live","deployNum":4}')`)
	before := versionState(t, h)
	path := configURL(h) + "/templates"
	var page struct{ Items []versionView }
	configHTTP(t, member, "GET", path, nil, 200, &page, nil)
	if len(page.Items) != 1 || page.Items[0].ID != "visible" || page.Items[0].DeployCount != 4 {
		t.Fatal("viewer count")
	}
	configHTTP(t, member, "GET", "/api/v1/environments/main/deploy/templates", nil, 404, nil, nil)
	configHTTP(t, h, "DELETE", role, nil, 200, nil, nil)
	configHTTP(t, member, "GET", path, nil, 404, nil, nil)
	unchangedVersions(t, h, before)
	t.Log("evidence viewer 200, foreign and revoked 404, unchanged templates, stacks, runs and deployment audits")
}

func TestTemplateUpdaterReadAndImportPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	operator, role := configUser(t, h)
	base := configURL(h) + "/templates"
	var original, changed, imported versionView
	configHTTP(t, h, "POST", base, versionInput("root"), 201, &original, nil)
	source := base + "/" + original.ID
	configHTTP(t, operator, "PUT", source, stepMap{"description": "editor changed", "expectedRevision": original.Revision}, 200, &changed, nil)
	if changed.Revision == original.Revision {
		t.Fatal("edit not applied")
	}
	file := versionInput("from-file")
	file["updatedBy"], file["lastUpdateBy"], file["updatedByName"] = "untrusted", "untrusted", "input-marker"
	configHTTP(t, operator, "POST", base+"/import", stepMap{"template": file}, 201, &imported, nil)
	configHTTP(t, h, "PUT", role, stepMap{"level": "read"}, 200, nil, nil)
	before := versionState(t, h)
	verify := func(reader *sampleproduct.ClusterHarness, visible bool) {
		t.Helper()
		var page struct {
			Items []struct {
				ID, Revision, CreatedBy string
				UpdatedByName           *string
			}
		}
		raw := configHTTP(t, reader, "GET", base, nil, 200, &page, nil)
		if len(page.Items) != 2 || bytes.Contains(raw, []byte("input-marker")) || bytes.Contains(raw, []byte("untrusted")) || bytes.Contains(raw, []byte("config-operator")) || bytes.Contains(raw, []byte(`"updatedBy":`)) {
			t.Fatal("unexpected identity data")
		}
		var creator, importer string
		for _, x := range page.Items {
			if (x.UpdatedByName != nil) != visible || visible && *x.UpdatedByName != "配置执行" {
				t.Fatal("wrong updater")
			}
			switch x.ID {
			case original.ID:
				creator = x.CreatedBy
				if x.Revision != changed.Revision {
					t.Fatal("read changed revision")
				}
			case imported.ID:
				importer = x.CreatedBy
			}
		}
		if creator == "" || importer == "" || creator == importer {
			t.Fatal("creator/editor fixture")
		}
	}
	verify(operator, true)
	verify(h, true)
	configHTTP(t, h, "DELETE", role, nil, 200, nil, nil)
	configHTTP(t, operator, "GET", base, nil, 404, nil, nil)
	verify(h, false)
	unchangedVersions(t, h, before)
	t.Log("evidence real isolated edit by a different member, import ignores embedded updater, viewer and admin see only membership name, revoked actor 404 and removed editor omitted, no read mutations")
}

// TestTemplateVersionDeletePostgres: a saved version can be deleted unless it
// is current, pinned by a run group version or changed since it was read.
// The deleted version stays readable by revision for stacks created from it.
func TestTemplateVersionDeletePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	var one, two, three versionView
	configHTTP(t, h, "POST", base+"/templates", versionInput("first"), 201, &one, nil)
	path := base + "/templates/" + one.ID
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "two", "expectedRevision": one.Revision}, 201, &two, nil)
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "three", "expectedRevision": two.Revision}, 201, &three, nil)
	var stack versionStack
	configHTTP(t, h, "POST", base+"/stacks", stepMap{"templateId": one.ID, "templateVersion": "one"}, 202, &stack, nil)
	var group struct{ ID, Revision string }
	configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "钉住二", "members": []stepMap{{"key": "a", "templateId": one.ID, "templateVersion": "two"}}}, 201, &group, nil)

	before := versionState(t, h)
	configHTTP(t, h, "DELETE", path+"/versions/three", nil, 409, nil, nil)
	raw := configHTTP(t, h, "DELETE", path+"/versions/two", nil, 409, nil, nil)
	if !bytes.Contains(raw, []byte("钉住二")) {
		t.Fatalf("referrer not named: %s", raw)
	}
	configHTTP(t, h, "DELETE", path+"/versions/absent", nil, 404, nil, nil)
	configHTTP(t, h, "DELETE", path+"/versions/one?revision="+two.Revision, nil, 409, nil, nil)
	configHTTP(t, h, "DELETE", base+"/templates/missing/versions/one", nil, 404, nil, nil)
	unchangedVersions(t, h, before)

	var deleted struct {
		Deleted bool
		Version string
	}
	configHTTP(t, h, "DELETE", path+"/versions/one?revision="+one.Revision, nil, 200, &deleted, nil)
	if !deleted.Deleted || deleted.Version != "one" {
		t.Fatalf("delete result %+v", deleted)
	}
	versions := versionsOf(t, h, path, "three")
	if len(versions) != 2 || versions["two"].Revision != two.Revision || len(versions["two"].RunGroups) != 1 {
		t.Fatalf("versions after delete: %+v", versions)
	}
	configHTTP(t, h, "DELETE", path+"/versions/one", nil, 404, nil, nil)
	configHTTP(t, h, "GET", path+"/versions/one", nil, 404, nil, nil)
	configHTTP(t, h, "POST", base+"/stacks", stepMap{"templateId": one.ID, "templateVersion": "one"}, 404, nil, nil)
	var pinned versionView
	configHTTP(t, h, "GET", path+"/versions/one?revision="+stack.TemplateRevision, nil, 200, &pinned, nil)
	if pinned.Version != "one" || pinned.Revision != one.Revision || len(pinned.Steps) != 1 || pinned.Steps[0].Key != "first" {
		t.Fatalf("stack revision not kept: %+v", pinned)
	}
	var kept versionStack
	configHTTP(t, h, "GET", base+"/stacks/"+stack.ID, nil, 200, &kept, nil)
	if kept.TemplateVersion != "one" || kept.TemplateRevision != one.Revision {
		t.Fatal("stack changed")
	}

	// The number is free again; the archived revision still belongs to old stacks.
	body := versionInput("again")
	body["version"] = "one"
	body["expectedRevision"] = three.Revision
	var again versionView
	configHTTP(t, h, "POST", path+"/versions", body, 201, &again, nil)
	if again.Version != "one" || again.Revision == one.Revision {
		t.Fatalf("re-created version %+v", again)
	}
	configHTTP(t, h, "GET", path+"/versions/one?revision="+one.Revision, nil, 200, &pinned, nil)
	if pinned.Revision != one.Revision || pinned.Steps[0].Key != "first" {
		t.Fatal("archived revision lost after re-create")
	}

	configHTTP(t, h, "DELETE", base+"/run-groups/"+group.ID, nil, 200, nil, nil)
	configHTTP(t, h, "DELETE", path+"/versions/two?revision="+two.Revision, nil, 200, nil, nil)
	var audits int
	if err := h.EnvDB().QueryRow(`SELECT count(*) FROM audit_env_events WHERE action='deploy.template.version.delete' AND resource_id=$1 AND outcome='success'`, one.ID).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("audits=%d err=%v", audits, err)
	}
}
