package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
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

func templateEdit(tpl deployapi.TemplateRecord) deployapi.DeployTemplateUpdateRequest {
	return deployapi.DeployTemplateUpdateRequest{Name: tpl.Name, Version: tpl.Version, Description: &tpl.Description, ExpectedRevision: tpl.Revision, Parameters: tpl.Parameters, Steps: tpl.Steps}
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
 (SELECT jsonb_agg(to_jsonb(d) ORDER BY id) FROM deploy_templates d),
 (SELECT jsonb_agg(to_jsonb(d) ORDER BY template_id,revision) FROM deploy_template_versions d),
 (SELECT jsonb_agg(to_jsonb(d) ORDER BY id) FROM deploy_run_groups d),
 (SELECT jsonb_agg(to_jsonb(d) ORDER BY group_id,version) FROM deploy_run_group_versions d),
 (SELECT jsonb_agg(to_jsonb(d) ORDER BY id) FROM deploy_stacks d),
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
	h := sampleproduct.NewClusterHarness(t, 0)
	var other struct{ ID string }
	configHTTP(t, h, "POST", "/api/v1/system/environments", stepMap{"name": "other-template", "class": "staging", "stageRoot": filepath.Join(t.TempDir(), "stage")}, 201, &other, nil)
	base := configURL(h)
	otherBase := "/api/v1/environments/" + other.ID + "/deploy"
	var b versionView
	configHTTP(t, h, "POST", otherBase+"/templates", versionInput("other"), 201, &b, nil)
	a := configSave(t, h, versionInput("local"))
	product := syncProductTemplate(t, h, "product", []deployapi.TemplateStep{{Key: "first", Name: "准备", Type: "startStep"}})
	p := product.ID
	path := base + "/templates/" + p
	db := h.EnvDB()
	writeFixture(t, db, `INSERT INTO deploy_templates(id,app_id) VALUES ('foreign','different');
 INSERT INTO deploy_template_versions(template_id,version,name,created_by,updated_by,steps)
 VALUES ('foreign','one','hidden','other','other','[{"type":"startStep"}]')`)
	writeFixture(t, db, `INSERT INTO deploy_stacks(id,app_id,execution_run_id,name,binding,created_by) VALUES
 ('foreign-stack','different','other','hidden','{"templateId":"foreign","templateVersion":"one","templateRevision":"r"}','fixture')`)
	writeFixture(t, db, `WITH g AS (INSERT INTO deploy_run_groups(id,app_id,name) VALUES('foreign-group','different','hidden') RETURNING id)
 INSERT INTO deploy_run_group_versions(group_id,version,members,updated_by)
 SELECT id,'v1','[{"templateId":"foreign","templateVersion":"one"}]','other' FROM g`)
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
	for _, id := range []string{b.ID, "foreign"} {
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
	unchangedVersions(t, h, before)
	var cp versionView
	configHTTP(t, h, "POST", path+"/save-as", stepMap{"name": "editable"}, 201, &cp, nil)
	if cp.ID == p || cp.ReadOnly || cp.SourceVersionID != "" || !versionsOf(t, h, path, product.Version)[product.Version].ReadOnly {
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

func TestTemplateRevisionsStoredOncePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	id := configSave(t, h, versionInput("first"))
	path := configURL(h) + "/templates/" + id
	original := boundVersionStack(t, h, id)
	var second versionView
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "next"}, 201, &second, nil)
	var priorXmin string
	if err := db.QueryRow(`SELECT xmin::text FROM deploy_template_versions WHERE template_id=$1 AND version='one' AND NOT is_current AND archived_at IS NULL`, id).Scan(&priorXmin); err != nil {
		t.Fatal("未切换当前版本", err)
	}
	var third versionView
	configHTTP(t, h, "PUT", path, stepMap{"description": "new", "expectedRevision": second.Revision}, 200, &third, nil)
	var old versionView
	configHTTP(t, h, "GET", path+"/versions/one?revision="+original.TemplateRevision, nil, 200, &old, nil)
	if len(old.Parameters) != 1 || old.Parameters[0].DefaultValue != "false" || old.Revision != original.TemplateRevision {
		t.Fatal("原参数或绑定修订发生变化")
	}
	var intact bool
	if err := db.QueryRow(`SELECT count(*)=3 AND count(*) FILTER(WHERE is_current)=1 AND
  count(*) FILTER(WHERE archived_at IS NOT NULL AND revision=$2)=1 AND
  count(*) FILTER(WHERE version='one' AND xmin::text=$3)=1 AND
  count(*) FILTER(WHERE is_current AND revision=$4)=1
  FROM deploy_template_versions WHERE template_id=$1`, id, second.Revision, priorXmin, third.Revision).Scan(&intact); err != nil || !intact {
		t.Fatal("修订重复或改写了无关版本", err)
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
		{"deploy_templates", "/templates", versionInput("failure")},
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
				if _, err := tx.Exec(`UPDATE deploy_template_versions SET description=$2,revision=DEFAULT WHERE template_id=$1 AND is_current`, id, scenario); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "group" {
				if _, err := tx.Exec(`UPDATE deploy_run_groups SET name='changed',revision=DEFAULT WHERE id=$1`, g.ID); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "pinned" {
				if _, err := tx.Exec(`UPDATE deploy_template_versions SET description='amended',revision=DEFAULT WHERE template_id=$1 AND version='one' AND archived_at IS NULL`, id); err != nil {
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
				if err := db.QueryRow(`SELECT description=$2 AND NOT EXISTS(SELECT FROM deploy_stacks) AND NOT EXISTS(SELECT FROM exec_runs) FROM deploy_template_versions WHERE template_id=$1 AND is_current`, id, scenario).Scan(&ok); err != nil || !ok {
					t.Fatal("stale write committed")
				}
			}
		})
	}
}

func TestTemplateVersionsMixedGroupPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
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
	err := db.QueryRow(`SELECT r.inputs_json=s.binding AND r.source_ref=s.binding->>'runGroupId' AND r.environment_id=$2 FROM deploy_stacks s JOIN exec_runs r ON r.id=s.execution_run_id WHERE s.id=$1`, st.ID, h.EnvID).Scan(&same)
	if err != nil || !same {
		t.Fatal("kernel and stack disagree")
	}
	writeFixture(t, db, `INSERT INTO deploy_stacks(id,app_id,execution_run_id,name,binding,created_by)
 SELECT 'other','foreign','other','elsewhere',jsonb_build_object('templateId',$1::text,'templateVersion','one','templateRevision','r'),'fixture'`, id)
	for _, v := range versionsOf(t, h, path, "two") {
		if len(v.RunGroups) != 1 || v.RunGroups[0].ID != g.ID || v.DeployCount != 1 {
			t.Fatal("mixed references or unknown stack counted")
		}
	}
}

func TestTemplateVersionsSkippedWritesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	base := configURL(h)
	id := configSave(t, h, versionInput("a"))
	writeFixture(t, db, `CREATE FUNCTION skip_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$`)
	for _, table := range []string{"deploy_template_versions", "deploy_templates", "audit_env_events", "deploy_stacks", "deploy_run_groups", "deploy_run_group_versions"} {
		t.Run(table, func(t *testing.T) {
			before := versionState(t, h)
			writeFixture(t, db, "CREATE TRIGGER skip_write BEFORE INSERT OR UPDATE ON "+table+" FOR EACH ROW EXECUTE FUNCTION skip_write()")
			defer writeFixture(t, db, "DROP TRIGGER skip_write ON "+table)
			path, body := "/templates/"+id+"/versions", stepMap{"version": "next"}
			switch table {
			case "deploy_templates":
				path, body = "/templates", versionInput("skip")
			case "deploy_stacks", "audit_env_events":
				path, body = "/stacks", stepMap{"templateId": id}
			case "deploy_run_groups", "deploy_run_group_versions":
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

func TestTemplateVersionsFirstGroupPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	in := versionInput("first")
	in["version"] = "fixed"
	id := configSave(t, h, in)
	var g versionStack
	configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "pinned", "members": []stepMap{{"templateId": id}}}, 201, &g, nil)
	if len(g.Members) != 1 || g.Members[0].TemplateVersion != "fixed" {
		t.Fatal("group pin missing")
	}
	var old versionView
	configHTTP(t, h, "GET", base+"/templates/"+id+"/versions/fixed", nil, 200, &old, nil)
	var st versionStack
	configHTTP(t, h, "POST", base+"/run-groups/"+g.ID+"/execute", stepMap{}, 202, &st, nil)
	if len(st.Members) != 1 || st.Members[0].TemplateRevision != old.Revision {
		t.Fatal("first stack resolved a different version")
	}
}

func TestTemplateListUsagePermissionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	member, role := configUser(t, h)
	configHTTP(t, h, "PUT", role, stepMap{"level": "read"}, 200, nil, nil)
	id := configSave(t, h, versionInput("visible"))
	boundVersionStack(t, h, id)
	before := versionState(t, h)
	path := configURL(h) + "/templates"
	var page struct{ Items []versionView }
	configHTTP(t, member, "GET", path, nil, 200, &page, nil)
	if len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].DeployCount != 1 {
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
	configHTTP(t, operator, "POST", base+"/import", stepMap{"formatVersion": 2, "template": file}, 400, nil, nil)
	file = versionInput("from-file")
	file["createdBy"], file["updatedAt"] = "untrusted", "input-marker"
	configHTTP(t, operator, "POST", base+"/import", stepMap{"formatVersion": 2, "template": file}, 201, &imported, nil)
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

func seedTemplateDoc(t *testing.T, h *sampleproduct.ClusterHarness, id string, doc []byte) {
	t.Helper()
	if err := testkit.SeedTemplate(t.Context(), h.EnvDB(), h.EnvServer().LegacyAppID(), id, doc); err != nil {
		t.Fatal(err)
	}
}
