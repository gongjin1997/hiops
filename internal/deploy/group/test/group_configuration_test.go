package group_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/store"

	"hiops/internal/deploy/contract"
)

func TestAppModelGroupOwnedConfigurationDefaults(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(configcenter.Schema + `
INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES
('ops_configlabel_t','local-label','{"appId":"owner","labelName":"local"}'),
('ops_configlabel_t','foreign-label','{"appId":"foreign","labelName":"foreign"}'),
('ops_configparams_t','local-flag','{"appId":"owner","confId":"local-label","key":"flag","type":"string","value":"true"}'),
('ops_configparams_t','foreign-flag','{"appId":"foreign","confId":"local-label","key":"flag","type":"string","value":"false"}'),
('ops_configparams_t','redacted','{"appId":"owner","confId":"local-label","key":"unused","type":"pwd","value":"redacted-fixture"}')`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerGroupMux(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	call := func(method, path, body, code string) contract.Document {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("appid", "owner")
		req.Header.Set("userid", "operator")
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var reply contract.Document
		if err := json.NewDecoder(response.Body).Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK || reply.String("code") != code {
			t.Fatalf("%s: HTTP %d, code=%s, message=%s", path, response.StatusCode, reply.String("code"), reply.String("msg"))
		}
		return reply
	}
	source := call("POST", contract.Prefix+"/save", `{"amName":"source","amVersion":"1","share":"N","amType":"app",
"steps":[{"stepType":"startStep","stepName":"ready"}]}`, "200").String("data")
	receiver := call("POST", contract.Prefix+"/save", fmt.Sprintf(`{"amName":"receiver","amVersion":"1","share":"N","amType":"app",
"steps":[{"stepType":"sleepStep","stepName":"await","startAmId":%q,"startName":"ready","amName":"source","skip":"${flag}"}]}`, source), "200").String("data")
	saveGroup := func(name, label string) string {
		t.Helper()
		call("POST", contract.GroupPrefix+"/save", fmt.Sprintf(`{"groupName":%q,"groupVersion":"1","serviceName":"service","microService":"app",
"defaultFlageId":%q,"amMembers":[{"amId":%q,"aliaName":"receiver"},{"amId":%q,"aliaName":"source"}]}`, name, label, receiver, source), "200")
		rows := call("POST", contract.GroupPrefix+"/query", fmt.Sprintf(`{"groupName":%q}`, name), "200").Objects("data")
		if len(rows) != 1 {
			t.Fatalf("expected one group, got %d", len(rows))
		}
		return rows[0].String("id")
	}
	deploy := func(id, name, extra, code string) contract.Document {
		t.Helper()
		return contract.ObjectField(call("POST", contract.GroupPrefix+"/deploy",
			fmt.Sprintf(`{"groupId":%q,"jobName":%q,"timeout":30%s}`, id, name, extra), code), "data")
	}
	check := func(run contract.Document, want string) {
		t.Helper()
		members := run.Objects("groupMembers")
		if run.String("status") != "success" || len(members) != 2 {
			t.Fatalf("unexpected group result with %d members", len(members))
		}
		var message string
		var clean bool
		err := db.QueryRow(`SELECT l.payload#>>'{execResult,0,msg}',
 NOT EXISTS (SELECT 1 FROM jsonb_array_elements(j.payload->'inputParams') p
   WHERE p ? 'value' OR p->>'key'='unused')
 FROM `+store.LegacyTablePrefix+`deployment_doc l JOIN `+store.LegacyTablePrefix+`deployment_doc t ON t.id=l.payload->>'taskId'
 JOIN `+store.LegacyTablePrefix+`deployment_doc j ON j.id=t.payload->>'jobId'
 WHERE l.family=$1 AND t.family=$2 AND j.family=$3 AND j.id=$4 AND t.payload->>'taskName'='await'`,
			contract.TaskLogFamily, contract.TaskFamily, contract.ModelJobFamily, members[0].String("jobId")).Scan(&message, &clean)
		if err != nil || message != want || !clean {
			t.Fatalf("unexpected wait receipt: %q, redacted=%v (%v)", message, clean, err)
		}
	}
	owned := saveGroup("owned", "local-label")
	check(deploy(owned, "use-label", "", "200"), "skip=true,步骤跳过")
	const explicit = `,"inputParams":[{"key":"flag","type":"string","value":"false"}]`
	check(deploy(owned, "override-label", explicit, "200"), "获取启动信号")
	foreign := saveGroup("foreign", "foreign-label")
	deploy(foreign, "deny-foreign", explicit, "201")
	missing := saveGroup("missing", "recover-label")
	deploy(missing, "retry-label", "", "201")
	var failedWrites int
	if err := db.QueryRow(`SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc
WHERE family IN ($1,$2) AND payload->>'jobName' IN ('deny-foreign','retry-label','deny-foreign_receiver','retry-label_receiver')`,
		contract.ModelGroupJobFamily, contract.ModelJobFamily).Scan(&failedWrites); err != nil || failedWrites != 0 {
		t.Fatalf("failed label left %d jobs (%v)", failedWrites, err)
	}
	if _, err := db.Exec(`INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES
('ops_configlabel_t','recover-label','{"appId":"owner","labelName":"recovered"}'),
('ops_configparams_t','recovered-flag','{"appId":"owner","confId":"recover-label","key":"flag","type":"string","value":"true"}')`); err != nil {
		t.Fatal(err)
	}
	check(deploy(missing, "retry-label", "", "200"), "skip=true,步骤跳过")
}
