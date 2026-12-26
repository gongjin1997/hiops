package site_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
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
		_, violations := h.Server.SiteService().CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, []string{"cfg-core"})
		if got := slices.ContainsFunc(violations, func(v httpx.GateViolation) bool { return v.Code == "precheck_stale" }); got != want {
			t.Errorf("%s: stale = %t, want %t", why, got, want)
		}
	}
	checkPlanning := func(pre site.PrecheckRun, reason string) {
		t.Helper()
		if pre.GateSatisfied || !slices.ContainsFunc(pre.Items, func(it site.PrecheckItem) bool {
			return it.TargetHost == host && it.ServiceName == "cfg-core" && it.Category == "planning_hosts" &&
				it.Status == site.PrecheckFailed && strings.Contains(it.Message, reason)
		}) {
			t.Errorf("expected a blocking planning error for %s (%s), passed = %t", host, reason, pre.GateSatisfied)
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
	exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen)
 VALUES('unrelated-agent',$1,'ghost-offline-host','staging','192.0.2.20','test',now())`, h.EnvID)
	checkStale(false, "unrelated service")
	exec(`INSERT INTO env_targets(project_id,slug,name,protected) VALUES($1,'alt','其他目标',false) ON CONFLICT DO NOTHING`, h.EnvID)
	// The planner emits host names. Even if one of two active agents has the
	// right deployment target, the dispatcher cannot bind that name uniquely.
	exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen)
 VALUES('same-name',$1,$2,'alt','192.0.2.21','test',now())`, h.EnvID, host)
	checkStale(true, "ambiguous name")
	checkPlanning(run(), "多个")
	exec(`UPDATE node_agents SET disabled_at=now() WHERE id='same-name'`)
	checkStale(true, "disabled duplicate")
	checkOnline(run())
	// An edit that changes only the deployment target must also invalidate the check.
	exec(`UPDATE delivery_site_service_bindings SET target_environment='alt' WHERE env_id=$1 AND service_name='cfg-core'`, h.EnvID)
	checkStale(true, "deployment target changed")
	checkPlanning(run(), "alt")
	exec(`UPDATE delivery_site_service_bindings SET target_environment='staging' WHERE env_id=$1 AND service_name='cfg-core'`, h.EnvID)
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
