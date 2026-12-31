package site_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

func runScopedPrecheck(t *testing.T, h *sampleproduct.ClusterHarness, versionID string) site.PrecheckRun {
	t.Helper()
	var run site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{
		"versionId": versionID, "projectId": "d05-proj",
	}, http.StatusCreated, &run)
	return run
}

func TestPrecheckTargetIdentityPostgres(t *testing.T) {
	h, pv, _ := scopedPrecheckPlan(t)
	ctx := t.Context()
	host := h.Agents[0].Name
	run := func() site.PrecheckRun { return runScopedPrecheck(t, h, pv.ID) }
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	checkStale := func(want bool, why string) {
		t.Helper()
		_, violations := h.Server.Sites.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, []string{"cfg-core"})
		if got := slices.ContainsFunc(violations, func(v httpx.GateViolation) bool { return v.Code == "precheck_stale" }); got != want {
			t.Errorf("%s: stale = %t, want %t", why, got, want)
		}
	}
	checkOnline := func(pre site.PrecheckRun) {
		t.Helper()
		if !pre.GateSatisfied || !slices.ContainsFunc(pre.Items, func(it site.PrecheckItem) bool {
			return it.TargetHost == host && it.Status == site.PrecheckPassed && it.Category == "node_online" &&
				strings.Contains(string(it.Details), h.Agents[0].NodeID)
		}) {
			t.Errorf("expected original online node for %q, failed = %d", host, pre.FailedCount)
		}
	}
	checkOnline(run())
	checkStale(false, "new result")
	// The check is scoped to cfg-core. Another service coming online does not change its targets.
	exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen)
 VALUES('unrelated-agent',$1,'ghost-offline-host','192.0.2.20','test',now())`, h.EnvID)
	checkStale(false, "unrelated service")
	// A node with the same name in another environment cannot satisfy or invalidate the check.
	exec("INSERT INTO env_environments(id,name) VALUES ('other-scope','other-scope')")
	exec("INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen) VALUES('same-name','other-scope',$1,'192.0.2.21','test',now())", host)
	checkStale(false, "same name in another environment")
	checkOnline(run())
	exec("UPDATE node_agents SET disabled_at=now() WHERE id=$1", h.Agents[0].NodeID)
	checkStale(true, "current node disabled")
	disabled := run()
	if disabled.GateSatisfied || !slices.ContainsFunc(disabled.Items, func(it site.PrecheckItem) bool {
		return it.TargetHost == host && it.Status == site.PrecheckFailed && it.Category == "node_online" && strings.Contains(it.Message, "停用")
	}) {
		t.Fatal("a node in another environment must not replace a disabled node")
	}
	exec("UPDATE node_agents SET disabled_at=NULL,last_seen=now() WHERE id=$1", h.Agents[0].NodeID)
	checkOnline(run())
}

func TestTargetHostsMergeOrder(t *testing.T) {
	b := site.ServiceBinding{Hosts: []string{"  one", "", "one", "two "}, GroupHosts: []string{" two ", "three", "one"}}
	hosts := b.TargetHosts()
	if !slices.Equal(hosts, []string{"one", "two", "three"}) {
		t.Fatalf("targets = %q", hosts)
	}
	hosts[0] = "changed"
	if b.Hosts[0] != "  one" || b.GroupHosts[0] != " two " {
		t.Fatal("target list aliases a binding")
	}
}

// The maintenance advisory is an observation, not a failure or a waiver.
// Keep it independent from the current heartbeat and from the gate digest.
func TestPrecheckMaintenanceWarningPostgres(t *testing.T) {
	h, pv, _ := scopedPrecheckPlan(t)
	ctx := t.Context()
	target := h.Agents[0]
	check := func() site.PrecheckRun { return runScopedPrecheck(t, h, pv.ID) }
	before := check()
	if !before.GateSatisfied {
		t.Fatalf("initial precheck has %d failed items", before.FailedCount)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen)
 VALUES('unrelated-agent',$1,'ghost-offline-host','192.0.2.20','test',now())`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	db := h.DB
	if _, err := db.ExecContext(ctx, `INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle)
 SELECT $1, CASE WHEN id=$2 THEN 'in-scope' ELSE 'out-of-scope' END,name,address,'maintenance'
 FROM node_agents WHERE id IN ($2,'unrelated-agent')`, h.EnvID, target.NodeID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE node_agents SET host_asset_id=CASE WHEN id=$1 THEN 'in-scope' ELSE 'out-of-scope' END
 WHERE id IN ($1,'unrelated-agent')`, target.NodeID); err != nil {
		t.Fatal(err)
	}
	allowed := func() {
		t.Helper()
		if ok, issues := h.Server.Sites.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, []string{"cfg-core"}); !ok || len(issues) != 0 {
			t.Fatalf("maintenance blocked deployment: %+v", issues)
		}
	}
	allowed()
	during := check()
	warning := func(it site.PrecheckItem) bool {
		return it.Category == "node_maintenance" && it.TargetHost == target.Name && it.ServiceName == "cfg-core" &&
			it.Status == site.PrecheckWarning && strings.Contains(it.Message, "维护") && strings.Contains(string(it.Details), target.NodeID)
	}
	if !during.GateSatisfied || during.WarningCount != before.WarningCount+1 || !slices.ContainsFunc(during.Items, warning) {
		t.Fatalf("expected exactly one maintenance warning, before %d after %d, failures %d", before.WarningCount, during.WarningCount, during.FailedCount)
	}
	if slices.ContainsFunc(during.Items, func(it site.PrecheckItem) bool { return it.TargetHost == "ghost-offline-host" }) {
		t.Fatal("unrelated maintenance leaked into project precheck")
	}
	allowed()
	var latest site.PrecheckRun
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/prechecks/latest?versionId="+pv.ID+"&projectId=d05-proj", nil, http.StatusOK, &latest)
	if latest.ID != during.ID || !slices.ContainsFunc(latest.Items, warning) {
		t.Fatal("stored precheck lost its maintenance warning")
	}
	h.StopAgent(target)
	if _, err := h.DB.ExecContext(ctx, "UPDATE node_agents SET last_seen=now()+interval '5 minutes' WHERE id=$1", target.NodeID); err != nil {
		t.Fatal(err)
	}
	future := check()
	if future.GateSatisfied || !hasFailedNode(future, target.Name) {
		t.Fatal("a future timestamp is not a heartbeat")
	}
	if _, err := h.DB.ExecContext(ctx, "UPDATE node_agents SET last_seen=now()-interval '1 hour' WHERE id=$1", target.NodeID); err != nil {
		t.Fatal(err)
	}
	offline := check()
	if offline.GateSatisfied || !hasFailedNode(offline, target.Name) || !slices.ContainsFunc(offline.Items, warning) {
		t.Fatal("maintenance must not mask an offline agent")
	}
	if _, err := db.ExecContext(ctx, `UPDATE cmdb_hosts SET lifecycle='active' WHERE id='in-scope'`); err != nil {
		t.Fatal(err)
	}
	after := check()
	if slices.ContainsFunc(after.Items, warning) || !hasFailedNode(after, target.Name) {
		t.Fatal("maintenance ended but the agent is still offline")
	}
}

func TestEffectivePlanningRevision(t *testing.T) {
	services := []version.ServiceSpec{{Name: "api", DeployMode: "dual", DefaultReplicas: 2, DefaultSpec: map[string]string{"memory": "1Gi"}}, {Name: "worker", DeployMode: "host"}}
	ref := func(b site.ServiceBinding) string {
		b.ServiceName = "api"
		return site.PlanningRevision(services, site.PlanBindings{Services: []site.ServiceBinding{b}}, []string{"api"})
	}
	original := ref(site.ServiceBinding{Hosts: []string{"a"}, GroupHosts: []string{"a", "b"}})
	equivalent := site.ServiceBinding{TargetKind: "host", Hosts: []string{"a", "b"}, Replicas: 2, Spec: map[string]string{"memory": "1Gi"}}
	if ref(equivalent) != original {
		t.Fatal("equivalent hosts and defaults changed the plan")
	}
	for _, b := range []site.ServiceBinding{
		{Hosts: []string{"a"}, GroupHosts: []string{"a", "c"}},
		{Hosts: []string{"b", "a"}},
		{Hosts: equivalent.Hosts, Spec: map[string]string{"memory": "2Gi"}},
		{TargetKind: "container"},
	} {
		if ref(b) == original {
			t.Fatalf("change did not invalidate targets: %+v", b)
		}
	}
	if ref(site.ServiceBinding{TargetKind: "container"}) != ref(site.ServiceBinding{TargetKind: "container", Hosts: []string{"a"}, Port: 8999}) {
		t.Fatal("inactive host inputs changed a container plan")
	}
}
