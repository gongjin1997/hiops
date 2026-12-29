package observe_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"testing"

	"hiops/internal/observe"
	"hiops/internal/testkit/sampleproduct"
)

func doReq(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any) (*http.Response, []byte) {
	t.Helper()
	resp := h.DoRaw(method, path, body, nil)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return resp, raw
}

func TestObserveBusinessMetricsOverviewAndAuditP512Postgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID

	// Seed real execution runs across pending, running, unconfirmed, manual_intervention states.
	for _, row := range []struct {
		id, status string
		ageSec     int
	}{
		{"run-pend-1", "pending", 45},
		{"run-run-1", "running", 12},
		{"run-unconf-1", "unconfirmed", 120},
		{"run-manual-1", "manual_intervention", 300},
	} {
		if _, err := h.DB.Exec(`INSERT INTO exec_runs(id, environment_id, kind, name, status, actor, created_at, updated_at)
VALUES($1,$2,'delivery_plan',$3,$4,'initial-admin',now()-($5 * interval '1 second'),now())`,
			row.id, envID, "metric-"+row.id, row.status, row.ageSec); err != nil {
			t.Fatalf("seed exec_run %s: %v", row.id, err)
		}
	}

	// Seed 1 failed latest precheck run (and 1 older failed run for same version that should be deduplicated by DISTINCT ON).
	if _, err := h.DB.Exec(`INSERT INTO delivery_precheck_runs(id, environment_id, product, version_id, status, gate_satisfied, failed_count, created_at)
VALUES('pc-old',$1,'sample-erp','ver-1','failed',false,2,now()-interval '2 hours'),
      ('pc-new',$1,'sample-erp','ver-1','failed',false,1,now()-interval '5 minutes')`, envID); err != nil {
		t.Fatalf("seed delivery_precheck_runs: %v", err)
	}

	// Seed live inventory across host + container services & versions.
	if _, err := h.DB.Exec(`INSERT INTO delivery_live_inventory(environment_id, service_name, target_key, target_kind, product, version, running_replicas)
VALUES($1,'order-api','node-1','host','sample-erp','1.0.0',1),
      ($1,'order-api','node-2','host','sample-erp','1.1.0',1),
      ($1,'gateway-k8s','container:gateway-k8s','container','sample-erp','1.1.0',4)`, envID); err != nil {
		t.Fatalf("seed delivery_live_inventory: %v", err)
	}

	// Seed one Track-2 delivery project for overview recentDeliveries.
	if _, err := h.DB.Exec(`INSERT INTO delivery_v2_projects(id, environment_id, name, product, scenario, target_version, status, created_by)
VALUES('proj-ov-1',$1,'首页交付记录','sample-erp','deploy','1.1.0','running','initial-admin')`, envID); err != nil {
		t.Fatalf("seed delivery_v2_projects: %v", err)
	}

	// 1. Environment business metrics endpoint.
	resp, raw := doReq(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/metrics/business", envID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("env business metrics failed (%d): %s", resp.StatusCode, raw)
	}
	var envRep observe.BusinessMetricsReport
	if err := json.Unmarshal(raw, &envRep); err != nil {
		t.Fatalf("decode env business metrics: %v", err)
	}
	if envRep.PendingExecutions != 1 || envRep.RunningExecutions != 1 ||
		envRep.UnconfirmedCount != 1 || envRep.ManualInterventionCount != 1 ||
		envRep.FailedPrecheckCount != 1 {
		t.Fatalf("unexpected business metrics counters: %+v", envRep)
	}
	if envRep.MaxPendingWaitSeconds < 30 {
		t.Fatalf("expected maxPendingWaitSeconds >= 30s, got %f", envRep.MaxPendingWaitSeconds)
	}
	if len(envRep.VersionDistribution) != 3 {
		t.Fatalf("expected 3 versionDistribution buckets (order-api 1.0.0, order-api 1.1.0, gateway-k8s 1.1.0), got %+v", envRep.VersionDistribution)
	}
	foundK8s := false
	for _, vd := range envRep.VersionDistribution {
		if vd.ServiceName == "gateway-k8s" && vd.Version == "1.1.0" && vd.TotalReplicas == 4 {
			foundK8s = true
		}
	}
	if !foundK8s {
		t.Fatalf("expected gateway-k8s 1.1.0 with 4 totalReplicas in versionDistribution: %+v", envRep.VersionDistribution)
	}

	// 2. Platform-wide business metrics endpoint.
	resp, raw = doReq(t, h, http.MethodGet, "/api/v1/system/metrics/business", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("platform business metrics failed (%d): %s", resp.StatusCode, raw)
	}
	var sysRep observe.BusinessMetricsReport
	if err := json.Unmarshal(raw, &sysRep); err != nil {
		t.Fatalf("decode platform business metrics: %v", err)
	}
	if sysRep.PendingExecutions < 1 || sysRep.UnconfirmedCount < 1 || sysRep.ManualInterventionCount < 1 || sysRep.FailedPrecheckCount < 1 {
		t.Fatalf("unexpected platform business metrics: %+v", sysRep)
	}
	if len(sysRep.EnvironmentQueueBreakdown) == 0 {
		t.Fatalf("expected environmentQueueBreakdown populated, got empty")
	}
	// P6-15：环境列表按环境标识取每行的运行情况，返回顺序固定，本环境的计数与环境接口一致。
	var mine *observe.EnvQueueBreakdown
	for i, b := range sysRep.EnvironmentQueueBreakdown {
		if i > 0 && sysRep.EnvironmentQueueBreakdown[i-1].EnvID >= b.EnvID {
			t.Fatalf("environmentQueueBreakdown not sorted by envId: %+v", sysRep.EnvironmentQueueBreakdown)
		}
		if b.EnvID == envID {
			mine = &sysRep.EnvironmentQueueBreakdown[i]
		}
	}
	if mine == nil || mine.PendingExecutions != 1 || mine.RunningExecutions != 1 || mine.UnconfirmedCount != 1 ||
		mine.ManualInterventionCount != 1 || mine.FailedPrecheckCount != 1 || mine.MaxPendingWaitSeconds < 30 {
		t.Fatalf("unexpected breakdown for %s: %+v", envID, mine)
	}

	// 3. Environment overview embeds business metrics + recentDeliveries.
	resp, raw = doReq(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/overview", envID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("overview failed (%d): %s", resp.StatusCode, raw)
	}
	var summary observe.EnvironmentOverview
	if err := json.Unmarshal(raw, &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Business.EnvID != envID || summary.Business.PendingExecutions != envRep.PendingExecutions || summary.Business.ManualInterventionCount != envRep.ManualInterventionCount ||
		!reflect.DeepEqual(summary.Business.FailedPrechecks, envRep.FailedPrechecks) || !reflect.DeepEqual(summary.Business.VersionDistribution, envRep.VersionDistribution) {
		t.Fatal("总览中的预检、等待处理和服务分布与业务指标不一致")
	}
	if len(summary.RecentDeliveries) != 1 || summary.RecentDeliveries[0].Name != "首页交付记录" || summary.RecentDeliveries[0].TargetVersion != "1.1.0" || summary.RecentDeliveries[0].UpdatedAt.IsZero() {
		t.Errorf("交付记录不完整: %+v", summary.RecentDeliveries)
	}
	// 首页“近 7 天失败作业”按天读 failed，每天都要带上这个字段（没有失败也写 0）。
	var ov struct {
		Days []map[string]any `json:"days"`
	}
	if err := json.Unmarshal(raw, &ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if len(ov.Days) == 0 {
		t.Fatalf("overview days empty: %s", raw)
	}
	for _, d := range ov.Days {
		if _, ok := d["failed"]; !ok {
			t.Fatalf("overview day missing failed: %v", d)
		}
	}

	// 4. Smoke-check sibling P5-12 endpoints (telemetry, check-metrics, incidents, env audit logs).
	for _, ep := range []string{
		fmt.Sprintf("/api/v1/environments/%s/telemetry", envID),
		fmt.Sprintf("/api/v1/environments/%s/check-metrics", envID),
		fmt.Sprintf("/api/v1/environments/%s/incidents", envID),
		fmt.Sprintf("/api/v1/environments/%s/audit-logs", envID),
	} {
		r, b := doReq(t, h, http.MethodGet, ep, nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s failed (%d): %s", ep, r.StatusCode, b)
		}
	}
}
