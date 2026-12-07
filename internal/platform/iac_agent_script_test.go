package platform

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"liveops/internal/legacyappmodel"
	"liveops/internal/nodeagent"
	"liveops/internal/nodeoperation"
)

func TestIACNativeScriptAdmissionLeaseAndReplayPostgres(t *testing.T) {
	db := environmentTestDB(t)
	const script = "VERSION=fixture_release\nprintf 'accepted_fixture_script\\n'\n"
	digest := releaseHash([]byte(script))
	rule := legacyappmodel.IACScriptRule{Environment: "main", App: "main", User: "fixtureuser", Type: "sh", Digest: digest, Outputs: []string{"VERSION"}}
	cfg, _ := json.Marshal([]legacyappmodel.IACScriptRule{rule})
	rules, err := legacyappmodel.ParseIACScriptRegistry(string(cfg))
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{AdminPassword: testEnvironmentPassword, IACScriptRules: rules}
	server, err := New(t.Context(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	h := server.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	nodes := []string{"host", "host.region"}
	tokens := []string{strings.Repeat("dc", 24), strings.Repeat("ad", 24)}
	for i, name := range nodes {
		if _, err = db.Exec("INSERT INTO nodes(id,project_id,name,environment,address,token_hash,last_seen) VALUES($1,'main',$1,'staging',$2,$3,clock_timestamp())", name, fmt.Sprintf("192.0.2.%d", i+25), tokenDigest(tokens[i])); err != nil {
			t.Fatal(err)
		}
	}
	input := map[string]any{"appid": "main", "type": "script", "agent": "saltstack", "execUser": "fixtureuser", "script": script, "hosts": nodes, "outputs": map[string]string{"first": "host.VERSION", "second": "host.region.VERSION"}, "timeout": 90}
	type response struct {
		Code, Msg string
		Data      struct {
			JobID, Status string
			Outputs       map[string]string
			Stages        map[string]struct {
				Status, ScriptJid string
				Receipt           struct{ ExitCode *int }
			}
		}
	}
	send := func(method, path, key string, body map[string]any) response {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.AddCookie(admin)
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out response
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			out.Code = fmt.Sprint(w.Code)
		}
		return out
	}
	const start = legacyappmodel.IACJobPrefix + "/create"
	key := "recover-response-in-same-env"
	copies := make(chan response, 6)
	for range 6 {
		go func() { copies <- send("POST", start, key, input) }()
	}
	job := ""
	for range 6 {
		out := <-copies
		if out.Code != "200" || out.Data.JobID == "" || (job != "" && job != out.Data.JobID) {
			t.Fatal("concurrent retry did not return original job", out)
		}
		job = out.Data.JobID
	}
	var jobs, targets, documents int
	var private bool
	if err = db.QueryRow(`SELECT (SELECT count(*) FROM liveops_basic_jobs),(SELECT count(*) FROM liveops_basic_targets),
 (SELECT count(*) FROM liveops_deployment_doc WHERE family IN ('iac_job_t','iac_sub_job_t')),
 (SELECT bool_and(payload IS NULL AND strpos(parameters::text,$1)=0) FROM liveops_basic_jobs)
 AND NOT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE strpos(payload::text,$1)>0)
 AND NOT EXISTS(SELECT 1 FROM ops_job_t WHERE strpos(content,$1)>0)`, "accepted_fixture_script").Scan(&jobs, &targets, &documents, &private); err != nil || jobs != 1 || targets != 2 || documents != 3 || !private {
		t.Fatalf("bad admission rows %d/%d/%d private=%t: %v", jobs, targets, documents, private, err)
	}
	input["timeout"] = 91
	if out := send("POST", start, key, input); out.Code != "201" {
		t.Fatal("changed retry", out)
	}
	input["timeout"] = 90
	agent := func(i int, method, path, lease string, body []byte, capable bool, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, nodeoperation.Prefix+path, bytes.NewReader(body))
		r.Header.Set("X-Node-ID", nodes[i])
		r.Header.Set("Authorization", "Bearer "+tokens[i])
		r.Header.Set("X-Lease-Token", lease)
		if capable {
			r.Header.Set(nodeoperation.ScriptReceiptHeader, nodeoperation.ScriptReceiptVersion)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s expected HTTP %d, got %d %s", path, want, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	claim := func(i int, capable bool) *nodeoperation.Work {
		t.Helper()
		var v struct{ Work *nodeoperation.Work }
		raw := agent(i, "POST", "claim", "", nil, capable, 200)
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		return v.Work
	}
	if claim(0, false) != nil {
		t.Fatal("older agent received the native script")
	}
	// A policy writer can hold the environment lock while it changes a node.
	// An agent poll returns no work and can try again after the writer commits.
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := lockReleaseProject(t.Context(), tx, "main"); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if w := claim(0, true); w != nil {
		tx.Rollback()
		t.Fatal("busy policy lock issued a lease")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	work := claim(0, true)
	if work == nil || work.IACScript == nil || work.IACScript.EnvironmentID != "main" || fmt.Sprint(work.IACScript.Outputs) != "[VERSION]" || !work.IACScript.Deadline.After(time.Now()) || work.User != rule.User || work.ScriptDigest != digest {
		t.Fatal("incomplete work", work)
	}
	if claim(0, true) != nil {
		t.Fatal("running lease reissued")
	}
	zero := 0
	result := nodeoperation.Result{Success: true, Message: "site fixture", IACScript: &nodeoperation.IACScriptResult{Digest: digest, User: rule.User, ExitCode: &zero, Outputs: map[string]string{"VERSION": "1"}}}
	raw, _ := json.Marshal(result)
	resultPath := work.ID + "/result"
	agent(1, "POST", resultPath, work.Lease, raw, true, 404)
	agent(0, "POST", resultPath, work.Lease, bytes.Replace(raw, []byte(`"VERSION":"1"`), []byte(`"VERSION":"d","VERSION":"1"`), 1), true, 400)
	agent(0, "POST", resultPath, work.Lease, bytes.Replace(raw, []byte(`"VERSION":"1"`), []byte(`"VERSION":null`), 1), true, 400)
	agent(0, "POST", resultPath, work.Lease, bytes.Replace(raw, []byte(digest), []byte(strings.Repeat("0", 64)), 1), true, 422)
	agent(0, "POST", resultPath, work.Lease, bytes.Replace(raw, []byte("VERSION"), []byte("OTHER"), 1), true, 422)
	agent(0, "POST", resultPath, work.Lease, raw, true, 200)
	agent(0, "POST", resultPath, work.Lease, raw, true, 200)
	agent(0, "POST", resultPath, work.Lease, bytes.Replace(raw, []byte("site fixture"), []byte("late conflicting receipt"), 1), true, 409)
	logs := legacyappmodel.IACJobPrefix + "/logs/" + job
	first := send("GET", logs, "", nil)
	if first.Code != "200" || first.Data.Status != "running" || first.Data.Outputs["first"] != "1" || len(first.Data.Outputs) != 1 || first.Data.Stages["host"].ScriptJid != work.ID {
		t.Fatal(first)
	}
	// After the first success, changing the effective risk policy prevents a
	// new lease. The prior receipt stays available under the original job.
	if _, err = db.Exec("INSERT INTO sys_data_dictionary_t(dic_code,dic_name,dic_parent_code,dic_ext_value1) VALUES('block-fixed','changed','script_risk_patterns','accepted_fixture_script')"); err != nil {
		t.Fatal(err)
	}
	if claim(1, true) != nil {
		t.Fatal("changed risk policy issued a lease")
	}
	res := send("GET", logs, "", nil)
	if res.Code != "200" || res.Data.Status != "fail" || len(res.Data.Outputs) != 1 || res.Data.Outputs["first"] != "1" || res.Data.Stages["host.region"].Status != "fail" {
		t.Fatal("partial results and risk refusal", res)
	}
	if out := send("POST", start, "new-operation", input); out.Code != "201" {
		t.Fatal("current risk rule did not reject new work", out)
	}
	// A restarted instance can read the bookmark after the rules and recent
	// heartbeats have gone away, without resubmitting to the legacy transport.
	opts.IACScriptRules = nil
	restarted, err := New(t.Context(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	h = restarted.Handler(nil)
	if _, err = db.Exec("UPDATE nodes SET last_seen=NULL WHERE id=ANY('{host,host.region}')"); err != nil {
		t.Fatal(err)
	}
	out := send("POST", start, key, input)
	if out.Code != "200" || out.Data.JobID != job {
		t.Fatal("accepted retry lost its bookmark", out)
	}
	if err = db.QueryRow("SELECT count(*) FROM liveops_basic_jobs").Scan(&jobs); err != nil || jobs != 1 {
		t.Fatal(jobs, err)
	}
}

func TestIACNativeScriptInNewEnvironmentPostgres(t *testing.T) {
	first, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	env := createProjectionEnvironment(t, h, admin, "脚本新环境")
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	const body = "RELEASE=approved\n"
	digest := releaseHash([]byte(body))
	spec := legacyappmodel.IACScriptRule{Environment: env, App: env, User: account.Username, Type: "sh", Digest: digest, Outputs: []string{"RELEASE"}}
	wire, _ := json.Marshal([]legacyappmodel.IACScriptRule{spec})
	opts := first.options
	opts.IACScriptRules, err = legacyappmodel.ParseIACScriptRegistry(string(wire))
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), first.DB, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h = s.Handler(nil)
	scope, err := s.legacyEnvironment(t.Context(), env)
	if err != nil {
		t.Fatal(err)
	}
	const node = "edge-new"
	const token = "fixture-native-additional-env-agent"
	if _, err = s.DB.Exec("INSERT INTO nodes(id,name,project_id,environment,address,token_hash,last_seen) VALUES($1,$1,$2,'staging','192.0.2.81',$3,clock_timestamp())", node, env, tokenDigest(token)); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "approved.sh")
	if err = os.WriteFile(file, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "ops.json")
	wire, _ = json.Marshal([]map[string]any{{"environmentId": env, "application": env, "environment": "staging", "executeUser": account.Username, "scriptType": "sh", "sha256": digest, "file": file, "outputs": []string{"RELEASE"}}})
	if err = os.WriteFile(manifest, wire, 0600); err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(h)
	defer api.Close()
	root := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- nodeagent.Run(ctx, nodeagent.Options{Root: root, ServerURL: api.URL, NodeID: node, Token: token, IACOperationsFile: manifest, PollInterval: 20 * time.Millisecond})
	}()
	defer func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("node did not return")
		}
	}()
	create := legacyappmodel.IACJobPrefix + "/create"
	q := "?viewEnvironment=" + env
	input := map[string]any{"type": "script", "agent": "go", "execUser": account.Username, "appid": env, "hosts": []string{node}, "script": body, "outputs": map[string]string{"release": node + ".RELEASE"}}
	var acceptance struct {
		Code, Msg string
		Data      struct{ JobID string }
	}
	identityRequest(t, h, "POST", create+q, input, admin, 200, &acceptance)
	if acceptance.Code != "200" || acceptance.Data.JobID == "" {
		t.Fatal(acceptance)
	}
	logPath := legacyappmodel.IACJobPrefix + "/logs/" + acceptance.Data.JobID
	var foreign struct{ Code string }
	identityRequest(t, h, "GET", logPath+"?viewEnvironment=main", nil, admin, 200, &foreign)
	if foreign.Code != "201" {
		t.Fatal("foreign environment opened script job", foreign.Code)
	}
	expires := time.Now().Add(12 * time.Second)
	for {
		var response struct {
			Code string
			Data struct {
				Status  string
				Outputs map[string]string
			}
		}
		if err := scope.server.ReconcileLegacyAppDeploy(t.Context()); err != nil {
			t.Fatal(err)
		}
		identityRequest(t, h, "GET", logPath+q, nil, admin, 200, &response)
		if response.Code != "200" || (response.Data.Status != "running" && response.Data.Status != "success") || time.Now().After(expires) {
			t.Fatal(response)
		}
		if response.Data.Status == "success" {
			if response.Data.Outputs["release"] != "approved" {
				t.Fatal(response)
			}
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	for _, c := range []struct {
		db   *sql.DB
		want int
	}{{s.DB, 0}, {scope.db, 1}} {
		var n int
		if err = c.db.QueryRow("SELECT count(*) FROM liveops_basic_jobs WHERE job=$1", acceptance.Data.JobID).Scan(&n); err != nil || n != c.want {
			t.Fatal("native script queue environment isolation", n, err)
		}
	}
}
