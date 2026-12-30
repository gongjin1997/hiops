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
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type versionView struct {
	ID, Name, Version, Revision, Description, SourceVersionID, UpdatedBy, CreatedBy string
	ReadOnly, Current                                                               bool
	DeployCount, StepCount                                                          int
	RunGroups                                                                       []struct{ ID, Version string }
	Steps                                                                           []struct{ Name, Key string }
	Parameters                                                                      []struct{ Key, DefaultValue string }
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
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "three", "baseVersion": "one", "baseRevision": b.Revision, "expectedRevision": b.Revision}, 409, nil, nil)
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "three", "baseVersion": "missing"}, 404, nil, nil)
	configHTTP(t, h, "PUT", path, stepMap{"version": "one"}, 409, nil, nil)
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "bad", "steps": []stepMap{{"type": "bogus"}}}, 422, nil, nil)
	for _, suffix := range []string{"/versions/absent", "?version=absent", "/export?version=absent", "/versions/one?revision=missing"} {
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
	url := base + "/stacks"
	pairRequest := stepMap{"templateKind": "group", "templateId": group.ID}
	first := configHTTP(t, h, "POST", url, pairRequest, 202, &pair, key)
	if !bytes.Equal(first, configHTTP(t, h, "POST", url, pairRequest, 202, nil, key)) || len(pair.Members) != 2 || pair.Members[1].TemplateRevision != a.Revision || pair.Run.Steps[1].StepKey != "b:first" {
		t.Fatal("replay or group binding mismatch")
	}
	// A lost HTTP replay entry must leave the committed deployment intact.
	writeFixture(t, h.EnvDB(), `DELETE FROM api_idempotency_keys WHERE idem_key=$1`, key[httpx.IdempotencyKeyHeader])
	state := versionState(t, h)
	configHTTP(t, h, "POST", url, pairRequest, 409, nil, key)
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
	var next versionView
	configHTTP(t, h, "POST", path+"/versions", stepMap{"baseVersion": "one", "baseRevision": a.Revision, "version": "three", "expectedRevision": c.Revision, "description": "copy"}, 201, &next, nil)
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
	p := configSave(t, h, versionInput("product"))
	fromProduct(t, h, p)
	path := base + "/templates/" + p
	var group struct{ ID string }
	configHTTP(t, h, "POST", otherBase+"/run-groups", stepMap{"name": "hidden", "members": []stepMap{{"templateId": b.ID}}}, 201, &group, nil)
	var stack versionStack
	configHTTP(t, h, "POST", otherBase+"/stacks", stepMap{"templateId": b.ID, "name": "hidden"}, 202, &stack, nil)
	before := versionState(t, h)
	for _, url := range []string{"/stacks/" + stack.ID, "/stacks/" + stack.ID + "/logs", "/run-groups/" + group.ID} {
		configHTTP(t, h, "GET", base+url, nil, 404, nil, nil)
	}
	for _, url := range []string{"/records", "/run-groups", "/templates"} {
		if bytes.Contains(configHTTP(t, h, "GET", base+url, nil, 200, nil, nil), []byte("hidden")) {
			t.Fatal("foreign record leak")
		}
	}
	configHTTP(t, h, "POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": group.ID}, 404, nil, nil)
	for _, tail := range []string{"", "/versions", "/versions/one", "/export"} {
		configHTTP(t, h, "GET", base+"/templates/"+b.ID+tail, nil, 404, nil, nil)
	}
	configHTTP(t, h, "POST", base+"/templates/"+b.ID+"/versions", stepMap{"version": "new"}, 404, nil, nil)
	configHTTP(t, h, "POST", base+"/stacks", stepMap{"templateId": b.ID, "templateVersion": "one"}, 404, nil, nil)
	configHTTP(t, h, "GET", otherBase+"/templates/"+a+"/versions", nil, 404, nil, nil)
	configHTTP(t, h, "PUT", path, stepMap{"readOnly": false}, 409, nil, nil)
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "new"}, 409, nil, nil)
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

// fromProduct marks a template as one that came with a product version.
func fromProduct(t *testing.T, h *sampleproduct.ClusterHarness, id string) {
	t.Helper()
	writeFixture(t, h.EnvDB(), `UPDATE deploy_template_versions SET source_version_id='product-source' WHERE template_id=$1`, id)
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
		{"deploy_stacks", "/stacks", stepMap{"templateKind": "group", "templateId": g.ID}},
		{"audit_env_events", "/stacks", stepMap{"templateKind": "group", "templateId": g.ID}},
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
	for _, scenario := range []string{"same_number", "edit", "revoke", "stale_stack", "old_put", "group", "pinned", "old_branch"} {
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
				url = base + "/stacks"
				body = stepMap{"templateKind": "group", "templateId": g.ID}
			case "old_branch":
				n = 1
				body = stepMap{"version": "three", "baseVersion": "one", "baseRevision": current["one"].Revision, "expectedRevision": current["two"].Revision}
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
			if scenario == "stale_stack" || scenario == "old_put" || scenario == "old_branch" {
				if scenario == "old_branch" {
					v = "one"
				}
				if _, err := tx.Exec(`UPDATE deploy_template_versions SET description=$2,revision=rpad($2,64,'0') WHERE template_id=$1 AND version=$3 AND live`, id, scenario, v); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "group" {
				if _, err := tx.Exec(`UPDATE deploy_run_groups SET name='changed',revision='changed' WHERE id=$1`, g.ID); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "pinned" {
				if _, err := tx.Exec(`UPDATE deploy_template_versions SET description='amended',revision=repeat('a',64) WHERE template_id=$1 AND version='one' AND live`, id); err != nil {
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
			if scenario == "stale_stack" || scenario == "old_put" || scenario == "old_branch" {
				var ok bool
				if err := db.QueryRow(`SELECT EXISTS(SELECT FROM deploy_template_versions WHERE template_id=$1 AND live AND description=$2) AND NOT EXISTS(SELECT FROM deploy_template_versions WHERE template_id=$1 AND version='three') AND NOT EXISTS(SELECT FROM deploy_stacks) AND NOT EXISTS(SELECT FROM exec_runs)`, id, scenario).Scan(&ok); err != nil || !ok {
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
	for _, suffix := range []string{"?version=%zz", "?version=", "?version=one&version=two", "/versions/one?version=two", "?revision=%20", "/export?revision=1&revision=2", "/versions/one?rev=bad"} {
		configHTTP(t, h, "GET", path+suffix, nil, 400, nil, nil)
	}
	for _, q := range []string{"version=%zz", "revision=", "version=one&version=two", "rev=bad"} {
		configHTTP(t, h, "POST", path+"/save-as?"+q, stepMap{"name": "wrong source"}, 400, nil, nil)
	}
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "bad/name"}, 422, nil, nil)
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "three", "expectedRevision": nil}, 422, nil, nil)
	raw := configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "missing", "members": []stepMap{
		{"templateId": id}, {"templateId": "missing"}, {"templateId": id, "templateVersion": "absent"}, {"templateId": "missing"},
	}}, 422, nil, nil)
	for _, field := range []string{"members[1].templateId", "members[2].templateVersion", "members[3].templateId"} {
		if !bytes.Contains(raw, []byte(field)) {
			t.Fatalf("missing field %s in %s", field, raw)
		}
	}
	unchangedVersions(t, h, before)
	var g, st versionStack
	configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "mixed", "members": []stepMap{
		{"key": "old", "templateId": id, "templateVersion": "one"}, {"key": "new", "templateId": id, "templateVersion": "two"},
		{"key": "again", "templateId": id}, {"key": "oldagain", "templateId": id, "templateVersion": "one"}}}, 201, &g, nil)
	configHTTP(t, h, "POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": g.ID}, 202, &st, nil)
	if len(st.Members) != 4 || len(st.Run.Steps) != 4 || st.Members[0].TemplateRevision == st.Members[1].TemplateRevision ||
		st.Members[1].TemplateRevision != st.Members[2].TemplateRevision || st.Members[0].TemplateRevision != st.Members[3].TemplateRevision {
		t.Fatal("mixed version group resolved the wrong revisions")
	}
	for i, want := range []string{"old:a", "new:b", "again:b", "oldagain:a"} {
		if st.Run.Steps[i].StepKey != want {
			t.Fatalf("step %d: got %s, want %s", i, st.Run.Steps[i].StepKey, want)
		}
	}
	var same bool
	err := db.QueryRow(`SELECT r.inputs_json->'members'=s.members AND r.source_ref=s.run_group_id AND r.environment_id=$2 FROM deploy_stacks s JOIN exec_runs r ON r.id=s.execution_run_id WHERE s.id=$1`, st.ID, h.EnvID).Scan(&same)
	if err != nil || !same {
		t.Fatal("kernel and stack disagree")
	}
	for _, v := range versionsOf(t, h, path, "two") {
		if len(v.RunGroups) != 1 || v.RunGroups[0].ID != g.ID || v.DeployCount != 1 {
			t.Fatal("mixed references or count")
		}
	}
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
	f.exec(`UPDATE env_api_call_rules SET deleted_at=now()`)
	input := stepMap{"templateId": id, "templateVersion": old.Version}
	invokeAPI(t, mux, "POST", "deploy/stacks", input, 422)
	if f.runs() != 0 || f.sends.Load() != 0 {
		t.Fatal("stale API authorization admitted")
	}
	f.exec(`UPDATE env_api_call_rules SET deleted_at=NULL`)
	raw := invokeAPI(t, mux, "POST", "deploy/stacks", input, 202)
	if f.sends.Load() != 1 || bytes.Contains(raw, []byte(testMarker)) || bytes.Contains(raw, []byte(apiBase)) {
		t.Fatal("controlled API response or dispatch mismatch")
	}
}

// A cache miss must preserve the actor and environment scope of a deployment key.
func TestDeploymentReplayAcrossTemplateKinds(t *testing.T) {
	f := newAPIFixture(t)
	mux, _ := f.routes()
	id := saveAPI(t, mux, versionInput("local"))
	var group versionStack
	raw := invokeAPI(t, mux, "POST", "deploy/run-groups", stepMap{"name": "pinned", "members": []stepMap{{"templateId": id}}}, 201)
	if json.Unmarshal(raw, &group) != nil || group.ID == "" {
		t.Fatal("missing group")
	}
	post := func(path, key string, body stepMap, want int) {
		t.Helper()
		data, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/"+apiEnv+"/deploy/"+path, bytes.NewReader(data))
		req.Header.Set(httpx.IdempotencyKeyHeader, key)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s returned %d, want %d", path, res.Code, want)
		}
	}
	post("stacks", "intent-1", stepMap{"templateId": id}, 202)
	post("stacks", "intent-1", stepMap{"templateKind": "group", "templateId": group.ID}, 409)
	if f.runs() != 1 || f.count(`SELECT count(*) FROM deploy_stacks`) != 1 {
		t.Fatal("duplicate deployment after cache loss")
	}
	post("stacks", "intent-2", stepMap{"templateKind": "group", "templateId": group.ID}, 202)
	if f.runs() != 2 || f.count(`SELECT count(*) FROM deploy_stacks`) != 2 {
		t.Fatal("distinct intent rejected")
	}
}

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
				mux, engine := f.routes()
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
					in = stepMap{"templateKind": "group", "templateId": saved.ID}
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
				if post() != 202 {
					t.Fatal("initial stack not admitted")
				}
				original := f.run(engine)
				if original.IdempotencyKey != "deploy-run:"+store.TokenDigest(apiActor+"\x00"+key) {
					t.Fatal("deployment key depends on path or resolved step types")
				}
				sends := f.sends.Load()
				invokeAPI(t, mux, "PUT", "deploy/templates/"+id, stepMap{"steps": second["steps"]}, 200)
				if post() != 409 || f.runs() != 1 || f.sends.Load() != sends {
					t.Fatal("replay after same-number edit changed execution")
				}
			})
		}
	}
}

// Use the ordinary viewer authorization path without creating any actual runs.
func TestTemplateListUsagePermissionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	member, role := configUser(t, h)
	configHTTP(t, h, "PUT", role, stepMap{"level": "read"}, 200, nil, nil)
	id := configSave(t, h, versionInput("first"))
	configHTTP(t, h, "POST", configURL(h)+"/stacks", stepMap{"templateId": id}, 202, nil, nil)
	off := configSave(t, h, stepMap{"name": "全部停用", "steps": []stepMap{{"type": "startStep", "key": "off", "name": "禁用步骤", "disable": true}}})
	before := versionState(t, h)
	path := configURL(h) + "/templates"
	var page struct {
		Items []struct {
			ID, Description                        string
			DeployCount, StepCount, ParameterCount int
			Runnable                               bool
		}
	}
	raw := configHTTP(t, member, "GET", path, nil, 200, &page, nil)
	if len(page.Items) != 2 || page.Items[1].ID != id || page.Items[1].Description != "initial" || page.Items[1].DeployCount != 1 || page.Items[1].StepCount != 1 || page.Items[1].ParameterCount != 1 || !page.Items[1].Runnable ||
		page.Items[0].ID != off || page.Items[0].Runnable || page.Items[0].StepCount != 1 || page.Items[0].ParameterCount != 0 {
		t.Fatalf("viewer summary: %+v", page.Items)
	}
	for _, key := range []string{`"parameters":`, `"steps":`, `"createdBy":`} {
		if bytes.Contains(raw, []byte(key)) {
			t.Fatalf("unexpected list field %s", key)
		}
	}
	var detail versionView
	configHTTP(t, member, "GET", path+"/"+id, nil, 200, &detail, nil)
	if len(detail.Steps) != 1 || detail.Steps[0].Key != "first" || detail.Description != "initial" {
		t.Fatal("detail lost template content")
	}
	configHTTP(t, member, "GET", "/api/v1/environments/main/deploy/templates", nil, 404, nil, nil)
	configHTTP(t, h, "DELETE", role, nil, 200, nil, nil)
	configHTTP(t, member, "GET", path, nil, 404, nil, nil)
	unchangedVersions(t, h, before)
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
	configHTTP(t, operator, "POST", base+"/import", stepMap{"formatVersion": 1, "template": file}, 201, &imported, nil)
	configHTTP(t, h, "PUT", role, stepMap{"level": "read"}, 200, nil, nil)
	before := versionState(t, h)
	verify := func(reader *sampleproduct.ClusterHarness, visible bool) {
		t.Helper()
		var page struct {
			Items []struct {
				ID, Revision  string
				UpdatedByName *string
			}
		}
		raw := configHTTP(t, reader, "GET", base, nil, 200, &page, nil)
		if len(page.Items) != 2 || bytes.Contains(raw, []byte("input-marker")) || bytes.Contains(raw, []byte("untrusted")) || bytes.Contains(raw, []byte("config-operator")) || bytes.Contains(raw, []byte(`"updatedBy":`)) {
			t.Fatal("unexpected identity data")
		}
		if bytes.Contains(raw, []byte(`"createdBy":`)) {
			t.Fatal("creator id returned by list")
		}
		for _, x := range page.Items {
			if (x.UpdatedByName != nil) != visible || visible && *x.UpdatedByName != "配置执行" {
				t.Fatal("wrong updater")
			}
			if x.ID == original.ID && x.Revision != changed.Revision {
				t.Fatal("read changed revision")
			}
		}
	}
	if original.CreatedBy == "" || imported.CreatedBy == "" || original.CreatedBy == imported.CreatedBy || changed.CreatedBy != original.CreatedBy {
		t.Fatal("creator/editor fixture")
	}
	verify(operator, true)
	verify(h, true)
	configHTTP(t, h, "DELETE", role, nil, 200, nil, nil)
	configHTTP(t, operator, "GET", base, nil, 404, nil, nil)
	verify(h, false)
	unchangedVersions(t, h, before)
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
	configHTTP(t, h, "GET", base+"/templates/missing/versions", nil, 404, nil, nil)
	for _, q := range []string{"revision=" + one.Revision + "&revision=" + two.Revision, "revision=", "revision=%20", "revision=%zz", "revision=%00", "version=two"} {
		configHTTP(t, h, "DELETE", path+"/versions/one?"+q, nil, 400, nil, nil)
	}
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
