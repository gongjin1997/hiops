package platform

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacyobject"
	"liveops/internal/legacysystem"
	"liveops/internal/nodeoperation"
)

func TestStackConfigNativeTransportPostgres(t *testing.T) {
	const env, app, host, address, nodeID = "main", "main", "stack-file-fixture", "192.0.2.84", "stack-file-node"
	const token = "stack-file-local-fixture-credential"
	const command, groupName = "Deliver configuration", "stack-file-fixture-group"
	const workPath, filename = "/liveops/files/fixture", "nested/settings.yml"
	const firstText, secondText = "fixture: first-value\n", "fixture: second-value\n"
	const path = workPath + "/" + filename
	const user = "fixture"
	ctx := t.Context()
	key := strings.Repeat("71", 32)
	rules := legacyappmodel.IACFileRegistry{}
	s, h := projectionServer(t, Options{IACFileRules: rules, Delivery: legacydelivery.Options{CredentialKey: key}})
	admin := loginProjectionUser(t, h, "admin")
	account := grantProjectionUser(t, h, admin, env, "stack-file-operator", "operator")
	actor := loginProjectionUser(t, h, account.Username)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO nodes(id,project_id,name,environment,address,token_hash,last_seen) VALUES($1,$2,$3,'staging',$4,$5,clock_timestamp())",
		nodeID, env, host, address, releaseHash([]byte(token)))
	post := func(route string, body portalInput, cookie *http.Cookie, code string) portalInput {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, route, bytes.NewReader(encoded)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var reply portalInput
		if err := json.Unmarshal(w.Body.Bytes(), &reply); w.Code != 200 || err != nil || reply["code"] != code {
			t.Fatalf("request %s returned HTTP %d business %v: %v", route, w.Code, reply["code"], err)
		}
		return reply
	}
	sourceRoute := legacysystem.ConfigPrefix + "manAppConfig"
	source := post(sourceRoute, portalInput{"groupName": "fixture", "fileName": "settings.yml", "currFileText": firstText}, admin, "200")["data"].(map[string]any)
	configID := portalText(source, "confId")
	raw, err := json.Marshal([]legacyappmodel.IACFileRule{
		{Environment: env, App: app, Source: "stack-config", Reference: configID, Destination: path, User: user, Mode: "0640"},
	})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := legacyappmodel.ParseIACFileRegistry(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	for id, rule := range parsed {
		rules[id] = rule
	}
	model := post(legacyappmodel.Prefix+"/save", portalInput{
		"amName": "Stack file fixture", "amVersion": "1", "amType": "app", "share": "N",
		"steps": []portalInput{{"stepType": "startStep", "stepName": "Start"}},
	}, actor, "200")["data"]
	group := post(legacyappmodel.StackPrefix+"/addGroup",
		portalInput{"groupName": groupName, "appModelId": model, "appStackId": []any{}}, actor, "200")["data"].(map[string]any)["groupId"]
	directory := portalInput{"hostName": host, "hostIp": address, "port": 18884, "groupId": group, "processRule": "fixture",
		"runUser": user, "workPath": workPath, "logPath": workPath, "command": []portalInput{
			{"name": command, "type": "config", "script": configID + " " + filename},
		}}
	stack := post(legacyappmodel.StackPrefix+"/addStack", directory, actor, "200")["data"]
	op := portalInput{"stackId": stack, "exceType": command, "pluginType": "go"}
	start := func() string {
		t.Helper()
		id := portalText(post(legacyappmodel.StackStatusDeployPath, op, actor, "200"), "jobId")
		if id == "" {
			t.Fatal("original stack command returned no original job ID")
		}
		return id
	}
	var transport string
	log := func(id, want string) map[string]any {
		t.Helper()
		reply := post(legacyappmodel.StackPrefix+"/queryStackLog", portalInput{"stackId": stack, "stackLogId": id}, admin, "200")
		rows := reply["data"].([]any)
		if len(rows) != 1 {
			t.Fatal("identified stack log not present")
		}
		row := rows[0].(map[string]any)
		if row["status"] != want || row["executor"] != "go-stack-config" || strings.Contains(marshalEngineering(row), "fixture: ") {
			t.Fatalf("expected a sanitized original %s receipt, got %v", want, row["status"])
		}
		transport = portalText(row, "fileJobId")
		return row
	}
	agent := func(method, suffix, version, lease string, body any, want ...int) *httptest.ResponseRecorder {
		t.Helper()
		wire, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			req := httptest.NewRequest(method, nodeoperation.Prefix+suffix, bytes.NewReader(wire)).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-Node-ID", nodeID)
			req.Header.Set("X-Lease-Token", lease)
			req.Header.Set(nodeoperation.ModelFileHeader, version)
			req.Header.Set(nodeoperation.FileReceiptHeader, nodeoperation.FileReceiptVersion)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if slices.Contains(want, w.Code) {
				return w
			}
			// A concurrent environment write may defer this lease while the
			// database locks are acquired in the opposite order.
			if w.Code != http.StatusServiceUnavailable || time.Now().After(deadline) {
				t.Fatalf("node %s returned HTTP %d, expected %v", method, w.Code, want)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	claim := func(version string, present bool) *nodeoperation.Work {
		t.Helper()
		var reply struct{ Work *nodeoperation.Work }
		var r *httptest.ResponseRecorder
		deadline := time.Now().Add(10 * time.Second)
		for {
			r = agent(http.MethodPost, "claim", version, "", nil, 200)
			if json.Unmarshal(r.Body.Bytes(), &reply) != nil {
				t.Fatal("invalid file claim response")
			}
			if (reply.Work != nil) == present {
				break
			}
			if !present || time.Now().After(deadline) {
				t.Fatal("unexpected loan of a native file target")
			}
			time.Sleep(25 * time.Millisecond)
		}
		if work := reply.Work; work != nil && (work.Kind != "sendfile" || work.ModelFile == nil || work.Path != path || work.User != user ||
			work.Mode != 0640 || !work.OwnerPrimaryGroup || work.IACScript != nil || work.StackStatus != nil ||
			bytes.Contains(r.Body.Bytes(), []byte(configID)) || bytes.Contains(r.Body.Bytes(), []byte("fixture: "))) {
			t.Fatal("stack configuration work leaked another transport or source data")
		}
		return reply.Work
	}
	stackResult := func(work *nodeoperation.Work, mode string) nodeoperation.Result {
		return nodeoperation.Result{Success: true, Message: work.Path, SHA256: work.SHA256, FileUser: work.User, FileMode: mode, OwnerPrimaryGroup: true}
	}

	// A stack-config registration does not authorize direct IaC file creation.
	post(legacyappmodel.IACJobPrefix+"/create", portalInput{"type": "file", "agent": "go", "sourceType": "stack-config",
		"filePath": configID, "targetPath": path, "execUser": user, "hosts": []string{host}}, actor, "201")
	id := start()
	log(id, "running")
	var fingerprint, params, exposed, digest string
	var sealed []byte
	var size int64
	err = s.DB.QueryRowContext(ctx, `SELECT j.fingerprint,j.parameters,o.content,j.payload,j.digest,j.size_bytes
 FROM liveops_basic_jobs j JOIN ops_job_t o ON o.job_oid=j.job WHERE j.job=$1`, transport).
		Scan(&fingerprint, &params, &exposed, &sealed, &digest, &size)
	if err != nil || !strings.HasPrefix(fingerprint, stackConfigFileFingerprintPrefix) || bytes.Contains(sealed, []byte(firstText)) ||
		size != int64(len(firstText)) || digest != releaseHash([]byte(firstText)) ||
		strings.Contains(params, "fixture: ") || strings.Contains(exposed, "fixture: ") {
		t.Fatalf("stack configuration queue stored an invalid snapshot: %v", err)
	}
	var metadata struct{ ModelFile legacyappmodel.ModelFileOrder }
	if err := json.Unmarshal([]byte(params), &metadata); err != nil || metadata.ModelFile.StackConfig == nil {
		t.Fatal("missing typed sealed transport ownership")
	}
	malformed := metadata.ModelFile
	badOrigin := *malformed.StackConfig
	badOrigin.WorkPath = "//"
	malformed.StackConfig = &badOrigin
	if validModelFileOrder(malformed) {
		t.Fatal("the transport accepted a work path rejected by the stack command parser")
	}
	clear, err := legacyobject.OpenCredential(key, stackConfigSnapshotOwner(metadata.ModelFile, fingerprint), sealed)
	if err != nil || clear != firstText {
		t.Fatal("queue did not seal the actual original config bytes")
	}
	cross := metadata.ModelFile
	cross.ID += "-copied"
	if _, err := legacyobject.OpenCredential(key, stackConfigSnapshotOwner(cross, fingerprint), sealed); err == nil {
		t.Fatal("a copied configuration ciphertext authenticated for a different transport")
	}
	claim("", false)
	work := claim(nodeoperation.ModelFileVersion, true)
	// Advance the source to another revision before downloading.
	post(sourceRoute, portalInput{"confId": configID, "groupName": "fixture", "fileName": "settings.yml",
		"currVersion": "V0", "currFileText": secondText}, admin, "200")
	// Hold the same environment lock as a concurrent authorization edit.
	// No receipt may be accepted while that transaction is still open.
	func() {
		lock, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Rollback()
		if _, err = lock.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "liveops:release:project:"+env); err != nil {
			t.Fatal(err)
		}
		agent(http.MethodPost, work.ID+"/result", "", work.Lease, stackResult(work, "0640"), http.StatusServiceUnavailable)
	}()
	agent(http.MethodPost, work.ID+"/result", "", work.Lease, stackResult(work, "0640"), 422)
	exec("UPDATE liveops_basic_jobs SET payload=$2 WHERE job=$1", transport, []byte("fixture-invalid-seal"))
	agent(http.MethodGet, work.ID+"/file", "", work.Lease, nil, 409)
	agent(http.MethodPost, work.ID+"/result", "", work.Lease, stackResult(work, "0640"), 422)
	exec("UPDATE liveops_basic_jobs SET payload=$2 WHERE job=$1", transport, sealed)
	got := agent(http.MethodGet, work.ID+"/file", "", work.Lease, nil, 200)
	if got.Body.String() != firstText || got.Header().Get("Content-Length") != "21" {
		t.Fatalf("authorized download did not retain the admitted revision")
	}
	agent(http.MethodPost, work.ID+"/result", "", work.Lease, portalInput{"success": false, "message": "", "stackStatus": portalInput{"state": "running"}}, 400)
	agent(http.MethodPost, work.ID+"/result", "", work.Lease, stackResult(work, "0600"), 422)
	agent(http.MethodPost, work.ID+"/result", "", work.Lease, stackResult(work, "0640"), 200)
	// The result transaction has already published the original log before a reader polls it.
	var status string
	err = s.DB.QueryRowContext(ctx, "SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_stack_log_t' AND id=$1", id).Scan(&status)
	if err != nil || status != "success" {
		t.Fatalf("original log did not enter the same terminal transaction: %v %s", err, status)
	}
	if version := log(id, "success")["configurationVersion"]; version != float64(0) {
		t.Fatalf("published the wrong source revision: %v", version)
	}
	agent(http.MethodPost, work.ID+"/result", "", work.Lease, stackResult(work, "0640"), 200)
	claim(nodeoperation.ModelFileVersion, false)

	deniedID := start()
	log(deniedID, "running")
	leased := claim(nodeoperation.ModelFileVersion, true)
	identityRequest(t, h, http.MethodPut, testSystemEnvironments+"/main/members/"+account.ID, portalInput{"role": "viewer"}, admin, 200, nil)
	agent(http.MethodGet, leased.ID+"/file", "", leased.Lease, nil, 403)
	agent(http.MethodPost, leased.ID+"/result", "", leased.Lease, stackResult(leased, "0640"), 403)
	log(deniedID, "fail")
	var purged bool
	err = s.DB.QueryRowContext(ctx, `SELECT j.payload IS NULL AND t.status='canceled' FROM liveops_basic_jobs j
 JOIN liveops_basic_targets t ON t.job=j.job WHERE j.job=$1 AND t.id=$2`, transport, leased.ID).Scan(&purged)
	if err != nil || !purged {
		t.Fatalf("revocation did not close and clear the pending snapshot: %v", err)
	}
	log(id, "success")
	identityRequest(t, h, http.MethodPut, testSystemEnvironments+"/main/members/"+account.ID, portalInput{"role": "operator"}, admin, 200, nil)
	reboundID := start()
	log(reboundID, "running")
	rebound := claim(nodeoperation.ModelFileVersion, true)
	directory["stackId"] = stack
	directory["workPath"] = "/liveops/files/rebound"
	post(legacyappmodel.StackPrefix+"/addStack", directory, actor, "200")
	// The configuration cannot be issued after an edit of the member binding.
	got = agent(http.MethodGet, rebound.ID+"/file", "", rebound.Lease, nil, 403, 409)
	if strings.Contains(got.Body.String(), secondText) {
		t.Fatal("a rebound stack received source configuration bytes")
	}
	log(reboundID, "fail")
}
