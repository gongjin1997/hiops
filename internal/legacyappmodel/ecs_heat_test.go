package legacyappmodel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	ecsHeatFixtureProject = "/v1/af1794c4665849a183fae7b09410294b"
	ecsHeatFixtureToken   = "synthetic-tenant-scoped-token"
	ecsHeatFixtureID      = "d7e9ad26-cc32-47ba-99ee-1d2086bf532f"
	ecsHeatFixtureFirst   = "e0b50c27-f395-4372-83bf-b9861f40a529"
	ecsHeatFixtureSecond  = "b3e216c3-49be-4a06-b68c-b1654b409f50"
)

func ecsHeatFixture(t *testing.T, handler http.HandlerFunc) ECSSiteConfig {
	t.Helper()
	cfg := ecsWireSiteConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || !strings.HasPrefix(r.URL.Path, ecsHeatFixtureProject+"/") ||
			r.Header.Get("X-Auth-Token") != ecsHeatFixtureToken ||
			r.Header.Get("Authorization") != "" || r.Header.Get("appKey") != "" {
			t.Error("request left the registered Heat project or used the wrong wire")
		}
		handler(w, r)
	})
	cfg.Heat = &ECSHeatConfig{
		Endpoint: strings.TrimSuffix(cfg.Endpoint, "/application") + ecsHeatFixtureProject,
		Token:    ecsHeatFixtureToken, CAPEM: cfg.CAPEM,
		NetworkID: "fixture-network", SubnetID: "fixture-heat-subnet",
	}
	cfg.Endpoint, cfg.Authorization, cfg.CAPEM, cfg.CreateKey, cfg.QueryKey = "", "", "", "", ""
	return cfg
}

func TestECSHeatRegistrationAndDiskDefaults(t *testing.T) {
	config := ecsHeatFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("registration sent a network request") })
	registered := ecsWireRegisteredSite(t, config)
	if registered.backend == nil || registered.scope() == "" {
		t.Fatal("Heat did not register as a distinct site backend")
	}
	if !registered.validRemoteID(ecsHeatFixtureID, "", ecsWireAttempt) ||
		registered.validRemoteID("csb-only-deployment-id", "", ecsWireAttempt) ||
		registered.validRemoteID(ecsHeatFixtureID, ecsHeatFixtureID, ecsWireAttempt) {
		t.Fatal("Heat accepted a conflicting receipt ID or rejected its native ID")
	}
	plan := ecsWirePlan(1)
	resolved, err := registered.prepare(plan)
	if err != nil || resolved.RootSize == nil || *resolved.RootSize != 40 {
		t.Fatal("Heat did not resolve the registered root size")
	}
	withoutDefault := config
	withoutDefault.DefaultRootSize = 0
	if _, err := ecsWireRegisteredSite(t, withoutDefault).prepare(plan); err == nil {
		t.Fatal("Heat admitted an image-backed root volume without a size")
	}
	for _, tc := range []struct {
		name  string
		alter func(*ECSSiteConfig)
	}{
		{"plain HTTP", func(c *ECSSiteConfig) { c.Heat.Endpoint = strings.Replace(c.Heat.Endpoint, "https:", "http:", 1) }},
		{"no project", func(c *ECSSiteConfig) { c.Heat.Endpoint = strings.TrimSuffix(c.Heat.Endpoint, ecsHeatFixtureProject) }},
		{"query", func(c *ECSSiteConfig) { c.Heat.Endpoint += "?redirect=elsewhere" }},
		{"no token", func(c *ECSSiteConfig) { c.Heat.Token = "" }},
		{"mixed backend", func(c *ECSSiteConfig) { c.QueryKey = "unused-csb-key" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updated := config
			heat := *updated.Heat
			updated.Heat = &heat
			tc.alter(&updated)
			if _, err := NewECSProvider("lab", ECSProviderConfig{LocalApp: ecsWireApp, Sites: []ECSSiteConfig{updated}}); err == nil {
				t.Fatal("invalid Heat registration was admitted")
			}
		})
	}
}

func TestECSHeatLostAcknowledgementRecoversThroughReads(t *testing.T) {
	type remoteStack struct {
		name string
		tags []string
	}
	var deployed atomic.Pointer[remoteStack]
	var writes, detailReads atomic.Int32
	plan := ecsWirePlan(2)
	extra := 100
	plan.DataType, plan.DataSize = "SATA", &extra
	config := ecsHeatFixture(t, func(w http.ResponseWriter, r *http.Request) {
		payload, _ := io.ReadAll(r.Body)
		switch r.Method {
		case http.MethodPost:
			writes.Add(1)
			var body document
			if json.Unmarshal(payload, &body) != nil {
				t.Error("Heat request was not a JSON object")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			template, _ := body["template"].(map[string]any)
			parameters, _ := body["parameters"].(map[string]any)
			definitions, _ := template["parameters"].(map[string]any)
			passwordSchema, _ := definitions["admin_password"].(map[string]any)
			templateRaw, _ := json.Marshal(template)
			if r.URL.Path != ecsHeatFixtureProject+"/stacks" || body.string("stack_name") == "" ||
				template["heat_template_version"] != "2021-04-16" || parameters["admin_password"] != plan.AdminPass ||
				passwordSchema["hidden"] != true || strings.Contains(string(templateRaw), plan.AdminPass) {
				t.Error("Heat request violated the stack or hidden parameter contract")
			}
			tags := strings.Split(body.string("tags"), ",")
			if len(tags) != 2 || !strings.HasPrefix(tags[0], "liveops-attempt-") || !strings.HasPrefix(tags[1], "liveops-plan-") {
				t.Error("Heat create did not supply both durable identity tags")
			}
			deployed.Store(&remoteStack{name: body.string("stack_name"), tags: tags})
			w.WriteHeader(http.StatusServiceUnavailable)
		case http.MethodGet:
			if len(payload) != 0 {
				t.Error("Heat read sent a body")
			}
			stack := deployed.Load()
			if r.URL.Path == ecsHeatFixtureProject+"/stacks" {
				var list []document
				if stack != nil && r.URL.Query().Get("name") == stack.name {
					list = []document{{"id": ecsHeatFixtureID, "stack_name": stack.name}}
				}
				if list == nil {
					list = []document{}
				}
				ecsWireJSON(w, document{"stacks": list})
				return
			}
			if stack == nil || r.URL.Path != ecsHeatFixtureProject+"/stacks/"+stack.name+"/"+ecsHeatFixtureID {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			detailReads.Add(1)
			ecsWireJSON(w, document{"stack": document{
				"id": ecsHeatFixtureID, "stack_name": stack.name, "tags": stack.tags, "stack_status": "CREATE_IN_PROGRESS",
			}})
		default:
			t.Error("unsupported Heat method")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	ctx := context.Background()
	site := ecsWireRegisteredSite(t, config)
	rejected, err := site.submit(ctx, plan, ecsWireActor, ecsWireAttempt, func(context.Context) (bool, error) { return false, nil })
	if err != nil || rejected.Outcome != CSBStackNotSent || writes.Load() != 0 {
		t.Fatal("denied local dispatch sent a write")
	}
	uncertain, err := site.submit(ctx, plan, ecsWireActor, ecsWireAttempt, func(context.Context) (bool, error) { return true, nil })
	if err != nil || uncertain.Outcome != CSBStackUnknown || uncertain.ID != "" {
		t.Fatal("lost acknowledgement acquired an unverified deployment ID")
	}
	restarted := ecsWireRegisteredSite(t, config)
	recovered, hosts, err := restarted.observe(ctx, plan, ecsWireActor, ecsWireAttempt, "")
	if err != nil || recovered.ID != ecsHeatFixtureID || recovered.Outcome != CSBStackAccepted || len(hosts) != 0 || detailReads.Load() == 0 {
		t.Fatal("Heat receipt could not be recovered independently of submission")
	}
	const newAttempt = "b23456789abcdef00123456789abcdef"
	wrong, _, err := restarted.observe(ctx, plan, ecsWireActor, newAttempt, "")
	if err != nil || wrong.Outcome != CSBStackUnknown || wrong.ID != "" || writes.Load() != 1 {
		t.Fatal("read-only recovery acquired a different attempt or replayed creation")
	}
}

func TestECSHeatConflictAndReceiptBoundaries(t *testing.T) {
	type snapshot struct {
		code   int
		status string
		output any
		badTag bool
	}
	var response atomic.Pointer[snapshot]
	var stackName, stackTags atomic.Value
	var posts atomic.Int32
	config := ecsHeatFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var body document
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid Heat create request")
			}
			stackName.Store(body.string("stack_name"))
			stackTags.Store(strings.Split(body.string("tags"), ","))
			if posts.Add(1) == 1 {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(document{"stack": document{"id": ecsHeatFixtureID}})
				return
			}
			w.WriteHeader(http.StatusConflict)
			return
		}
		view := response.Load()
		name, _ := stackName.Load().(string)
		tags, _ := stackTags.Load().([]string)
		if r.Method != http.MethodGet || r.URL.Path != ecsHeatFixtureProject+"/stacks/"+name+"/"+ecsHeatFixtureID || view == nil {
			t.Error("unexpected Heat detail request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if view.code != http.StatusOK {
			w.WriteHeader(view.code)
			return
		}
		if view.badTag {
			tags = []string{"liveops-attempt-not-this-attempt"}
		}
		ecsWireJSON(w, document{"stack": document{
			"id": ecsHeatFixtureID, "stack_name": name, "tags": tags, "stack_status": view.status, "outputs": view.output,
		}})
	})
	site := ecsWireRegisteredSite(t, config)
	plan, ctx := ecsWirePlan(2), context.Background()
	permit := func(context.Context) (bool, error) { return true, nil }
	accepted, err := site.submit(ctx, plan, ecsWireActor, ecsWireAttempt, permit)
	if err != nil || accepted.Outcome != CSBStackAccepted || accepted.ID != ecsHeatFixtureID {
		t.Fatal("201 did not establish a deployment ID")
	}
	conflict, err := site.submit(ctx, plan, ecsWireActor, ecsWireAttempt, permit)
	if err != nil || conflict.Outcome != CSBStackRejected || conflict.ID != "" {
		t.Fatal("same-name conflict was adopted as a successful acknowledgement")
	}

	output := func(entries ...document) []document {
		return []document{{"output_key": "hosts", "output_value": entries}}
	}
	row := func(id, name, ip string) document {
		return document{"id": id, "hostName": name, "ip": ip}
	}
	a := row(ecsHeatFixtureFirst, "host-000", "10.20.30.4")
	b := row(ecsHeatFixtureSecond, "host-001", "10.20.30.5")
	for _, tc := range []struct {
		name      string
		reply     snapshot
		outcome   CSBStackOutcome
		confirmed bool
		hosts     []ECSHost
	}{
		{"permission denied", snapshot{code: http.StatusForbidden}, CSBStackRejected, false, nil},
		{"gateway unavailable", snapshot{code: http.StatusServiceUnavailable}, CSBStackUnknown, false, nil},
		{"redirect denied", snapshot{code: http.StatusFound}, CSBStackUnknown, false, nil},
		{"foreign attempt", snapshot{code: 200, status: "CREATE_COMPLETE", output: output(a, b), badTag: true}, CSBStackUnknown, false, nil},
		{"running", snapshot{code: 200, status: "CREATE_IN_PROGRESS"}, CSBStackWaiting, false, nil},
		{"create failed", snapshot{code: 200, status: "CREATE_FAILED"}, CSBStackFailed, false, nil},
		{"rollback failed", snapshot{code: 200, status: "ROLLBACK_FAILED"}, CSBStackFailed, false, nil},
		{"rollback complete", snapshot{code: 200, status: "ROLLBACK_COMPLETE"}, CSBStackFailed, true, nil},
		{"cache missing host", snapshot{code: 200, status: "CREATE_COMPLETE", output: output(a)}, CSBStackWaiting, false, nil},
		{"duplicate id", snapshot{code: 200, status: "CREATE_COMPLETE", output: output(a, row(ecsHeatFixtureFirst, "host-001", "10.20.30.5"))}, CSBStackWaiting, false, nil},
		{"duplicate IP", snapshot{code: 200, status: "CREATE_COMPLETE", output: output(a, row(ecsHeatFixtureSecond, "host-001", "::ffff:10.20.30.4"))}, CSBStackWaiting, false, nil},
		{"wrong name", snapshot{code: 200, status: "CREATE_COMPLETE", output: output(a, row(ecsHeatFixtureSecond, "foreign-host", "10.20.30.5"))}, CSBStackWaiting, false, nil},
		{"complete ordered hosts", snapshot{code: 200, status: "CREATE_COMPLETE", output: output(b, a)}, CSBStackSucceeded, false,
			[]ECSHost{{ID: ecsHeatFixtureFirst, Name: "host-000", IP: "10.20.30.4"}, {ID: ecsHeatFixtureSecond, Name: "host-001", IP: "10.20.30.5"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response.Store(&tc.reply)
			receipt, hosts, err := site.observe(ctx, plan, ecsWireActor, ecsWireAttempt, accepted.ID)
			if err != nil || receipt.Outcome != tc.outcome || !reflect.DeepEqual(hosts, tc.hosts) {
				t.Fatalf("expected outcome %q, got %q", tc.outcome, receipt.Outcome)
			}
			confirmed, err := site.confirm(ctx, plan, ecsWireActor, ecsWireAttempt, accepted.ID)
			if err != nil || confirmed != tc.confirmed {
				t.Fatal("independent retry confirmation disagreed with Heat state")
			}
		})
	}
}
