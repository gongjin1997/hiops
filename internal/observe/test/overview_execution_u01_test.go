package observe_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

type u01OverviewDay struct {
	Day    string `json:"day"`
	Total  int64  `json:"total"`
	Done   int64  `json:"done"`
	Failed int64  `json:"failed"`
}

type u01OverviewResp struct {
	Total            int64            `json:"total"`
	Active           int64            `json:"active"`
	Online           int64            `json:"online"`
	Nodes            int64            `json:"nodes"`
	Configs          int64            `json:"configs"`
	Artifacts        int64            `json:"artifacts"`
	Days             []u01OverviewDay `json:"days"`
	Timezone         string           `json:"timezone"`
	Business         json.RawMessage  `json:"business"`
	RecentDeliveries json.RawMessage  `json:"recentDeliveries"`
}

func u01CreateEnv(t *testing.T, h *sampleproduct.ClusterHarness, name string) (string, *sql.DB) {
	t.Helper()
	var envResp struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      name,
		"class":     "staging",
		"stageRoot": filepath.Join(t.TempDir(), name+"-stage"),
	}, http.StatusCreated, &envResp)
	if envResp.ID == "" {
		t.Fatalf("create environment %s returned empty id", name)
	}
	envDB, err := h.Server.OpenEnvironmentDB(context.Background(), envResp.ID)
	if err != nil {
		t.Fatalf("OpenEnvironmentDB(%s): %v", envResp.ID, err)
	}
	return envResp.ID, envDB
}

func u01GetOverview(t *testing.T, h *sampleproduct.ClusterHarness, envID, query string) (u01OverviewResp, map[string]any) {
	t.Helper()
	path := fmt.Sprintf("/api/v1/environments/%s/overview", envID)
	if query != "" {
		path += "?" + query
	}
	resp := h.DoRaw(http.MethodGet, path, nil, nil)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read GET %s: %v", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: got HTTP %d, want 200: %s", path, resp.StatusCode, string(raw))
	}
	var out u01OverviewResp
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode overview struct (%s): %v (body=%s)", path, err, string(raw))
	}
	var rawMap map[string]any
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		t.Fatalf("decode overview map (%s): %v", path, err)
	}
	return out, rawMap
}

func u01DBTodayDate(t *testing.T, db *sql.DB, zone string) time.Time {
	t.Helper()
	var dayStr string
	if err := db.QueryRow(`SELECT to_char((CURRENT_TIMESTAMP AT TIME ZONE $1)::date, 'YYYY-MM-DD')`, zone).Scan(&dayStr); err != nil {
		t.Fatalf("query DB today date for %s: %v", zone, err)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatalf("load location %s: %v", zone, err)
	}
	day, err := time.ParseInLocation("2006-01-02", dayStr, loc)
	if err != nil {
		t.Fatalf("parse DB date %q in %s: %v", dayStr, zone, err)
	}
	return day
}

func u01DayIndex(days []u01OverviewDay) map[string]u01OverviewDay {
	m := make(map[string]u01OverviewDay, len(days))
	for _, d := range days {
		m[d.Day] = d
	}
	return m
}

func u01SumDays(days []u01OverviewDay) (total, done, failed int64) {
	for _, d := range days {
		total += d.Total
		done += d.Done
		failed += d.Failed
	}
	return total, done, failed
}

func u01AssertDay(t *testing.T, label string, byDay map[string]u01OverviewDay, day string, wantTotal, wantDone, wantFailed int64) {
	t.Helper()
	got, ok := byDay[day]
	if !ok {
		t.Errorf("%s: missing day bucket %s in overview days", label, day)
		return
	}
	if got.Total != wantTotal || got.Done != wantDone || got.Failed != wantFailed {
		t.Errorf("%s: day %s got total=%d done=%d failed=%d, want total=%d done=%d failed=%d",
			label, day, got.Total, got.Done, got.Failed, wantTotal, wantDone, wantFailed)
	}
}

func u01SeedRelease(t *testing.T, db *sql.DB, envID, id, status, execRunID string, createdAt time.Time) {
	t.Helper()
	sum := sha256.Sum256([]byte("u01-rel-" + id))
	digest := hex.EncodeToString(sum[:])
	if _, err := db.Exec(`INSERT INTO release_records(
 id, project_id, name, application, environment,
 artifact_id, artifact_name, artifact_version, artifact_filename, artifact_sha256, artifact_size,
 config_version_id, config_content, config_sha256,
 status, operation, requested_by, request_hash, execution_run_id, created_at, updated_at
) VALUES($1,$2,$3,'u01-app','staging',
 'art-'||$1,'u01-app','1.0.0','u01.bin',$4,128,
 'cfg-'||$1,'K=V',$4,
 $5,'deploy','initial-admin','hash-'||$1,$6,$7,$7)`,
		id, envID, "发布-"+id, digest, status, execRunID, createdAt.UTC()); err != nil {
		t.Fatalf("seed release_records %s: %v", id, err)
	}
}

func u01SeedExecRun(t *testing.T, db *sql.DB, envID, id, kind, sourceRef, status string, createdAt time.Time) {
	t.Helper()
	ts := createdAt.UTC()
	var finishedAt any
	if execution.IsTerminalStatus(status) {
		finishedAt = ts
	}
	if _, err := db.Exec(`INSERT INTO exec_runs(
 id, env_id, kind, name, service_name, source_ref, actor, status,
 created_at, started_at, finished_at, updated_at
) VALUES($1,$2,$3,$4,'u01-svc',$5,'initial-admin',$6,$7,$7,$8,$7)`,
		id, envID, kind, "执行-"+id, sourceRef, status, ts, finishedAt); err != nil {
		t.Fatalf("seed exec_runs %s (%s/%s): %v", id, kind, status, err)
	}
}

func u01SeedDeliveryProject(t *testing.T, db *sql.DB, envID, projID, status, execRunID string, createdAt time.Time) {
	t.Helper()
	ts := createdAt.UTC()
	if _, err := db.Exec(`INSERT INTO delivery_v2_projects(
 id, env_id, name, product, scenario, target_version, status, execution_run_id, created_by, created_at, updated_at
) VALUES($1,$2,$3,'sample-erp','deploy','1.1.0',$4,$5,'initial-admin',$6,$6)`,
		projID, envID, "交付工程-"+projID, status, execRunID, ts); err != nil {
		t.Fatalf("seed delivery_v2_projects %s: %v", projID, err)
	}
}

func u01SeedKernelOpsSubJob(t *testing.T, envDB *sql.DB, envID, jobID, runID, status string, at time.Time) {
	t.Helper()
	ts := at.UTC()
	if _, err := envDB.Exec(`INSERT INTO ops_jobs(
 job_oid, job_name, appid, job_group, status, content, timeout, apply_type, four_name,
 created_by, last_updated_by, created_date, last_updated_date, start_time
) VALUES($1,$2,$3,'runscript',$4,'{}',60,1,$5,'execution-kernel','execution-kernel',$6,$6,$6)`,
		jobID, "kernel:"+jobID, envID, status, runID, ts); err != nil {
		t.Fatalf("seed kernel ops_jobs %s: %v", jobID, err)
	}
}

// TestOverviewExecutionTrendAndDailyFailuresU01Postgres verifies P5-26 C/U01 against real PostgreSQL 16:
// GET /api/v1/environments/{env}/overview must aggregate daily trend (total/done) and daily failures (failed)
// across releases, deploy stacks, delivery projects, and ops jobs — not release_records alone — while
// preserving existing response fields, time window / timezone boundaries, cross-environment isolation,
// and strict deduplication of linked execution records.
func TestOverviewExecutionTrendAndDailyFailuresU01Postgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)

	// 1. Core canonical 4 execution types (succeeded + failed), existing response contract,
	//    and 7d / 14d window boundaries in Asia/Shanghai.
	t.Run("AllFourExecutionTypesAndExistingContract", func(t *testing.T) {
		envID, _ := u01CreateEnv(t, h, "u01-core")
		const zone = "Asia/Shanghai"
		today := u01DBTodayDate(t, h.DB, zone)

		// Today at 00:00:00 in Asia/Shanghai is guaranteed <= CURRENT_TIMESTAMP and within today's bucket.
		tsToday := today
		tsD3 := today.AddDate(0, 0, -3).Add(12 * time.Hour)
		tsD9 := today.AddDate(0, 0, -9).Add(12 * time.Hour)
		tsD15 := today.AddDate(0, 0, -15).Add(12 * time.Hour)

		// Today: 1 succeeded + 1 failed for each of the 4 execution types (total=8, done=4, failed=4).
		u01SeedRelease(t, h.DB, envID, "u01-rel-ok-0", "succeeded", "", tsToday)
		u01SeedRelease(t, h.DB, envID, "u01-rel-fail-0", "failed", "", tsToday)

		u01SeedExecRun(t, h.DB, envID, "u01-stack-ok-0", execution.KindTemplate, "tpl-u01", execution.StatusSucceeded, tsToday)
		u01SeedExecRun(t, h.DB, envID, "u01-stack-fail-0", execution.KindTemplate, "tpl-u01", execution.StatusFailed, tsToday)

		u01SeedDeliveryProject(t, h.DB, envID, "u01-proj-ok-0", "accepted", "u01-deliv-ok-0", tsToday)
		u01SeedExecRun(t, h.DB, envID, "u01-deliv-ok-0", execution.KindDeliveryPlan, "u01-proj-ok-0", execution.StatusSucceeded, tsToday)
		u01SeedDeliveryProject(t, h.DB, envID, "u01-proj-fail-0", "failed", "u01-deliv-fail-0", tsToday)
		u01SeedExecRun(t, h.DB, envID, "u01-deliv-fail-0", execution.KindDeliveryPlan, "u01-proj-fail-0", execution.StatusFailed, tsToday)

		u01SeedExecRun(t, h.DB, envID, "u01-ops-ok-0", execution.KindOpsJob, "", execution.StatusSucceeded, tsToday)
		u01SeedExecRun(t, h.DB, envID, "u01-ops-fail-0", execution.KindOpsJob, "", execution.StatusFailed, tsToday)

		// Day -3 (within 7d & 14d, ZERO releases): stack failed + delivery succeeded + ops failed (total=3, done=1, failed=2).
		u01SeedExecRun(t, h.DB, envID, "u01-stack-fail-3", execution.KindTemplate, "tpl-u01", execution.StatusFailed, tsD3)
		u01SeedDeliveryProject(t, h.DB, envID, "u01-proj-ok-3", "accepted", "u01-deliv-ok-3", tsD3)
		u01SeedExecRun(t, h.DB, envID, "u01-deliv-ok-3", execution.KindDeliveryPlan, "u01-proj-ok-3", execution.StatusSucceeded, tsD3)
		u01SeedExecRun(t, h.DB, envID, "u01-ops-fail-3", execution.KindOpsJob, "", execution.StatusFailed, tsD3)

		// Day -9 (outside 7d, inside 14d previous-week window): release succeeded + ops failed (total=2, done=1, failed=1).
		u01SeedRelease(t, h.DB, envID, "u01-rel-ok-9", "succeeded", "", tsD9)
		u01SeedExecRun(t, h.DB, envID, "u01-ops-fail-9", execution.KindOpsJob, "", execution.StatusFailed, tsD9)

		// Day -15 (outside even 14d window): must be excluded from both 7d and 14d trends.
		u01SeedRelease(t, h.DB, envID, "u01-rel-fail-15", "failed", "", tsD15)
		u01SeedDeliveryProject(t, h.DB, envID, "u01-proj-fail-15", "failed", "u01-deliv-fail-15", tsD15)
		u01SeedExecRun(t, h.DB, envID, "u01-deliv-fail-15", execution.KindDeliveryPlan, "u01-proj-fail-15", execution.StatusFailed, tsD15)

		// Verify default contract (D30: unconfigured site.timezone falls back to Asia/Shanghai) and parameter validation.
		defOv, defMap := u01GetOverview(t, h, envID, "")
		if defOv.Timezone != "Asia/Shanghai" || len(defOv.Days) != 7 {
			t.Errorf("default /overview contract changed: timezone=%q len(days)=%d, want Asia/Shanghai and 7", defOv.Timezone, len(defOv.Days))
		}
		for _, key := range []string{"total", "active", "online", "nodes", "configs", "artifacts", "days", "timezone", "business", "recentDeliveries"} {
			if _, ok := defMap[key]; !ok {
				t.Errorf("default /overview missing existing top-level key %q", key)
			}
		}
		if rawDays, ok := defMap["days"].([]any); ok {
			for i, item := range rawDays {
				row, ok := item.(map[string]any)
				if !ok {
					t.Errorf("days[%d] is not an object: %T", i, item)
					continue
				}
				for _, k := range []string{"day", "total", "done", "failed"} {
					if _, exists := row[k]; !exists {
						t.Errorf("days[%d] missing required key %q: %+v", i, k, row)
					}
				}
			}
		}

		for _, badQuery := range []string{"days=3", "days=30", "timezone=Invalid/Zone"} {
			resp := h.DoRaw(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/overview?%s", envID, badQuery), nil, nil)
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("GET /overview?%s: got HTTP %d, want 400", badQuery, resp.StatusCode)
			}
		}

		// Verify 7-day trend in Asia/Shanghai.
		ov7, _ := u01GetOverview(t, h, envID, "days=7&timezone="+zone)
		if ov7.Timezone != zone || len(ov7.Days) != 7 {
			t.Fatalf("7d overview header mismatch: timezone=%q len(days)=%d", ov7.Timezone, len(ov7.Days))
		}
		if ov7.Days[len(ov7.Days)-1].Day != today.Format("2006-01-02") {
			t.Errorf("7d overview last day=%s, want %s", ov7.Days[len(ov7.Days)-1].Day, today.Format("2006-01-02"))
		}
		byDay7 := u01DayIndex(ov7.Days)
		u01AssertDay(t, "7d(all-4-types)", byDay7, today.Format("2006-01-02"), 8, 4, 4)
		u01AssertDay(t, "7d(non-release-day)", byDay7, tsD3.Format("2006-01-02"), 3, 1, 2)
		tot7, done7, fail7 := u01SumDays(ov7.Days)
		if tot7 != 11 || done7 != 5 || fail7 != 6 {
			t.Errorf("7d sum got total=%d done=%d failed=%d, want total=11 done=5 failed=6", tot7, done7, fail7)
		}

		// Verify 14-day trend in Asia/Shanghai (matching HomePage last-7d vs prev-7d failed comparison).
		ov14, _ := u01GetOverview(t, h, envID, "days=14&timezone="+zone)
		if ov14.Timezone != zone || len(ov14.Days) != 14 {
			t.Fatalf("14d overview header mismatch: timezone=%q len(days)=%d", ov14.Timezone, len(ov14.Days))
		}
		byDay14 := u01DayIndex(ov14.Days)
		u01AssertDay(t, "14d(all-4-types)", byDay14, today.Format("2006-01-02"), 8, 4, 4)
		u01AssertDay(t, "14d(non-release-day)", byDay14, tsD3.Format("2006-01-02"), 3, 1, 2)
		u01AssertDay(t, "14d(prev-week-day)", byDay14, tsD9.Format("2006-01-02"), 2, 1, 1)
		if _, leaked := byDay14[tsD15.Format("2006-01-02")]; leaked {
			t.Errorf("14d overview unexpectedly included out-of-window day %s", tsD15.Format("2006-01-02"))
		}
		tot14, done14, fail14 := u01SumDays(ov14.Days)
		if tot14 != 13 || done14 != 6 || fail14 != 7 {
			t.Errorf("14d sum got total=%d done=%d failed=%d, want total=13 done=6 failed=7", tot14, done14, fail14)
		}
		_, _, prev7Failed := u01SumDays(ov14.Days[:7])
		_, _, last7Failed := u01SumDays(ov14.Days[7:])
		if last7Failed != 6 || prev7Failed != 1 {
			t.Errorf("14d failed split got prev7=%d last7=%d, want prev7=1 last7=6", prev7Failed, last7Failed)
		}
	})

	// 2. Timezone rollover & exact inclusive/exclusive lower-bound checks on non-release executions.
	t.Run("TimezoneRolloverAndWindowBoundary", func(t *testing.T) {
		envID, _ := u01CreateEnv(t, h, "u01-tz")
		utcToday := u01DBTodayDate(t, h.DB, "UTC")

		// 20:00:00 UTC on (utcToday - 2d) == 04:00:00 Asia/Shanghai on (utcToday - 1d).
		utcD2 := utcToday.AddDate(0, 0, -2)
		utcD1 := utcToday.AddDate(0, 0, -1)
		tsRollover := time.Date(utcD2.Year(), utcD2.Month(), utcD2.Day(), 20, 0, 0, 0, time.UTC)

		u01SeedRelease(t, h.DB, envID, "u01-tz-rel", "succeeded", "", tsRollover)
		u01SeedExecRun(t, h.DB, envID, "u01-tz-stack", execution.KindTemplate, "tpl-tz", execution.StatusFailed, tsRollover)
		u01SeedDeliveryProject(t, h.DB, envID, "u01-tz-proj", "accepted", "u01-tz-deliv", tsRollover)
		u01SeedExecRun(t, h.DB, envID, "u01-tz-deliv", execution.KindDeliveryPlan, "u01-tz-proj", execution.StatusSucceeded, tsRollover)
		u01SeedExecRun(t, h.DB, envID, "u01-tz-ops", execution.KindOpsJob, "", execution.StatusFailed, tsRollover)

		// Exact 7-day UTC window lower bound: (utcToday - 6d) 00:00:00 UTC is inclusive; -1s is exclusive in 7d and inclusive in 14d.
		winStart7 := utcToday.AddDate(0, 0, -6)
		tsJustInside := winStart7
		tsJustOutside := winStart7.Add(-time.Second)
		u01SeedExecRun(t, h.DB, envID, "u01-win-in", execution.KindOpsJob, "", execution.StatusFailed, tsJustInside)
		u01SeedExecRun(t, h.DB, envID, "u01-win-out", execution.KindOpsJob, "", execution.StatusFailed, tsJustOutside)

		ovUTC7, _ := u01GetOverview(t, h, envID, "days=7&timezone=UTC")
		byUTC7 := u01DayIndex(ovUTC7.Days)
		u01AssertDay(t, "UTC-7d(rollover-d2)", byUTC7, utcD2.Format("2006-01-02"), 4, 2, 2)
		u01AssertDay(t, "UTC-7d(rollover-d1)", byUTC7, utcD1.Format("2006-01-02"), 0, 0, 0)
		u01AssertDay(t, "UTC-7d(window-start-inclusive)", byUTC7, winStart7.Format("2006-01-02"), 1, 0, 1)
		totU7, doneU7, failU7 := u01SumDays(ovUTC7.Days)
		if totU7 != 5 || doneU7 != 2 || failU7 != 3 {
			t.Errorf("UTC-7d sum got total=%d done=%d failed=%d, want total=5 done=2 failed=3 (window-start -1s must be excluded)", totU7, doneU7, failU7)
		}

		ovUTC14, _ := u01GetOverview(t, h, envID, "days=14&timezone=UTC")
		byUTC14 := u01DayIndex(ovUTC14.Days)
		u01AssertDay(t, "UTC-14d(window-start-minus-1s)", byUTC14, tsJustOutside.Format("2006-01-02"), 1, 0, 1)

		ovSH7, _ := u01GetOverview(t, h, envID, "days=7&timezone=Asia/Shanghai")
		bySH7 := u01DayIndex(ovSH7.Days)
		u01AssertDay(t, "Asia/Shanghai-7d(rollover-d2-empty)", bySH7, utcD2.Format("2006-01-02"), 0, 0, 0)
		u01AssertDay(t, "Asia/Shanghai-7d(rollover-d1-shifted)", bySH7, utcD1.Format("2006-01-02"), 4, 2, 2)
	})

	// 3. Cross-environment isolation across both control-plane tables and env-scoped schemas.
	t.Run("CrossEnvironmentIsolation", func(t *testing.T) {
		envAlpha, _ := u01CreateEnv(t, h, "u01-iso-alpha")
		envBeta, _ := u01CreateEnv(t, h, "u01-iso-beta")
		envGamma, envDBGamma := u01CreateEnv(t, h, "u01-iso-gamma")

		utcToday := u01DBTodayDate(t, h.DB, "UTC")
		ts := utcToday.AddDate(0, 0, -1).Add(12 * time.Hour)
		dayKey := ts.Format("2006-01-02")

		// envAlpha: 1 succeeded release + 1 failed deploy stack -> exact total=2, done=1, failed=1.
		u01SeedRelease(t, h.DB, envAlpha, "u01-alpha-rel-ok", "succeeded", "", ts)
		u01SeedExecRun(t, h.DB, envAlpha, "u01-alpha-stack-fail", execution.KindTemplate, "tpl-a", execution.StatusFailed, ts)

		// envBeta: all 4 types x (succeeded + failed) -> exact total=8, done=4, failed=4.
		u01SeedRelease(t, h.DB, envBeta, "u01-beta-rel-ok", "succeeded", "", ts)
		u01SeedRelease(t, h.DB, envBeta, "u01-beta-rel-fail", "failed", "", ts)
		u01SeedExecRun(t, h.DB, envBeta, "u01-beta-stack-ok", execution.KindTemplate, "tpl-b", execution.StatusSucceeded, ts)
		u01SeedExecRun(t, h.DB, envBeta, "u01-beta-stack-fail", execution.KindTemplate, "tpl-b", execution.StatusFailed, ts)
		u01SeedDeliveryProject(t, h.DB, envBeta, "u01-beta-proj-ok", "accepted", "u01-beta-deliv-ok", ts)
		u01SeedExecRun(t, h.DB, envBeta, "u01-beta-deliv-ok", execution.KindDeliveryPlan, "u01-beta-proj-ok", execution.StatusSucceeded, ts)
		u01SeedDeliveryProject(t, h.DB, envBeta, "u01-beta-proj-fail", "failed", "u01-beta-deliv-fail", ts)
		u01SeedExecRun(t, h.DB, envBeta, "u01-beta-deliv-fail", execution.KindDeliveryPlan, "u01-beta-proj-fail", execution.StatusFailed, ts)
		u01SeedExecRun(t, h.DB, envBeta, "u01-beta-ops-ok", execution.KindOpsJob, "", execution.StatusSucceeded, ts)
		u01SeedExecRun(t, h.DB, envBeta, "u01-beta-ops-fail", execution.KindOpsJob, "", execution.StatusFailed, ts)

		// envGamma: env-scoped standalone tables must never leak into envAlpha or envBeta.
		if _, err := envDBGamma.Exec(`INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES('u01-gamma-ops','他环境作业',$1,'runscript','fail','{}',60,0,'initial-admin','initial-admin',$2,$2,$2)`, envGamma, ts); err != nil {
			t.Fatalf("seed gamma ops_jobs: %v", err)
		}
		if _, err := envDBGamma.Exec(`INSERT INTO deploy_stacks(family,id,payload)
 VALUES('dp_appmodel_job_t','u01-gamma-stack',jsonb_build_object('jobId','u01-gamma-stack','jobName','他环境堆栈','appId',$1::text,'status','fail','createDate',$2::text))`,
			envGamma, ts.Format("2006-01-02 15:04:05")); err != nil {
			t.Fatalf("seed gamma deploy_stacks: %v", err)
		}

		ovAlpha, _ := u01GetOverview(t, h, envAlpha, "days=7&timezone=UTC")
		u01AssertDay(t, "envAlpha(isolated)", u01DayIndex(ovAlpha.Days), dayKey, 2, 1, 1)
		if tot, done, fail := u01SumDays(ovAlpha.Days); tot != 2 || done != 1 || fail != 1 {
			t.Errorf("envAlpha 7d sum got total=%d done=%d failed=%d, want 2/1/1", tot, done, fail)
		}

		ovBeta, _ := u01GetOverview(t, h, envBeta, "days=7&timezone=UTC")
		u01AssertDay(t, "envBeta(isolated)", u01DayIndex(ovBeta.Days), dayKey, 8, 4, 4)
		if tot, done, fail := u01SumDays(ovBeta.Days); tot != 8 || done != 4 || fail != 4 {
			t.Errorf("envBeta 7d sum got total=%d done=%d failed=%d, want 8/4/4", tot, done, fail)
		}
		ovGamma, _ := u01GetOverview(t, h, envGamma, "days=7&timezone=UTC")
		u01AssertDay(t, "envGamma(isolated)", u01DayIndex(ovGamma.Days), dayKey, 2, 0, 2)
	})

	// 4. Same execution linked across multiple tables / steps / targets / retry attempts must be counted exactly once.
	t.Run("NoDoubleCountSameExecution", func(t *testing.T) {
		envID, envDB := u01CreateEnv(t, h, "u01-dedup")
		utcToday := u01DBTodayDate(t, h.DB, "UTC")
		ts := utcToday.AddDate(0, 0, -1).Add(12 * time.Hour)
		dayKey := ts.Format("2006-01-02")

		// Execution #1: v1 deploy stack (succeeded) with 2 steps, 3 targets, 2 attempts (attempt 1 failed then retried to succeeded),
		// companion dp_stack_v1 row (as written by handleCreateStack), and execution-kernel ops_jobs sub-job.
		const stackRunID = "u01-dedup-stack-run"
		u01SeedExecRun(t, h.DB, envID, stackRunID, execution.KindTemplate, "tpl-dedup", execution.StatusSucceeded, ts)
		if _, err := h.DB.Exec(`INSERT INTO exec_steps(id,run_id,step_key,name,executor_type,position,status,started_at,finished_at,updated_at)
 VALUES('u01-st-1',$1,'s1','步骤1','script',0,'succeeded',$2,$2,$2),
       ('u01-st-2',$1,'s2','步骤2','script',1,'succeeded',$2,$2,$2)`, stackRunID, ts); err != nil {
			t.Fatalf("seed exec_steps: %v", err)
		}
		if _, err := h.DB.Exec(`INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,service_name,status,attempt_count,max_attempts,started_at,finished_at,updated_at)
 VALUES('u01-tg-1',$1,'u01-st-1','host','host-a','svc-a','succeeded',2,2,$2,$2,$2),
       ('u01-tg-2',$1,'u01-st-1','host','host-b','svc-a','succeeded',1,1,$2,$2,$2),
       ('u01-tg-3',$1,'u01-st-2','host','host-a','svc-a','succeeded',1,1,$2,$2,$2)`, stackRunID, ts); err != nil {
			t.Fatalf("seed exec_targets: %v", err)
		}
		if _, err := h.DB.Exec(`INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status,started_at,finished_at)
 VALUES('u01-at-1',$1,'u01-st-1','u01-tg-1',1,'failed',$2,$2),
       ('u01-at-2',$1,'u01-st-1','u01-tg-1',2,'succeeded',$2,$2)`, stackRunID, ts); err != nil {
			t.Fatalf("seed exec_attempts: %v", err)
		}
		stackPayload, _ := json.Marshal(map[string]any{
			"id":             "u01-dedup-stack-rec",
			"name":           "去重验证堆栈",
			"templateId":     "tpl-dedup",
			"executionRunId": stackRunID,
			"status":         execution.StatusSucceeded,
			"createdAt":      ts.Format(time.RFC3339),
		})
		if _, err := envDB.Exec(`INSERT INTO deploy_stacks(family,id,payload) VALUES('dp_stack_v1','u01-dedup-stack-rec',$1)`, stackPayload); err != nil {
			t.Fatalf("seed dp_stack_v1 mirror: %v", err)
		}
		u01SeedKernelOpsSubJob(t, envDB, envID, "u01-kjob-stack", stackRunID, "success", ts)

		// Execution #2: delivery project (failed) with 2 plan items pointing at the same execution_id
		// plus 2 execution-kernel ops_jobs sub-jobs (1 success, 1 fail).
		const delivRunID = "u01-dedup-deliv-run"
		u01SeedDeliveryProject(t, h.DB, envID, "u01-dedup-proj", "failed", delivRunID, ts)
		u01SeedExecRun(t, h.DB, envID, delivRunID, execution.KindDeliveryPlan, "u01-dedup-proj", execution.StatusFailed, ts)
		if _, err := h.DB.Exec(`INSERT INTO delivery_v2_plan_items(id,project_id,env_id,seq,service_name,target_key,target_kind,action,execution_status,execution_id)
 VALUES('u01-pi-1','u01-dedup-proj',$1,1,'svc-a','host-a','host','install','succeeded',$2),
       ('u01-pi-2','u01-dedup-proj',$1,2,'svc-b','host-b','host','install','failed',$2)`, envID, delivRunID); err != nil {
			t.Fatalf("seed delivery_v2_plan_items: %v", err)
		}
		u01SeedKernelOpsSubJob(t, envDB, envID, "u01-kjob-deliv-1", delivRunID, "success", ts)
		u01SeedKernelOpsSubJob(t, envDB, envID, "u01-kjob-deliv-2", delivRunID, "fail", ts)

		// Execution #3: v1 ops job (succeeded) dispatching 2 execution-kernel host sub-jobs into ops_jobs.
		const opsRunID = "u01-dedup-ops-run"
		u01SeedExecRun(t, h.DB, envID, opsRunID, execution.KindOpsJob, "", execution.StatusSucceeded, ts)
		u01SeedKernelOpsSubJob(t, envDB, envID, "u01-kjob-ops-1", opsRunID, "success", ts)
		u01SeedKernelOpsSubJob(t, envDB, envID, "u01-kjob-ops-2", opsRunID, "success", ts)

		// Execution #4: release linked to an exec_runs row via release_records.execution_run_id (failed).
		const relRunID = "u01-dedup-rel-run"
		u01SeedExecRun(t, h.DB, envID, relRunID, execution.KindRelease, "u01-dedup-rel", execution.StatusFailed, ts)
		u01SeedRelease(t, h.DB, envID, "u01-dedup-rel", "failed", relRunID, ts)

		ov, _ := u01GetOverview(t, h, envID, "days=7&timezone=UTC")
		u01AssertDay(t, "dedup(4-unique-executions)", u01DayIndex(ov.Days), dayKey, 4, 2, 2)
		if tot, done, fail := u01SumDays(ov.Days); tot != 4 || done != 2 || fail != 2 {
			t.Errorf("dedup 7d sum got total=%d done=%d failed=%d, want exact 4/2/2 (no double-counting)", tot, done, fail)
		}
	})

	// 5. Real /api/v1 stack + ops job creation path (writes exec_runs + dp_stack_v1 via live HTTP handlers).
	t.Run("RealAPIStackAndOpsJobCountedOnce", func(t *testing.T) {
		envID, envDB := u01CreateEnv(t, h, "u01-live-api")

		var tpl struct {
			ID string `json:"id"`
		}
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/deploy/templates", envID), map[string]any{
			"name": "u01-real-tpl",
			"steps": []map[string]any{
				{"key": "checkpoint", "name": "起始检查点", "type": "startStep"},
			},
		}, http.StatusCreated, &tpl)

		var stack struct {
			ID             string `json:"id"`
			ExecutionRunID string `json:"executionRunId"`
			Status         string `json:"status"`
		}
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/deploy/stacks", envID), map[string]any{
			"name":       "u01-real-stack",
			"templateId": tpl.ID,
		}, http.StatusAccepted, &stack)
		if stack.ExecutionRunID == "" || stack.Status != execution.StatusSucceeded {
			t.Fatalf("unexpected real stack response: %+v", stack)
		}

		opsRun := u01CollectWithReceipt(t, h, envID, envDB)
		// Re-read both terminal executions after the actual file receipt.
		for id, kind := range map[string]string{stack.ExecutionRunID: execution.KindTemplate, opsRun.ID: execution.KindOpsJob} {
			var run execution.Run
			h.API(http.MethodGet, "/api/v1/environments/"+envID+"/executions/"+id, nil, http.StatusOK, &run)
			if run.ID != id || run.EnvID != envID || run.Kind != kind || run.Status != execution.StatusSucceeded ||
				run.FinishedAt == nil || len(run.Steps) != 1 || run.Steps[0].Status != execution.StatusSucceeded || run.Steps[0].FinishedAt == nil {
				t.Fatalf("%s persisted execution: kind=%q status=%q finished=%t steps=%d", kind, run.Kind, run.Status, run.FinishedAt != nil, len(run.Steps))
			}
			t.Logf("%s persisted run and step succeeded with completion timestamps", kind)
		}
		var mirroredID string
		if err := envDB.QueryRow(`SELECT payload->>'executionRunId' FROM deploy_stacks WHERE family='dp_stack_v1' AND id=$1`, stack.ID).Scan(&mirroredID); err != nil || mirroredID != stack.ExecutionRunID {
			t.Fatalf("expected the stack mirror to reference its execution, err=%v", err)
		}

		ov, _ := u01GetOverview(t, h, envID, "days=7&timezone=UTC")
		tot, done, fail := u01SumDays(ov.Days)
		t.Logf("real API stack and collection total=%d done=%d failed=%d", tot, done, fail)
		if tot != 2 || done != 2 || fail != 0 {
			t.Errorf("real API stack + ops job 7d sum got total=%d done=%d failed=%d, want 2/2/0", tot, done, fail)
		}
	})

	// 6. Standalone environment-scoped execution tables aligned with GET /executions
	//    (dp_appmodel_job_t, deploy_run_group_stacks, delivery_engineering_runs, non-kernel ops_jobs).
	t.Run("LegacyEnvScopedExecutionSources", func(t *testing.T) {
		envID, envDB := u01CreateEnv(t, h, "u01-env-scoped")
		utcToday := u01DBTodayDate(t, h.DB, "UTC")
		ts := utcToday.AddDate(0, 0, -1).Add(12 * time.Hour)
		dayKey := ts.Format("2006-01-02")
		tsLegacyStr := ts.Format("2006-01-02 15:04:05")

		// Legacy single-template stack: 1 success + 1 fail.
		if _, err := envDB.Exec(`INSERT INTO deploy_stacks(family,id,payload) VALUES
 ('dp_appmodel_job_t','u01-leg-stack-ok',jsonb_build_object('jobId','u01-leg-stack-ok','jobName','历史堆栈成功','appId',$1::text,'status','success','createDate',$2::text)),
 ('dp_appmodel_job_t','u01-leg-stack-fail',jsonb_build_object('jobId','u01-leg-stack-fail','jobName','历史堆栈失败','appId',$1::text,'status','fail','createDate',$2::text))`,
			envID, tsLegacyStr); err != nil {
			t.Fatalf("seed legacy deploy_stacks: %v", err)
		}
		// Legacy run-group stack: 1 success + 1 fail.
		if _, err := envDB.Exec(`INSERT INTO deploy_run_group_stacks(id,payload) VALUES
 ('u01-leg-rg-ok',jsonb_build_object('jobId','u01-leg-rg-ok','groupName','运行组成功','appId',$1::text,'status','success','createDate',$2::text)),
 ('u01-leg-rg-fail',jsonb_build_object('jobId','u01-leg-rg-fail','groupName','运行组失败','appId',$1::text,'status','fail','createDate',$2::text))`,
			envID, tsLegacyStr); err != nil {
			t.Fatalf("seed legacy deploy_run_group_stacks: %v", err)
		}
		// Legacy delivery engineering runs: 1 success + 1 fail.
		if _, err := envDB.Exec(`INSERT INTO delivery_projects(id,name,version) VALUES('u01-leg-proj','历史交付工程','1.0.0')`); err != nil {
			t.Fatalf("seed legacy delivery_projects: %v", err)
		}
		if _, err := envDB.Exec(`INSERT INTO delivery_engineering_runs(id,project,task_key,stage,level,actor,state,started,ended) VALUES
 ('u01-leg-eng-ok','u01-leg-proj','singleTaskId_ok','deploy','M1','initial-admin','success',$1,$1),
 ('u01-leg-eng-fail','u01-leg-proj','singleTaskId_fail','deploy','M1','initial-admin','fail',$1,$1)`, ts); err != nil {
			t.Fatalf("seed legacy delivery_engineering_runs: %v", err)
		}
		// Standalone non-kernel ops jobs (e.g. legacy basic ops or stackops command): 1 success + 1 fail.
		if _, err := envDB.Exec(`INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time) VALUES
 ('u01-leg-ops-ok','堆栈运维:重启',$1,'runscript','success','{}',60,0,'initial-admin','initial-admin',$2,$2,$2),
 ('u01-leg-ops-fail','堆栈运维:巡检',$1,'runscript','fail','{}',60,0,'initial-admin','initial-admin',$2,$2,$2)`, envID, ts); err != nil {
			t.Fatalf("seed standalone ops_jobs: %v", err)
		}

		ov, _ := u01GetOverview(t, h, envID, "days=7&timezone=UTC")
		u01AssertDay(t, "env-scoped(legacy-4-sources)", u01DayIndex(ov.Days), dayKey, 8, 4, 4)
		if tot, done, fail := u01SumDays(ov.Days); tot != 8 || done != 4 || fail != 4 {
			t.Errorf("env-scoped legacy 7d sum got total=%d done=%d failed=%d, want 8/4/4", tot, done, fail)
		}
	})
}

// Keep the original stack, environment and counts. The transport job is
// evidence of the same operation, not an extra standalone execution.
func u01CollectWithReceipt(t *testing.T, h *sampleproduct.ClusterHarness, envID string, envDB *sql.DB) execution.Run {
	t.Helper()
	local := *h
	local.T = t
	local.EnvID = envID
	local.UseCollectionStore()
	local.Agents = nil
	local.StartRealAgents(1)
	node := local.Agents[0]
	account := sampleproduct.CurrentOSUser(t)
	base := "/api/v1/environments/" + envID + "/ops"
	local.API("POST", base+"/accounts", map[string]any{"name": "u01-service", "username": account, "authKind": "os_user"}, 201, nil)
	dir := filepath.Join(node.ExchangeDir, local.EnvServer().LegacyAppID(), node.Environment, "collect")
	sample := []byte("u01 synthetic exchange record\n")
	if os.MkdirAll(dir, 0700) != nil || os.WriteFile(filepath.Join(dir, "report.txt"), sample, 0600) != nil {
		t.Fatal("cannot prepare private agent fixture")
	}
	body := map[string]any{"name": "u01-real-ops-collect", "hosts": []string{node.Name}, "path": "/opt/hiops/files/collect/report.txt", "executeUser": account}
	var run execution.Run
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		response := local.DoRaw("POST", base+"/file-collect", body, nil)
		if response.StatusCode == 409 {
			// The first authenticated operation poll can follow the online heartbeat.
			var rejection struct{ Error struct{ Code string } }
			err := json.NewDecoder(response.Body).Decode(&rejection)
			response.Body.Close()
			if err != nil || rejection.Error.Code != "GATE_UNSATISFIED" {
				t.Fatal("unrelated collection rejection")
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		err := json.NewDecoder(response.Body).Decode(&run)
		response.Body.Close()
		if err != nil || response.StatusCode != 202 || run.ID == "" || run.Kind != execution.KindOpsJob {
			t.Fatalf("collection submission HTTP %d", response.StatusCode)
		}
		break
	}
	if run.ID == "" {
		t.Fatal("missing agent capability")
	}
	engine := local.Server.ExecutionService()
	for !execution.IsTerminalStatus(run.Status) && time.Now().Before(deadline) {
		if _, err := engine.AdvanceRun(t.Context(), run.ID); err != nil {
			t.Fatal(err)
		}
		local.API("GET", "/api/v1/environments/"+envID+"/executions/"+run.ID, nil, 200, &run)
		if !execution.IsTerminalStatus(run.Status) {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if run.Status != execution.StatusSucceeded || len(run.Steps) != 1 || run.Steps[0].ExecutorType != "opsFileCollect" || len(run.Steps[0].Targets) != 1 {
		t.Fatalf("collection has no real successful target, status=%s", run.Status)
	}
	target := run.Steps[0].Targets[0]
	var output struct {
		SHA256, Download string
		Size             int64
	}
	digest := sha256.Sum256(sample)
	url := base + "/file-collect/" + run.ID + "/targets/" + target.ID + "/download"
	if target.TargetKind != execution.TargetHost || target.TargetKey != node.Name || target.Status != execution.StatusSucceeded || json.Unmarshal(target.Output, &output) != nil ||
		output.SHA256 != hex.EncodeToString(digest[:]) || output.Download != url || output.Size != int64(len(sample)) {
		t.Fatal("target or receipt mismatch")
	}
	var linked bool
	if err := envDB.QueryRow(`SELECT count(*)=1 AND bool_and(o.created_by='execution-kernel' AND t.id=$2 AND t.node_id=$3 AND t.status='success' AND t.transport='agent'
 AND t.finished_at IS NOT NULL AND t.receipt->>'sha256'=$4 AND t.receipt->>'fileUser'=$5 AND j.payload IS NULL AND j.parameters->>'archivePin'<>'' AND j.requester=$6)
 FROM ops_jobs o JOIN ops_basic_jobs j ON j.job=o.job_oid JOIN ops_basic_targets t ON t.job=j.job WHERE o.four_name=$1`, run.ID, target.ID, node.NodeID, output.SHA256, account, run.Actor).Scan(&linked); err != nil || !linked {
		t.Fatal("missing kernel transport or live node receipt")
	}
	response := local.DoRaw("GET", url, nil, nil)
	data, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != 200 || !bytes.Equal(data, sample) {
		t.Fatal("agent download differs from the fixture")
	}
	h.API("GET", "/api/v1/environments/"+h.EnvID+"/ops/file-collect/"+run.ID+"/targets/"+target.ID+"/download", nil, 404, nil)
	t.Log("live collection: authenticated receipt and exact bytes, foreign environment 404")
	return run
}
