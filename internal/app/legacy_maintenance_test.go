package app

import (
	"context"

	"hiops/internal/environment"
	"hiops/internal/httpx"
	"os"
	"sync"
	"testing"
	"time"
)

func TestLegacyMaintenanceUsesCalendarAndPreservesCurrentRows(t *testing.T) {
	config, e := environment.ParseMaintenanceOptions("Asia/Tokyo", "90", "")
	if e != nil {
		t.Fatal(e)
	}
	for _, in := range [][3]string{{"invalid/zone", "", ""}, {"", "-3", ""}, {"", "", "-1"}} {
		if _, e := environment.ParseMaintenanceOptions(in[0], in[1], in[2]); e == nil {
			t.Fatal("accepted", in)
		}
	}
	db := environmentTestDB(t)
	s, e := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), Maintenance: config})
	if e != nil {
		t.Fatal(e)
	}
	defer closeProjectionScopes(s)
	envDB := mainEnvDB(t, s)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	execEnv := func(q string, args ...any) {
		t.Helper()
		if _, e := envDB.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	count := func(q string, want int) {
		t.Helper()
		var n int
		if e = db.QueryRow(q).Scan(&n); e != nil || n != want {
			t.Fatal(q, n, want, e)
		}
	}
	countEnv := func(q string, want int) {
		t.Helper()
		var n int
		if e = envDB.QueryRow(q).Scan(&n); e != nil || n != want {
			t.Fatal(q, n, want, e)
		}
	}
	now := time.Date(2024, 5, 1, 2, 59, 0, 0, config.Zone)
	// Set audit_retention_days=181 so 2023-10 (ending 2023-11-01T00:00Z) is kept at
	// 2024-04-30T00:00+09:00 (cutoff 2023-10-31T15:00Z) and dropped at 2024-05-01T02:59+09:00 (cutoff 2023-11-01T15:00Z).
	exec(`INSERT INTO system_settings(key, category, value) VALUES('security.audit_retention_days', 'security', '181'::jsonb)
 ON CONFLICT (key) DO UPDATE SET value=excluded.value`)
	oldMonth := time.Date(2023, 10, 15, 0, 0, 0, 0, time.UTC)
	freshMonth := time.Date(2024, 4, 15, 0, 0, 0, 0, time.UTC)
	exec("SELECT hiops_ensure_audit_month_partition('audit_platform_logs', $1)", oldMonth)
	exec("SELECT hiops_ensure_audit_month_partition('audit_platform_logs', $1)", freshMonth)
	exec("INSERT INTO audit_platform_logs(occurred_at,actor_id,action,resource_id) VALUES($1,'initial-admin','retention.old','old'),($2,'initial-admin','retention.fresh','fresh')", oldMonth, freshMonth)
	const archives = `INSERT INTO delivery_parameter_versions(id,key_name,parameter_type,version_tag,version_time,appid) VALUES($1,$1,'service',$2,$3,'main')`
	limit := time.Date(2023, 5, 1, 1, 0, 0, 0, config.Zone).UnixMilli()
	execEnv(archives, "old", "project", limit-1)
	execEnv(archives, "edge", "project", limit)
	execEnv(archives, "last", "last", limit-1)
	if _, e = s.EnvironmentService().MaintainLegacyDataAt(t.Context(), now.Add(-time.Minute)); e != nil {
		t.Fatal(e)
	}
	count("SELECT count(*) FROM audit_platform_logs WHERE action IN ('retention.old','retention.fresh')", 2)
	if did, e := s.EnvironmentService().MaintainLegacyDataAt(t.Context(), now); e != nil || !did {
		t.Fatal(did, e)
	}
	count("SELECT count(*) FROM audit_platform_logs WHERE action='retention.old'", 0)
	count("SELECT count(*) FROM audit_platform_logs WHERE action='retention.fresh'", 1)
	countEnv("SELECT count(*) FROM delivery_parameter_versions", 3)
	s.options.Maintenance.ArchiveMonths = 12
	var wg sync.WaitGroup
	out := make(chan bool, 2)
	for i := 0; i < 2; i++ {
		wg.Go(func() {
			did, e := s.EnvironmentService().MaintainLegacyDataAt(t.Context(), now)
			if e != nil {
				t.Error(e)
			}
			out <- did
		})
	}
	wg.Wait()
	close(out)
	claimed := 0
	for v := range out {
		if v {
			claimed++
		}
	}
	if claimed != 1 {
		t.Fatal("monthly window claimed", claimed)
	}
	countEnv("SELECT count(*) FROM delivery_parameter_versions WHERE id IN ('edge','last')", 2)
	countEnv("SELECT count(*) FROM delivery_parameter_versions WHERE id='old'", 0)
	count("SELECT count(*) FROM env_maintenance_windows WHERE removed=1", 2)
	if did, e := s.EnvironmentService().MaintainLegacyDataAt(context.Background(), now.AddDate(0, -1, 0)); e != nil || did {
		t.Fatal("clock regression replay", did, e)
	}
	h := historicalHandler(t, s, nil)
	admin := loginProjectionUser(t, h, "admin")
	var env environment.SystemEnvironmentView
	identityRequest(t, h, "POST", testSystemEnvironments, httpx.PortalInput{"name": "归档隔离", "class": "staging"}, admin, 201, &env)
	child, e := s.legacyEnvironment(t.Context(), env.ID)
	if e != nil {
		t.Fatal(e)
	}
	execEnv(archives, "parent-pending", "project", limit-1)
	if _, e = child.db.Exec(archives, "child-old", "project", limit-1); e != nil {
		t.Fatal(e)
	}
	if did, e := child.server.EnvironmentService().MaintainLegacyDataAt(t.Context(), now); !did || e != nil {
		t.Fatal(did, e)
	}
	var remaining int
	if e = child.db.QueryRow("SELECT count(*) FROM delivery_parameter_versions WHERE id='child-old'").Scan(&remaining); e != nil || remaining != 0 {
		t.Fatal(remaining, e)
	}
	countEnv("SELECT count(*) FROM delivery_parameter_versions WHERE id='parent-pending'", 1)
}
