package stackops_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/testkit"
)

// Saving reports every problem at once, each on the field it belongs to, and
// refuses what could only fail when the command or check runs.
func TestStackOpsSaveValidationPostgres(t *testing.T) {
	f := commandFixture(t, 60)
	seed(t, f.db, `INSERT INTO ops_scripts(environment_id,id,script_name,type,file_id,sha256,script_status,execute_user,param_rules,registry_revision)
 VALUES ('main','no-user','no-user','shell',$1,encode(sha256('echo'::bytea),'hex'),'approved','','{}',1),
        ('main','strict','strict','shell',$1,encode(sha256('echo'::bytea),'hex'),'approved','runner','{"port":"[0-9]+","site":"[a-z]+"}',1)`, testkit.ScriptFile(t, f.db, "main", "echo"))
	fields := func(body string) []string {
		t.Helper()
		w := f.send("PUT", cfgURL, body)
		if w.Code != 422 {
			t.Fatalf("status %d body %s", w.Code, w.Body.String())
		}
		var out struct {
			Error struct {
				Details struct {
					Fields []struct{ Field, Message string }
				}
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, item := range out.Error.Details.Fields {
			names = append(names, item.Field)
		}
		slices.Sort(names)
		return names
	}
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"missing references", `{"commands":[{"commandName":"start","scriptId":"absent"}],"statusChecks":[{"name":"status","checkType":"script","config":{"scriptId":"absent"}}]}`, []string{"commands[0].scriptId", "statusChecks[0].config.scriptId"}},
		{"every row", `{"commands":[
 {"commandName":"","scriptId":"","timeoutSeconds":86401,"paramMappings":{}},
 {"commandName":"a","scriptId":"no-user","paramMappings":{}},
 {"commandName":"a","scriptId":"strict","paramMappings":{"port":"abc","extra":"1"}}],
 "statusChecks":[
 {"name":"c","checkType":"tcp","timeoutSeconds":121,"config":{"host":"localhost","port":70000}},
 {"name":"d","checkType":"script","config":{"scriptId":"strict","scriptArgs":{"port":"80"}}}]}`, []string{
			"commands[0].commandName", "commands[0].scriptId", "commands[0].timeoutSeconds",
			"commands[1].scriptId",
			"commands[2].commandName", "commands[2].paramMappings.extra", "commands[2].paramMappings.port", "commands[2].paramMappings.site",
			"statusChecks[0].config.port", "statusChecks[0].timeoutSeconds",
			"statusChecks[1].config.scriptArgs.site"}},
		{"host name", `{"commands":[{"commandName":"a","scriptId":"strict","paramMappings":{"port":"1","site":"${hostName}"}}],"statusChecks":[]}`, []string{"commands[0].paramMappings.site"}},
		{"host parameter", `{"commands":[{"commandName":"a","scriptId":"strict","paramMappings":{"port":"1","site":"${nodes}"}}],"statusChecks":[]}`, []string{"commands[0].paramMappings.site"}},
		{"sensitive parameter", `{"commands":[{"commandName":"a","scriptId":"strict","paramMappings":{"port":"1","site":"${secretKey}"}}],"statusChecks":[]}`, []string{"commands[0].paramMappings.site"}},
		{"open reference", `{"commands":[{"commandName":"a","scriptId":"strict","paramMappings":{"port":"1","site":"${envTag"}}],"statusChecks":[]}`, []string{"commands[0].paramMappings.site"}},
		{"head without body", `{"statusChecks":[{"name":"h","checkType":"http","config":{"method":"HEAD","url":"http://127.0.0.1/","expectBodyContains":"ok"}}],"commands":[]}`, []string{"statusChecks[0].config.expectBodyContains"}},
		{"credentials", `{"statusChecks":[{"name":"h","checkType":"http","config":{"url":"http://u:p@127.0.0.1/","headers":{"Authorization":"x"}}}],"commands":[]}`, []string{"statusChecks[0].config.headers", "statusChecks[0].config.url"}},
	} {
		if got := fields(tc.body); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
	// The account comes from the registration, whatever the request says.
	f.expect(t, "PUT", cfgURL, `{"commands":[{"commandName":"a","scriptId":"strict","execUser":"root","paramMappings":{"port":"1","site":"${envTag}"}}],"statusChecks":[]}`, 200)
	saved := f.read(t, cfgURL)["commands"].([]any)[0].(map[string]any)
	if saved["execUser"] != "runner" || saved["scriptName"] != "strict" || saved["timeoutSeconds"] != float64(300) {
		t.Fatalf("saved %v", saved)
	}
	f.expect(t, "PUT", "/api/v1/environments/main/deploy/templates/tpl-demo/stack-ops", `{"commands":[],"statusChecks":[]}`, 422)
	f.expect(t, "PUT", "/api/v1/environments/main/deploy/templates/tpl-demo/stack-ops?version=v9", `{"commands":[],"statusChecks":[]}`, 404)
	f.expect(t, "PUT", cfgURL, `{"commands":[],"checks":[]}`, 400)
}

func TestStackOpsTemplateScopePostgres(t *testing.T) {
	f := setup(t)
	f.expect(t, "PUT", cfgURL, four, 200)
	path, _, _ := strings.Cut(cfgURL, "?")
	for _, method := range []string{"GET", "PUT"} {
		for _, tc := range []struct {
			q    string
			code int
		}{
			{"", 422}, {"?version=%20", 422}, {"?version=v9", 404},
			{"?version=v1&version=v2", 400}, {"?version=v1&version=v1", 400},
			{"?version=v1&revision=other", 400}, {"?version=v1&version=%ZZ", 400},
		} {
			raw := ""
			if method == "PUT" {
				raw = `{"commands":[],"statusChecks":[]}`
			}
			if got := f.send(method, path+tc.q, raw).Code; got != tc.code {
				t.Errorf("%s %s = %d, want %d", method, tc.q, got, tc.code)
			}
		}
	}
	if checks := f.read(t, cfgURL)["statusChecks"].([]any); len(checks) != 4 {
		t.Errorf("invalid update replaced %d checks", 4-len(checks))
	}
	f.expect(t, "PUT", cfgURL, four, 200)
	seed(t, f.db, `UPDATE deploy_template_stack_checks SET config='null'::jsonb WHERE id='tcp'`)
	f.expect(t, "GET", cfgURL, "", 422)
}

func TestStackOpsTemplateLockPostgres(t *testing.T) {
	f := setup(t)
	f.expect(t, "PUT", cfgURL, four, 200)
	tx, err := f.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = contract.LockModelWrites(t.Context(), tx, "main"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`UPDATE deploy_template_versions SET live=false WHERE template_id='tpl-demo' AND version='v1'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- f.send("PUT", cfgURL, `{"commands":[],"statusChecks":[]}`).Code }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting bool
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("save did not wait for the template lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got != 404 {
		t.Errorf("saved after template version was removed: %d", got)
	}
	var count int
	if err := f.db.QueryRow(`SELECT count(*) FROM deploy_template_stack_checks WHERE template_id='tpl-demo' AND template_version='v1'`).Scan(&count); err != nil || count != 4 {
		t.Fatalf("still expected four checks: count=%d err=%v", count, err)
	}
}

func TestStackOpsReplacePostgres(t *testing.T) {
	f := setup(t)
	f.expect(t, "PUT", cfgURL, four, 200)
	count := func() int {
		t.Helper()
		var n int
		if err := f.db.QueryRow(`SELECT count(*) FROM audit_env_events WHERE action='deploy.template.stack_ops.save'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	audits := count()
	unchanged := func() {
		t.Helper()
		if n := count(); n != audits {
			t.Errorf("audits=%d, want %d", n, audits)
		}
		if n := len(f.read(t, cfgURL)["statusChecks"].([]any)); n != 4 {
			t.Errorf("checks=%d, want 4", n)
		}
	}
	for _, body := range []string{"null", "{}", `{"commands":[]}`, `{"statusChecks":[]}`, `{"commands":null,"statusChecks":[]}`, `{"commands":[],"statusChecks":null}`} {
		if got := f.send("PUT", cfgURL, body).Code; got != 422 {
			t.Errorf("%s: %d, want 422", body, got)
		}
	}
	unchanged()
	seed(t, f.db, `CREATE FUNCTION omit_ops_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$`)
	const empty = `{"commands":[],"statusChecks":[]}`
	for _, tc := range []struct{ event, table, body string }{
		{"INSERT", "checks", four}, {"DELETE", "checks", empty},
		{"INSERT", "commands", commandOnly},
	} {
		seed(t, f.db, "CREATE TRIGGER omit_ops BEFORE "+tc.event+" ON deploy_template_stack_"+tc.table+" FOR EACH ROW EXECUTE FUNCTION omit_ops_write()")
		if got := f.send("PUT", cfgURL, tc.body).Code; got != 500 {
			t.Errorf("%s %s: %d, want 500", tc.event, tc.table, got)
		}
		seed(t, f.db, "DROP TRIGGER omit_ops ON deploy_template_stack_"+tc.table)
		unchanged()
	}
	f.expect(t, "PUT", cfgURL, empty, 200)
	if count() != audits+1 || len(f.read(t, cfgURL)["statusChecks"].([]any)) != 0 {
		t.Fatal("explicit clear did not commit")
	}
}

func TestStackOpsSaveBatchPostgres(t *testing.T) {
	f := setup(t)
	var commands, checks []string
	for i := range 64 {
		commands = append(commands, fmt.Sprintf(`{"id":"m%d","commandName":"cmd-%02d","scriptId":"script-demo","paramMappings":{"zone":"z%d"}}`, i, i, i))
		checks = append(checks, fmt.Sprintf(`{"id":"c%d","name":"check-%02d","checkType":"script","config":{"scriptId":"script-demo","scriptArgs":{"zone":"z%d"}}}`, i, i, i))
	}
	body := `{"commands":[` + strings.Join(commands, ",") + `],"statusChecks":[` + strings.Join(checks, ",") + `]}`
	f.expect(t, "PUT", cfgURL, body, 200)
	f.expect(t, "PUT", cfgURL, body, 200)
	// 最后一条检查写入失败时，不得留下新命令或丢掉已有检查。
	broken := strings.ReplaceAll(body, "cmd-", "changed-")
	f.expect(t, "PUT", cfgURL, strings.Replace(broken, `"c63"`, `"c62"`, 1), 422)
	f.expect(t, "PUT", cfgURL, strings.Replace(body, `"script-demo"`, `"gone"`, 1), 422)
	cfg := f.read(t, cfgURL)
	cmds, items := cfg["commands"].([]any), cfg["statusChecks"].([]any)
	if len(cmds) != 64 || len(items) != 64 {
		t.Fatalf("commands=%d checks=%d", len(cmds), len(items))
	}
	for i := range cmds {
		cmd := cmds[i].(map[string]any)
		conf := items[i].(map[string]any)["config"].(map[string]any)
		zone := fmt.Sprintf("z%d", i)
		if cmd["commandName"] != fmt.Sprintf("cmd-%02d", i) || cmd["execUser"] != "runner" || conf["executeUser"] != "runner" ||
			cmd["paramMappings"].(map[string]any)["zone"] != zone || conf["scriptArgs"].(map[string]any)["zone"] != zone {
			t.Fatalf("row %d: %v / %v", i, cmd, conf)
		}
	}
	f.expect(t, "PUT", cfgURL, `{"commands":[],"statusChecks":[]}`, 200)
	empty := f.read(t, cfgURL)
	if len(empty["commands"].([]any))+len(empty["statusChecks"].([]any)) != 0 {
		t.Fatal("clear left rows")
	}
}

func TestStackOpsEditConflictPostgres(t *testing.T) {
	f := setup(t)
	const clear = `{"commands":[],"statusChecks":[]}`
	original := f.read(t, cfgURL)["revision"].(string)
	if got := f.request("PUT", cfgURL, clear).Code; got != 422 {
		t.Errorf("missing revision: %d", got)
	}
	// 两份草稿同时从空配置开始。只允许先获得模型锁的一份写入。
	done := make(chan int, 2)
	for _, name := range []string{"first", "second"} {
		go func() {
			body := strings.Replace(four, "A TCP", name, 1)
			done <- f.request("PUT", cfgURL, withRevision(original, body)).Code
		}()
	}
	got := []int{<-done, <-done}
	slices.Sort(got)
	if !slices.Equal(got, []int{200, 409}) {
		t.Fatalf("concurrent saves: %v", got)
	}
	if got := f.request("PUT", cfgURL, withRevision(original, clear)).Code; got != 409 {
		t.Errorf("stale clear: HTTP %d", got)
	}
	current := f.read(t, cfgURL)
	if n := len(current["statusChecks"].([]any)); n != 4 || current["revision"] == original {
		t.Fatalf("lost checks: %d", n)
	}
	var audits int
	if err := f.db.QueryRow(`SELECT count(*) FROM audit_env_events WHERE action='deploy.template.stack_ops.save'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("save audits: %d %v", audits, err)
	}
	if got := f.request("PUT", cfgURL, withRevision(current["revision"].(string), clear)).Code; got != 200 {
		t.Fatalf("fresh clear: %d", got)
	}
}
