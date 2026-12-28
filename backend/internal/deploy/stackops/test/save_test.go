package stackops_test

import (
	"encoding/json"
	"slices"
	"testing"
)

// Saving reports every problem at once, each on the field it belongs to, and
// refuses what could only fail when the command or check runs.
func TestStackOpsSaveValidationPostgres(t *testing.T) {
	f := commandFixture(t, 60)
	seed(t, f.db, `INSERT INTO ops_scripts(id,appid,script_name,type,content,sha256,script_status,execute_user,param_rules,registry_revision)
 VALUES ('no-user','app-demo','no-user','shell','echo',encode(sha256('echo'::bytea),'hex'),'approved','','{}',1),
        ('strict','app-demo','strict','shell','echo',encode(sha256('echo'::bytea),'hex'),'approved','runner','{"port":"[0-9]+","site":"[a-z]+"}',1)`)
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
		{"host name", `{"commands":[{"commandName":"a","scriptId":"strict","paramMappings":{"port":"1","site":"${hostName}"}}]}`, []string{"commands[0].paramMappings.site"}},
		{"host parameter", `{"commands":[{"commandName":"a","scriptId":"strict","paramMappings":{"port":"1","site":"${nodes}"}}]}`, []string{"commands[0].paramMappings.site"}},
		{"sensitive parameter", `{"commands":[{"commandName":"a","scriptId":"strict","paramMappings":{"port":"1","site":"${secretKey}"}}]}`, []string{"commands[0].paramMappings.site"}},
		{"open reference", `{"commands":[{"commandName":"a","scriptId":"strict","paramMappings":{"port":"1","site":"${envTag"}}]}`, []string{"commands[0].paramMappings.site"}},
		{"head without body", `{"statusChecks":[{"name":"h","checkType":"http","config":{"method":"HEAD","url":"http://127.0.0.1/","expectBodyContains":"ok"}}]}`, []string{"statusChecks[0].config.expectBodyContains"}},
		{"credentials", `{"statusChecks":[{"name":"h","checkType":"http","config":{"url":"http://u:p@127.0.0.1/","headers":{"Authorization":"x"}}}]}`, []string{"statusChecks[0].config.headers", "statusChecks[0].config.url"}},
	} {
		if got := fields(tc.body); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
	// The account comes from the registration, whatever the request says.
	f.expect(t, "PUT", cfgURL, `{"commands":[{"commandName":"a","scriptId":"strict","execUser":"root","paramMappings":{"port":"1","site":"${envTag}"}}]}`, 200)
	saved := f.read(t, cfgURL)["commands"].([]any)[0].(map[string]any)
	if saved["execUser"] != "runner" || saved["scriptName"] != "strict" || saved["timeoutSeconds"] != float64(300) {
		t.Fatalf("saved %v", saved)
	}
	f.expect(t, "PUT", "/api/v1/environments/main/deploy/templates/tpl-demo/stack-ops", `{"commands":[],"statusChecks":[]}`, 422)
	f.expect(t, "PUT", "/api/v1/environments/main/deploy/templates/tpl-demo/stack-ops?version=v9", `{"commands":[],"statusChecks":[]}`, 404)
	f.expect(t, "PUT", cfgURL, `{"commands":[],"checks":[]}`, 400)
}
