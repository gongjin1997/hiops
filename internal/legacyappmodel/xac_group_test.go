package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestXACOriginalGraphEntriesResumePostgres(t *testing.T) {
	for _, entry := range []string{"group", "common"} {
		t.Run(entry, func(t *testing.T) {
			testXACOriginalGraphEntry(t, entry)
		})
	}
}

func testXACOriginalGraphEntry(t *testing.T, entry string) {
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema + CSBStackReceiptSchema + ELBCreateReceiptSchema); err != nil {
		t.Fatal(err)
	}
	const project, privateOutput = "fixture-env", "fixed-fixture-output"
	const firstStack, tailStack = "xac-graph-first", "xac-graph-tail"
	const firstID, tailID = "graph-receipt-first", "graph-receipt-tail"
	const producer = "locals { fixture = \"isolated\" }"
	const consumer = "locals { observed = \"$${var.label}\" }"
	spec := fixtureXACSpec()
	produced := xacTemplateParam{Key: "value", Value: "local.fixture"}
	input := xacTemplateParam{Key: "label", Value: privateOutput}
	rendered, err := renderXACTemplate(consumer, []xacTemplateParam{input}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(rendered)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), privateOutput) || strings.Contains(string(raw), "seed-for-admission") {
		t.Fatal("registered successor template does not contain the expected provider value")
	}
	digest := func(value string) string {
		sum := sha256.Sum256([]byte(value))
		return hex.EncodeToString(sum[:])
	}
	var mu sync.Mutex
	phase := map[string]int{firstID: 1, tailID: 1}
	var submitted, queried []string
	attempts := map[string]string{}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		verifyXACFixtureHeaders(t, r)
		var attrs document
		switch r.Header.Get("appKey") {
		case "fixture-validate":
			attrs = document{"is_legal": true}
		case "fixture-create":
			var body document
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				http.Error(w, "fixture body", 422)
				return
			}
			envelope := objectField(body, "data")
			parameters := objectField(envelope, "attributes")
			stack := parameters.string("stack_name")
			attempt := r.Header.Get(xacRequestIDHeader)
			if !validXACAttempt(attempt) || attempts[stack] != "" {
				t.Errorf("duplicate or invalid submission for %q", stack)
			}
			attempts[stack] = attempt
			submitted = append(submitted, stack)
			id := firstID
			switch stack {
			case firstStack:
			case tailStack:
				id = tailID
				if parameters.string("template_body") != rendered {
					t.Error("successor did not consume the previous provider result")
				}
			default:
				t.Errorf("unexpected target %q", stack)
			}
			attrs = document{"job_id": id}
		case "fixture-query":
			id := r.Header.Get("jobId")
			status, known := phase[id]
			if !known || r.Header.Get(xacRequestIDHeader) != "" {
				t.Errorf("unexpected query ID %q", id)
			}
			queried = append(queried, id)
			msg := `{"@message":"fixture current state"}`
			if id == firstID && status == 3 {
				msg = `{"type":"outputs","outputs":{"value":{"value":"fixed-fixture-output"}}}`
			}
			attrs = document{"job_id": id, "status": status, "msg": msg}
		default:
			t.Errorf("unexpected XAC operation")
			http.Error(w, "fixture operation", 422)
			return
		}
		_ = json.NewEncoder(w).Encode(document{"data": document{"attributes": attrs}})
	}))
	t.Cleanup(upstream.Close)
	config := fixtureXACConfig(upstream.URL + "/runtime")
	config.Targets = []XACTarget{
		{StackName: firstStack, TemplateSHA256: digest(producer), Outputs: []CSBStackParameter{{Key: produced.Key, Value: produced.Value}}},
		{StackName: tailStack, TemplateSHA256: digest(consumer), Inputs: []string{"label"}, RenderedSHA256: []string{digest(string(raw))}},
	}
	reg, err := NewXACProvider(project, config, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	provider := (*Provider)(nil).WithXACProvider(reg)
	action := GroupPrefix + "/deploy"
	if entry == "common" {
		action = DeployPrefix + "/deployApp"
	}
	permit := func(_ context.Context, _ *sql.Tx, actor, origin string, _ bool) (bool, error) {
		return actor == xacFlowActor && origin == action, nil
	}
	key := strings.Repeat("f2", 32)
	newService := func() service {
		return service{db: db, provider: provider, credentialKey: key, authorizeCSBStack: permit, parameterEnvironment: project, parameterApp: spec.App}
	}
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider,
		StorageSources{CredentialKey: key, AuthorizeCSBStack: permit, ParameterEnvironment: project, ParameterApp: spec.App})
	request := appDeployFixture(t, mux)
	wire := func(d document) string {
		bytes, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		return string(bytes)
	}
	post := func(path string, in document) document {
		return request(http.MethodPost, path, spec.App, wire(in), "200")
	}
	steps := []document{
		{"stepType": "xacDeploy", "stepName": "producer", "stackName": firstStack, "appid": spec.App, "env": spec.Environment,
			"templateBody": producer, "outPuts": []document{{"key": produced.Key, "value": produced.Value}}},
		{"stepType": "xacDeploy", "stepName": "consumer", "stackName": tailStack, "appid": spec.App, "env": spec.Environment,
			"templateBody": consumer, "inputs": []document{{"key": "label", "value": "${value}"}}},
	}
	model := document{"amName": "XAC graph fixture", "amVersion": "1", "amType": "app", "share": "N"}
	if entry == "common" {
		model["steps"] = []document{{"stepType": "common", "stepName": "nested", "yamlString": wire(document{"steps": steps})},
			{"stepType": "startStep", "stepName": "parent-tail"}}
	} else {
		model["steps"] = steps
	}
	modelID := post(Prefix+"/save", model).string("data")
	var job, root string
	if entry == "group" {
		post(GroupPrefix+"/save", document{"groupName": "XAC graph group", "groupVersion": "1", "serviceName": "fixture",
			"microService": "application", "amMembers": []document{{"amId": modelID, "aliaName": "member"}}})
		group := post(GroupPrefix+"/query", document{"groupName": "XAC graph group"}).objects("data")[0]
		run := objectField(post(action, document{"groupId": group.string("id"), "jobName": "XAC graph run", "timeout": 120}), "data")
		root = run.objects("groupMembers")[0].string("jobId")
		job = root
	} else {
		root = post(action, document{"amId": modelID, "jobName": "XAC graph run", "regions": "global", "timeOut": 120,
			"inputParams": []document{{"key": "value", "value": "seed-for-admission"}, {"key": "var.label", "value": "seed-for-admission"}}}).string("jobId")
		var taskList []byte
		if err := db.QueryRow(`SELECT payload->'taskList' FROM liveops_deployment_doc WHERE id=$1 AND family=$2`, root, modelJobFamily).Scan(&taskList); err != nil {
			t.Fatal(err)
		}
		var tasks []document
		if err := json.Unmarshal(taskList, &tasks); err != nil {
			t.Fatal(err)
		}
		for _, task := range tasks {
			if task.string("taskType") == "common" {
				job = task.string("taskId")
			}
		}
		if job == "" {
			t.Fatal("original job has no nested task")
		}
	}
	f := &xacFlowFixture{runtimeStepFixture: &runtimeStepFixture{t: t, s: newService(), call: request}, spec: spec}
	f.allowed.Store(true)
	firstTask, nextTask := f.task(job, "producer"), f.task(job, "consumer")
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(submitted)
	}
	f.tickUntil(func() bool { return count() == 1 })
	work := f.work(job)
	attempt := work.pendingAttempt.String
	if work.action != action || work.pendingTask.String != firstTask || !validXACAttempt(attempt) {
		t.Fatalf("original origin or pending attempt changed: %q %q %q", work.action, work.pendingTask.String, attempt)
	}
	f.setStatus(root, "stop", "200")
	f.s = newService()
	mu.Lock()
	phase[firstID] = 3
	mu.Unlock()
	f.tickUntil(func() bool { return f.work(job).stackSteps[firstTask].Result == "success" })
	paused := f.work(job)
	if count() != 1 || f.state(nextTask) == "success" || paused.inputs["value"].string("value") == privateOutput {
		t.Fatal("paused graph advanced or published output before resume")
	}
	f.setStatus(root, "running", "200")
	f.s = newService()
	f.tickUntil(func() bool { return count() == 2 })
	mu.Lock()
	phase[tailID] = 3
	mu.Unlock()
	f.tickUntil(func() bool { return f.state(root) == "success" })
	if f.state(firstTask) != "success" || f.state(nextTask) != "success" {
		t.Fatal("source and successor tasks did not both finish")
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(submitted, []string{firstStack, tailStack}) || !slices.Contains(queried, firstID) ||
		!slices.Contains(queried, tailID) || attempts[firstStack] != attempt {
		t.Fatalf("original accepted receipt or submission ordering changed: %v %v", submitted, queried)
	}
	if attempts[firstStack] == attempts[tailStack] {
		t.Fatal("separate steps used the same attempt")
	}
}
