package observe_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/environment"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/outbound"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func d30SetSiteSettings(t *testing.T, h *sampleproduct.ClusterHarness, name, tz string) {
	t.Helper()
	hh := *h
	hh.T = t
	var view environment.SiteSettingsView
	hh.API(http.MethodPut, "/api/v1/system/settings/site", map[string]any{
		"name":     name,
		"timezone": tz,
	}, http.StatusOK, &view)
	if view.Timezone != tz {
		t.Fatalf("PUT /system/settings/site got timezone=%q, want %q", view.Timezone, tz)
	}
}

func d30ClearSiteSettings(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`DELETE FROM system_settings WHERE category='site'`); err != nil {
		t.Fatalf("clear site settings: %v", err)
	}
}

// TestOverviewD30SiteTimezoneDefaultAndExplicitOverridePostgres verifies D30 against
// a fresh isolated PostgreSQL 16 instance using real site settings endpoints:
//   - GET /overview without timezone uses site.timezone (fallback Asia/Shanghai when unconfigured)
//   - explicit ?timezone=... (including UTC and other IANA zones) overrides site.timezone
//   - cross-day boundary shifts strictly by the active local calendar timezone
//   - invalid explicit timezone returns 400; corrupted DB site.timezone falls back safely to Asia/Shanghai
//   - auth (401/403/viewer 200), env isolation, dedup, 7/14d bounds, and response keys stay intact.
func TestOverviewD30SiteTimezoneDefaultAndExplicitOverridePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)

	t.Run("UnconfiguredFallsBackToAsiaShanghaiAndCrossDayMatchesLocalDate", func(t *testing.T) {
		d30ClearSiteSettings(t, h.DB)
		envID, _ := u01CreateEnv(t, h, "d30-default-shanghai")

		shToday := u01DBTodayDate(t, h.DB, "Asia/Shanghai")
		// baseMidnight is (shToday - 1d) 00:00:00 +08:00 == (shToday - 2d) 16:00:00 UTC.
		// Guaranteed <= CURRENT_TIMESTAMP regardless of time of day.
		baseMidnight := shToday.AddDate(0, 0, -1)
		tsBefore := baseMidnight.Add(-time.Microsecond) // (shToday-2d) 23:59:59.999999 +08:00 == (shToday-2d) 15:59:59.999999Z
		tsAt := baseMidnight                            // (shToday-1d) 00:00:00.000000 +08:00 == (shToday-2d) 16:00:00.000000Z

		u01SeedExecRun(t, h.DB, envID, "d30-sh-before-ok", execution.KindOpsJob, "", execution.StatusSucceeded, tsBefore)
		u01SeedExecRun(t, h.DB, envID, "d30-sh-at-fail", execution.KindTemplate, "tpl-d30", execution.StatusFailed, tsAt)
		// Duplicate mirror linked to release_records must still count once.
		u01SeedExecRun(t, h.DB, envID, "d30-sh-rel-run", execution.KindRelease, "d30-sh-rel", execution.StatusSucceeded, tsAt)
		u01SeedRelease(t, h.DB, envID, "d30-sh-rel", "succeeded", "d30-sh-rel-run", tsAt)

		for _, q := range []string{"", "timezone=", "days=7", "days=14"} {
			ov, rawMap := u01GetOverview(t, h, envID, q)
			wantDays := 7
			if q == "days=14" {
				wantDays = 14
			}
			if ov.Timezone != "Asia/Shanghai" || len(ov.Days) != wantDays {
				t.Fatalf("GET /overview?%s got timezone=%q days=%d, want Asia/Shanghai and %d", q, ov.Timezone, len(ov.Days), wantDays)
			}
			for _, key := range []string{"total", "active", "online", "nodes", "configs", "artifacts", "days", "timezone", "business", "recentDeliveries"} {
				if _, ok := rawMap[key]; !ok {
					t.Errorf("GET /overview?%s missing key %q", q, key)
				}
			}
			byDay := u01DayIndex(ov.Days)
			u01AssertDay(t, "default-shanghai-before("+q+")", byDay, shToday.AddDate(0, 0, -2).Format(time.DateOnly), 1, 1, 0)
			u01AssertDay(t, "default-shanghai-at("+q+")", byDay, shToday.AddDate(0, 0, -1).Format(time.DateOnly), 2, 1, 1)
		}

		// Explicit ?timezone=UTC overrides default Asia/Shanghai: both 15:59:59.999999Z and 16:00:00Z share the same UTC date.
		ovUTC, _ := u01GetOverview(t, h, envID, "days=7&timezone=UTC")
		if ovUTC.Timezone != "UTC" {
			t.Fatalf("explicit UTC got timezone=%q", ovUTC.Timezone)
		}
		utcDay := tsBefore.UTC().Format(time.DateOnly)
		if tsAt.UTC().Format(time.DateOnly) != utcDay {
			t.Fatalf("sanity check failed: expected tsBefore and tsAt to share UTC day %s", utcDay)
		}
		u01AssertDay(t, "explicit-UTC-same-day", u01DayIndex(ovUTC.Days), utcDay, 3, 2, 1)
	})

	t.Run("ConfiguredSiteTimezoneAppliesByDefaultAndExplicitOverridesWin", func(t *testing.T) {
		envID, _ := u01CreateEnv(t, h, "d30-configured-site-tz")
		otherEnvID, _ := u01CreateEnv(t, h, "d30-configured-other-env")

		d30SetSiteSettings(t, h, "北美现场", "America/New_York")
		defer d30ClearSiteSettings(t, h.DB)

		nyToday := u01DBTodayDate(t, h.DB, "America/New_York")
		// baseMidnight is (nyToday - 1d) 00:00:00 local America/New_York (05:00:00Z in EST / 04:00:00Z in EDT).
		// Both -1µs and 0s share the SAME UTC date (nyToday - 1d), but fall on DIFFERENT NY local dates.
		baseMidnight := nyToday.AddDate(0, 0, -1)
		tsBeforeNY := baseMidnight.Add(-time.Microsecond)
		tsAtNY := baseMidnight

		u01SeedExecRun(t, h.DB, envID, "d30-ny-before-fail", execution.KindOpsJob, "", execution.StatusFailed, tsBeforeNY)
		u01SeedExecRun(t, h.DB, envID, "d30-ny-at-ok", execution.KindOpsJob, "", execution.StatusSucceeded, tsAtNY)
		// Foreign environment seed must never leak.
		u01SeedExecRun(t, h.DB, otherEnvID, "d30-other-fail", execution.KindOpsJob, "", execution.StatusFailed, tsAtNY)

		// Omitted timezone picks up configured site.timezone = America/New_York.
		ovDefault, _ := u01GetOverview(t, h, envID, "days=7")
		if ovDefault.Timezone != "America/New_York" || len(ovDefault.Days) != 7 {
			t.Fatalf("configured site.timezone default got timezone=%q days=%d", ovDefault.Timezone, len(ovDefault.Days))
		}
		byNY := u01DayIndex(ovDefault.Days)
		u01AssertDay(t, "site-ny-before", byNY, nyToday.AddDate(0, 0, -2).Format(time.DateOnly), 1, 0, 1)
		u01AssertDay(t, "site-ny-at", byNY, nyToday.AddDate(0, 0, -1).Format(time.DateOnly), 1, 1, 0)
		if tot, done, fail := u01SumDays(ovDefault.Days); tot != 2 || done != 1 || fail != 1 {
			t.Errorf("site-ny sum got %d/%d/%d, want 2/1/1 (env isolation check)", tot, done, fail)
		}

		// Explicit ?timezone=UTC overrides site.timezone and collapses both timestamps onto one UTC date.
		ovUTC, _ := u01GetOverview(t, h, envID, "days=7&timezone=UTC")
		if ovUTC.Timezone != "UTC" {
			t.Fatalf("explicit UTC override got timezone=%q", ovUTC.Timezone)
		}
		u01AssertDay(t, "explicit-UTC-over-ny", u01DayIndex(ovUTC.Days), tsAtNY.UTC().Format(time.DateOnly), 2, 1, 1)

		// Explicit ?timezone=Asia/Tokyo overrides site.timezone too.
		ovTokyo, _ := u01GetOverview(t, h, envID, "days=7&timezone="+url.QueryEscape("Asia/Tokyo"))
		if ovTokyo.Timezone != "Asia/Tokyo" {
			t.Fatalf("explicit Asia/Tokyo override got timezone=%q", ovTokyo.Timezone)
		}
		tokyoLoc, _ := time.LoadLocation("Asia/Tokyo")
		u01AssertDay(t, "explicit-Tokyo-over-ny", u01DayIndex(ovTokyo.Days), tsAtNY.In(tokyoLoc).Format(time.DateOnly), 2, 1, 1)

		// Configuring site.timezone explicitly to UTC makes omitted timezone return UTC.
		d30SetSiteSettings(t, h, "标准时现场", "UTC")
		ovSiteUTC, _ := u01GetOverview(t, h, envID, "")
		if ovSiteUTC.Timezone != "UTC" {
			t.Fatalf("configured site.timezone=UTC got timezone=%q", ovSiteUTC.Timezone)
		}
		u01AssertDay(t, "site-UTC", u01DayIndex(ovSiteUTC.Days), tsAtNY.UTC().Format(time.DateOnly), 2, 1, 1)
	})

	t.Run("ErrorStatusCorruptDBFallbackAndAuthPreserved", func(t *testing.T) {
		envID, _ := u01CreateEnv(t, h, "d30-errors-auth")
		otherEnvID, _ := u01CreateEnv(t, h, "d30-errors-auth-other")
		defer d30ClearSiteSettings(t, h.DB)

		// Explicit invalid timezone & days MUST return HTTP 400.
		for _, q := range []string{
			"timezone=Invalid/Zone",
			"timezone=%20",
			"timezone=" + strings.Repeat("a", 129),
			"days=3",
			"days=30",
			"days=bad",
		} {
			resp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+envID+"/overview?"+q, nil, nil)
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("GET /overview?%s got HTTP %d, want 400", q, resp.StatusCode)
			}
		}

		// Corrupted or non-string site.timezone in DB falls back safely to Asia/Shanghai when timezone is omitted.
		for _, rawVal := range []string{`"Invalid/Corrupt_Zone"`, `""`, `null`, `123`} {
			if _, err := h.DB.Exec(`INSERT INTO system_settings(key, category, value, updated_by, updated_at)
 VALUES('site.timezone', 'site', $1::jsonb, 'test-corrupt', now())
 ON CONFLICT (key) DO UPDATE SET category='site', value=EXCLUDED.value`, rawVal); err != nil {
				t.Fatalf("seed corrupt site.timezone %s: %v", rawVal, err)
			}
			ov, _ := u01GetOverview(t, h, envID, "")
			if ov.Timezone != "Asia/Shanghai" {
				t.Errorf("corrupt DB site.timezone=%s got %q, want fallback Asia/Shanghai", rawVal, ov.Timezone)
			}
			// Explicit invalid timezone still returns 400 even when DB fallback is active.
			badResp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+envID+"/overview?timezone=Bad/Zone", nil, nil)
			_ = badResp.Body.Close()
			if badResp.StatusCode != http.StatusBadRequest {
				t.Errorf("explicit bad timezone with corrupt DB got %d, want 400", badResp.StatusCode)
			}
		}

		// Auth & role checks: unauthenticated -> 401; read member on envID -> 200 with site timezone;
		// non-member env -> 404 (not leaked); read member cannot mutate site.timezone (403).
		d30SetSiteSettings(t, h, "东京现场", "Asia/Tokyo")

		member := *h
		member.T = t
		member.AdminCookie, member.CSRFCookie = nil, nil
		member.API(http.MethodGet, "/api/v1/environments/"+envID+"/overview", nil, http.StatusUnauthorized, nil)

		var who struct {
			Account           struct{ ID string }
			TemporaryPassword string
		}
		adminH := *h
		adminH.T = t
		adminH.API(http.MethodPost, "/api/v1/accounts", map[string]string{
			"username": "d30-reader",
			"name":     "D30 Reader",
		}, http.StatusCreated, &who)
		adminH.API(http.MethodPut, "/api/v1/system/environments/"+envID+"/members/"+who.Account.ID, map[string]string{
			"level": "read",
		}, http.StatusOK, nil)

		loginMember := func(password string) {
			t.Helper()
			member.AdminCookie, member.CSRFCookie = nil, nil
			resp := member.DoRaw(http.MethodPost, "/api/v1/login", map[string]string{
				"username": "d30-reader",
				"password": password,
			}, nil)
			defer resp.Body.Close()
			for _, c := range resp.Cookies() {
				switch c.Name {
				case httpx.SessionCookieName:
					member.AdminCookie = c
				case httpx.CSRFCookieName:
					member.CSRFCookie = c
				}
			}
			if resp.StatusCode != http.StatusOK || member.AdminCookie == nil || member.CSRFCookie == nil {
				t.Fatalf("d30-reader login failed: HTTP %d", resp.StatusCode)
			}
		}
		loginMember(who.TemporaryPassword)
		permanentPass := "D30Read!9" + store.UID()[:12]
		member.API(http.MethodPost, "/api/v1/me/password", map[string]string{
			"current": who.TemporaryPassword,
			"new":     permanentPass,
		}, http.StatusOK, nil)
		loginMember(permanentPass)

		var readerOv u01OverviewResp
		member.API(http.MethodGet, "/api/v1/environments/"+envID+"/overview", nil, http.StatusOK, &readerOv)
		if readerOv.Timezone != "Asia/Tokyo" {
			t.Fatalf("authorized read member GET /overview got tz=%q, want Asia/Tokyo", readerOv.Timezone)
		}
		member.API(http.MethodGet, "/api/v1/environments/"+otherEnvID+"/overview", nil, http.StatusNotFound, nil)
		member.API(http.MethodPut, "/api/v1/system/settings/site", map[string]any{
			"name":     "越权修改",
			"timezone": "UTC",
		}, http.StatusForbidden, nil)
	})
}

// --- Test-only controllable CURRENT_TIMESTAMP wrapper over real PostgreSQL 16 ---

var (
	d30ClockDriverOnce sync.Once
	d30ClockRegistryMu sync.RWMutex
	d30ClockByTag      = map[string]*atomic.Int64{}
	d30ClockSeq        atomic.Int64
)

func d30RegisterClockDriver() {
	d30ClockDriverOnce.Do(func() {
		sql.Register("hiops_d30_clock_pg", d30ClockDriver{})
	})
}

type d30ClockDriver struct{}

func (d30ClockDriver) Open(name string) (driver.Conn, error) {
	tag, dsn, ok := strings.Cut(name, "|")
	if !ok {
		return nil, fmt.Errorf("missing clock tag in dsn")
	}
	d30ClockRegistryMu.RLock()
	clock := d30ClockByTag[tag]
	d30ClockRegistryMu.RUnlock()
	base, err := (&pq.Driver{}).Open(dsn)
	if err != nil {
		return nil, err
	}
	return &d30ClockConn{Conn: base, clock: clock}, nil
}

type d30ClockConn struct {
	driver.Conn
	clock *atomic.Int64
}

func (c *d30ClockConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if bt, ok := c.Conn.(driver.ConnBeginTx); ok {
		return bt.BeginTx(ctx, opts)
	}
	return nil, fmt.Errorf("test driver %T does not implement driver.ConnBeginTx", c.Conn)
}

func (c *d30ClockConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *d30ClockConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if ex, ok := c.Conn.(driver.ExecerContext); ok {
		return ex.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *d30ClockConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if c.clock != nil && strings.TrimSpace(query) == "SELECT CURRENT_TIMESTAMP" {
		if ns := c.clock.Load(); ns != 0 {
			return d30ClockStmt{now: time.Unix(0, ns).UTC()}, nil
		}
	}
	if pc, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return pc.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *d30ClockConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.clock != nil && len(args) == 0 && strings.TrimSpace(query) == "SELECT CURRENT_TIMESTAMP" {
		if ns := c.clock.Load(); ns != 0 {
			return &d30ClockRows{now: time.Unix(0, ns).UTC()}, nil
		}
	}
	if qc, ok := c.Conn.(driver.QueryerContext); ok {
		return qc.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

type d30ClockStmt struct{ now time.Time }

func (d30ClockStmt) Close() error                               { return nil }
func (d30ClockStmt) NumInput() int                              { return 0 }
func (d30ClockStmt) Exec([]driver.Value) (driver.Result, error) { return nil, driver.ErrSkip }
func (s d30ClockStmt) Query([]driver.Value) (driver.Rows, error) {
	return &d30ClockRows{now: s.now}, nil
}
func (s d30ClockStmt) QueryContext(context.Context, []driver.NamedValue) (driver.Rows, error) {
	return &d30ClockRows{now: s.now}, nil
}

type d30ClockRows struct {
	now  time.Time
	done bool
}

func (*d30ClockRows) Columns() []string { return []string{"current_timestamp"} }
func (*d30ClockRows) Close() error      { return nil }
func (r *d30ClockRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.now
	return nil
}

func newD30ClockHarness(t *testing.T) (*sampleproduct.ClusterHarness, func(time.Time)) {
	t.Helper()
	d30RegisterClockDriver()
	dsn := testkit.PostgresDSN(t)
	tag := fmt.Sprintf("d30-%d", d30ClockSeq.Add(1))
	clock := &atomic.Int64{}
	d30ClockRegistryMu.Lock()
	d30ClockByTag[tag] = clock
	d30ClockRegistryMu.Unlock()
	t.Cleanup(func() {
		d30ClockRegistryMu.Lock()
		delete(d30ClockByTag, tag)
		d30ClockRegistryMu.Unlock()
	})

	db, err := sql.Open("hiops_d30_clock_pg", tag+"|"+dsn)
	if err != nil {
		t.Fatalf("open clock-wrapped pg: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	kitRoot := filepath.Join(t.TempDir(), "kit")
	pkgRoot := filepath.Join(t.TempDir(), "pkg")
	stageDir := filepath.Join(t.TempDir(), "stage")
	for _, dir := range []string{kitRoot, pkgRoot, stageDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	adminPass := "D30Clock!2026-Pass"
	srv, err := app.New(context.Background(), db, app.Options{
		AdminPassword:       adminPass,
		DSN:                 dsn,
		SoftwarePackageRoot: pkgRoot,
		SoftwareStageDir:    stageDir,
		Delivery: wire.Options{
			CredentialKey:    strings.Repeat("6b", 32),
			VersionSourceDir: kitRoot,
		},
	})
	if err != nil {
		t.Fatalf("app.New(clock): %v", err)
	}
	t.Cleanup(func() { srv.Envs.Close() })

	ts := httptest.NewServer(srv.Handler(nil))
	t.Cleanup(ts.Close)
	t.Cleanup(func() {
		outbound.SetDefaultCache(nil)
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetPlatformRegisteredProvider(nil)
	})

	h := &sampleproduct.ClusterHarness{
		T:         t,
		DB:        db,
		DSN:       dsn,
		Server:    srv,
		HTTP:      ts,
		AdminPass: adminPass,
		KitRoot:   kitRoot,
	}

	resp := h.DoRaw(http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin",
		"password": adminPass,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("clock harness login failed: HTTP %d %s", resp.StatusCode, string(body))
	}
	for _, c := range resp.Cookies() {
		switch c.Name {
		case httpx.SessionCookieName:
			h.AdminCookie = c
		case httpx.CSRFCookieName:
			h.CSRFCookie = c
		}
	}
	_ = resp.Body.Close()

	var envResp struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      "d30-clock-root",
		"class":     "staging",
		"stageRoot": filepath.Join(t.TempDir(), "root-stage"),
	}, http.StatusCreated, &envResp)
	h.EnvID = envResp.ID

	return h, func(now time.Time) {
		if now.IsZero() {
			clock.Store(0)
			return
		}
		clock.Store(now.UTC().UnixNano())
	}
}

// TestOverviewD30CrossDayAndDST23h25hControllableClockPostgres verifies exact calendar-day
// windows and bucketing on real PostgreSQL 16 + real ProjectOverview + real OverviewTx with
// a controllable CURRENT_TIMESTAMP clock covering:
//   - Cross-day boundary (UTC vs Asia/Shanghai vs America/New_York at 2026-12-14T16:30:00Z)
//   - DST 23-hour spring-forward day (America/New_York 2026-03-08, 7d=167h, 14d=335h)
//   - DST 25-hour fall-back day (America/New_York 2026-11-01, 7d=169h, 14d=337h)
func TestOverviewD30CrossDayAndDST23h25hControllableClockPostgres(t *testing.T) {
	h, setClock := newD30ClockHarness(t)
	defer setClock(time.Time{})

	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load America/New_York: %v", err)
	}

	t.Run("CrossDayBoundaryThreeTimezonesSameSnapshot", func(t *testing.T) {
		d30ClearSiteSettings(t, h.DB)
		envID, _ := u01CreateEnv(t, h, "d30-clock-crossday")

		// Freeze clock at 2026-12-14T16:30:00Z:
		//   - Asia/Shanghai:    2026-12-15 00:30:00 +08:00 (already Dec 15!)
		//   - UTC:              2026-12-14 16:30:00 +00:00 (still Dec 14)
		//   - America/New_York: 2026-12-14 11:30:00 -05:00 (still Dec 14)
		setClock(time.Date(2026, 12, 14, 16, 30, 0, 0, time.UTC))

		mustRFC3339 := func(s string) time.Time {
			v, e := time.Parse(time.RFC3339Nano, s)
			if e != nil {
				t.Fatal(e)
			}
			return v
		}
		// Seed 4 synthetic events at exact day boundaries across UTC / Shanghai / New York:
		//   e1: 2026-12-14T04:59:59.999999Z -> NY 2026-12-13, UTC 2026-12-14, SH 2026-12-14
		//   e2: 2026-12-14T05:00:00.000000Z -> NY 2026-12-14, UTC 2026-12-14, SH 2026-12-14
		//   e3: 2026-12-14T15:59:59.999999Z -> NY 2026-12-14, UTC 2026-12-14, SH 2026-12-14
		//   e4: 2026-12-14T16:00:00.000000Z -> NY 2026-12-14, UTC 2026-12-14, SH 2026-12-15
		u01SeedExecRun(t, h.DB, envID, "cd-e1-ny-prev", execution.KindOpsJob, "", execution.StatusFailed, mustRFC3339("2026-12-14T04:59:59.999999Z"))
		u01SeedExecRun(t, h.DB, envID, "cd-e2-ny-day", execution.KindTemplate, "tpl-cd", execution.StatusSucceeded, mustRFC3339("2026-12-14T05:00:00Z"))
		u01SeedRelease(t, h.DB, envID, "cd-e3-sh-prev", "succeeded", "", mustRFC3339("2026-12-14T15:59:59.999999Z"))
		u01SeedExecRun(t, h.DB, envID, "cd-e4-sh-next", execution.KindDeliveryPlan, "proj-cd", execution.StatusFailed, mustRFC3339("2026-12-14T16:00:00Z"))

		// 1. Default unconfigured -> Asia/Shanghai (window 2026-12-09 .. 2026-12-15).
		ovSH, _ := u01GetOverview(t, h, envID, "days=7")
		if ovSH.Timezone != "Asia/Shanghai" || ovSH.Days[0].Day != "2026-12-09" || ovSH.Days[6].Day != "2026-12-15" {
			t.Fatalf("Shanghai window mismatch: tz=%q range=%s..%s", ovSH.Timezone, ovSH.Days[0].Day, ovSH.Days[6].Day)
		}
		bySH := u01DayIndex(ovSH.Days)
		u01AssertDay(t, "crossday-SH-12-14", bySH, "2026-12-14", 3, 2, 1)
		u01AssertDay(t, "crossday-SH-12-15", bySH, "2026-12-15", 1, 0, 1)

		// 2. Explicit ?timezone=UTC -> UTC (window 2026-12-08 .. 2026-12-14; all 4 in 2026-12-14).
		ovUTC, _ := u01GetOverview(t, h, envID, "days=7&timezone=UTC")
		if ovUTC.Timezone != "UTC" || ovUTC.Days[0].Day != "2026-12-08" || ovUTC.Days[6].Day != "2026-12-14" {
			t.Fatalf("UTC window mismatch: tz=%q range=%s..%s", ovUTC.Timezone, ovUTC.Days[0].Day, ovUTC.Days[6].Day)
		}
		u01AssertDay(t, "crossday-UTC-12-14", u01DayIndex(ovUTC.Days), "2026-12-14", 4, 2, 2)

		// 3. Configured site.timezone=America/New_York -> default omits param, uses NY (window 2026-12-08 .. 2026-12-14).
		d30SetSiteSettings(t, h, "美东时钟验证", "America/New_York")
		ovNY, _ := u01GetOverview(t, h, envID, "days=7")
		if ovNY.Timezone != "America/New_York" || ovNY.Days[0].Day != "2026-12-08" || ovNY.Days[6].Day != "2026-12-14" {
			t.Fatalf("NY window mismatch: tz=%q range=%s..%s", ovNY.Timezone, ovNY.Days[0].Day, ovNY.Days[6].Day)
		}
		byNY := u01DayIndex(ovNY.Days)
		u01AssertDay(t, "crossday-NY-12-13", byNY, "2026-12-13", 1, 0, 1)
		u01AssertDay(t, "crossday-NY-12-14", byNY, "2026-12-14", 3, 2, 1)

		// Explicit ?timezone=Asia/Shanghai still wins over site.timezone=America/New_York.
		ovSHExplicit, _ := u01GetOverview(t, h, envID, "days=7&timezone="+url.QueryEscape("Asia/Shanghai"))
		if ovSHExplicit.Timezone != "Asia/Shanghai" || ovSHExplicit.Days[6].Day != "2026-12-15" {
			t.Fatalf("explicit SH over NY mismatch: tz=%q last=%s", ovSHExplicit.Timezone, ovSHExplicit.Days[6].Day)
		}
		t.Logf("[D30-CROSSDAY] clock=2026-12-14T16:30:00Z | SH=%s..%s (12-14:3,12-15:1) | UTC=%s..%s (12-14:4) | NY=%s..%s (12-13:1,12-14:3)",
			ovSH.Days[0].Day, ovSH.Days[6].Day, ovUTC.Days[0].Day, ovUTC.Days[6].Day, ovNY.Days[0].Day, ovNY.Days[6].Day)
	})

	t.Run("DSTSpringForward23HourDay", func(t *testing.T) {
		// 2026-03-08 in America/New_York springs forward 02:00 EST -> 03:00 EDT (23-hour calendar day).
		dstStart := time.Date(2026, 3, 8, 0, 0, 0, 0, nyLoc)
		dstEnd := time.Date(2026, 3, 9, 0, 0, 0, 0, nyLoc)
		if dstEnd.Sub(dstStart) != 23*time.Hour {
			t.Fatalf("expected 23h DST spring-forward day, got %v", dstEnd.Sub(dstStart))
		}
		w7From := time.Date(2026, 3, 4, 0, 0, 0, 0, nyLoc)
		w7Until := time.Date(2026, 3, 11, 0, 0, 0, 0, nyLoc)
		if w7Until.Sub(w7From) != 167*time.Hour {
			t.Fatalf("expected 167h 7-day spring-forward window, got %v", w7Until.Sub(w7From))
		}
		w14From := time.Date(2026, 2, 25, 0, 0, 0, 0, nyLoc)
		if w7Until.Sub(w14From) != 335*time.Hour {
			t.Fatalf("expected 335h 14-day spring-forward window, got %v", w7Until.Sub(w14From))
		}

		envID, _ := u01CreateEnv(t, h, "d30-dst-23h")
		d30SetSiteSettings(t, h, "美东夏令时23h", "America/New_York")
		setClock(time.Date(2026, 3, 10, 12, 0, 0, 0, nyLoc))

		// Window lower & upper bounds (proving exact half-open [From, Until) 167h/335h calendar bounds, NOT 168h/336h).
		u01SeedExecRun(t, h.DB, envID, "sf-w14-out", execution.KindOpsJob, "", execution.StatusFailed, w14From.Add(-time.Microsecond))
		u01SeedExecRun(t, h.DB, envID, "sf-w14-in", execution.KindOpsJob, "", execution.StatusSucceeded, w14From)
		u01SeedExecRun(t, h.DB, envID, "sf-w7-out", execution.KindOpsJob, "", execution.StatusFailed, w7From.Add(-time.Microsecond))
		u01SeedExecRun(t, h.DB, envID, "sf-w7-in", execution.KindOpsJob, "", execution.StatusSucceeded, w7From)
		u01SeedExecRun(t, h.DB, envID, "sf-w7-last-in", execution.KindOpsJob, "", execution.StatusSucceeded, w7Until.Add(-time.Microsecond)) // 2026-03-10 23:59:59.999999 EDT (UTC 03-11!)
		u01SeedExecRun(t, h.DB, envID, "sf-w7-after-out", execution.KindOpsJob, "", execution.StatusFailed, w7Until)                         // 2026-03-11 00:00:00 EDT (excluded)

		// Exact 23-hour day (2026-03-08) brackets:
		u01SeedExecRun(t, h.DB, envID, "sf-prev-end", execution.KindOpsJob, "", execution.StatusSucceeded, dstStart.Add(-time.Microsecond))    // 2026-03-07 23:59:59.999999 EST
		u01SeedExecRun(t, h.DB, envID, "sf-day-start", execution.KindOpsJob, "", execution.StatusSucceeded, dstStart)                          // 2026-03-08 00:00:00 EST (05:00Z)
		u01SeedExecRun(t, h.DB, envID, "sf-pre-jump", execution.KindOpsJob, "", execution.StatusFailed, dstStart.Add(2*time.Hour-time.Second)) // 2026-03-08 01:59:59 EST (06:59:59Z)
		u01SeedExecRun(t, h.DB, envID, "sf-post-jump", execution.KindTemplate, "tpl-sf", execution.StatusSucceeded, dstStart.Add(2*time.Hour)) // 2026-03-08 03:00:00 EDT (07:00:00Z)
		u01SeedExecRun(t, h.DB, envID, "sf-day-end", execution.KindOpsJob, "", execution.StatusFailed, dstEnd.Add(-time.Microsecond))          // 2026-03-08 23:59:59.999999 EDT (22h59m59.999999s after midnight!)
		u01SeedExecRun(t, h.DB, envID, "sf-next-start", execution.KindOpsJob, "", execution.StatusSucceeded, dstEnd)                           // 2026-03-09 00:00:00 EDT (exactly 23h after 03-08 midnight!)

		ov7, _ := u01GetOverview(t, h, envID, "days=7")
		if ov7.Timezone != "America/New_York" || ov7.Days[0].Day != "2026-03-04" || ov7.Days[6].Day != "2026-03-10" {
			t.Fatalf("DST-23h 7d header mismatch: tz=%q range=%s..%s", ov7.Timezone, ov7.Days[0].Day, ov7.Days[6].Day)
		}
		by7 := u01DayIndex(ov7.Days)
		u01AssertDay(t, "DST-23h-7d(03-04)", by7, "2026-03-04", 1, 1, 0)
		u01AssertDay(t, "DST-23h-7d(03-07)", by7, "2026-03-07", 1, 1, 0)
		u01AssertDay(t, "DST-23h-7d(03-08-23h-day)", by7, "2026-03-08", 4, 2, 2)
		u01AssertDay(t, "DST-23h-7d(03-09)", by7, "2026-03-09", 1, 1, 0)
		u01AssertDay(t, "DST-23h-7d(03-10-upper-bound)", by7, "2026-03-10", 1, 1, 0)
		if tot, done, fail := u01SumDays(ov7.Days); tot != 8 || done != 6 || fail != 2 {
			t.Fatalf("DST-23h 7d sum got %d/%d/%d, want 8/6/2", tot, done, fail)
		}

		ov14, _ := u01GetOverview(t, h, envID, "days=14")
		if ov14.Timezone != "America/New_York" || ov14.Days[0].Day != "2026-02-25" || ov14.Days[13].Day != "2026-03-10" {
			t.Fatalf("DST-23h 14d header mismatch: tz=%q range=%s..%s", ov14.Timezone, ov14.Days[0].Day, ov14.Days[13].Day)
		}
		by14 := u01DayIndex(ov14.Days)
		u01AssertDay(t, "DST-23h-14d(02-25)", by14, "2026-02-25", 1, 1, 0)
		u01AssertDay(t, "DST-23h-14d(03-03)", by14, "2026-03-03", 1, 0, 1)
		u01AssertDay(t, "DST-23h-14d(03-08-23h-day)", by14, "2026-03-08", 4, 2, 2)
		u01AssertDay(t, "DST-23h-14d(03-10-upper-bound)", by14, "2026-03-10", 1, 1, 0)
		if tot, done, fail := u01SumDays(ov14.Days); tot != 10 || done != 7 || fail != 3 {
			t.Fatalf("DST-23h 14d sum got %d/%d/%d, want 10/7/3 (w14From-1µs & w7Until excluded)", tot, done, fail)
		}

		// Explicit ?timezone=UTC splits the same 2026-03-08 23:59:59 EDT (= 2026-03-09T03:59:59Z) into UTC 2026-03-09!
		ovUTC, _ := u01GetOverview(t, h, envID, "days=7&timezone=UTC")
		byUTC := u01DayIndex(ovUTC.Days)
		u01AssertDay(t, "DST-23h-UTC(03-08)", byUTC, "2026-03-08", 4, 3, 1) // prev-end (04:59Z) + day-start (05:00Z) + pre-jump (06:59Z) + post-jump (07:00Z)
		u01AssertDay(t, "DST-23h-UTC(03-09)", byUTC, "2026-03-09", 2, 1, 1) // day-end (03:59Z) + next-start (04:00Z)
		u01AssertDay(t, "DST-23h-UTC(03-10)", byUTC, "2026-03-10", 0, 0, 0) // sf-w7-last-in is 03-11T03:59Z (outside UTC 03-10)
		t.Logf("[D30-DST-23H] 2026-03-08 (23h): NY 7d(167h)=8/6/2 [03-04:1, 03-07:1, 03-08:4, 03-09:1, 03-10:1], 14d(335h)=10/7/3 | UTC [03-08:4, 03-09:2, 03-10:0]")
	})

	t.Run("DSTFallBack25HourDay", func(t *testing.T) {
		// 2026-11-01 in America/New_York falls back 01:59:59 EDT -> 01:00:00 EST (25-hour calendar day).
		dstStart := time.Date(2026, 11, 1, 0, 0, 0, 0, nyLoc)
		dstEnd := time.Date(2026, 11, 2, 0, 0, 0, 0, nyLoc)
		if dstEnd.Sub(dstStart) != 25*time.Hour {
			t.Fatalf("expected 25h DST fall-back day, got %v", dstEnd.Sub(dstStart))
		}
		w7From := time.Date(2026, 10, 28, 0, 0, 0, 0, nyLoc)
		w7Until := time.Date(2026, 11, 4, 0, 0, 0, 0, nyLoc)
		if w7Until.Sub(w7From) != 169*time.Hour {
			t.Fatalf("expected 169h 7-day fall-back window, got %v", w7Until.Sub(w7From))
		}
		w14From := time.Date(2026, 10, 21, 0, 0, 0, 0, nyLoc)
		if w7Until.Sub(w14From) != 337*time.Hour {
			t.Fatalf("expected 337h 14-day fall-back window, got %v", w7Until.Sub(w14From))
		}

		envID, _ := u01CreateEnv(t, h, "d30-dst-25h")
		d30SetSiteSettings(t, h, "美东冬令时25h", "America/New_York")
		setClock(time.Date(2026, 11, 3, 12, 0, 0, 0, nyLoc))

		// Window lower & upper bounds (proving exact half-open [From, Until) 169h/337h calendar bounds, NOT 168h/336h).
		u01SeedExecRun(t, h.DB, envID, "fb-w14-out", execution.KindOpsJob, "", execution.StatusFailed, w14From.Add(-time.Microsecond))
		u01SeedExecRun(t, h.DB, envID, "fb-w14-in", execution.KindOpsJob, "", execution.StatusSucceeded, w14From)
		u01SeedExecRun(t, h.DB, envID, "fb-w7-out", execution.KindOpsJob, "", execution.StatusFailed, w7From.Add(-time.Microsecond))
		u01SeedExecRun(t, h.DB, envID, "fb-w7-in", execution.KindOpsJob, "", execution.StatusSucceeded, w7From)
		u01SeedExecRun(t, h.DB, envID, "fb-w7-last-in", execution.KindOpsJob, "", execution.StatusSucceeded, w7Until.Add(-time.Microsecond)) // 2026-11-03 23:59:59.999999 EST (UTC 11-04!)
		u01SeedExecRun(t, h.DB, envID, "fb-w7-after-out", execution.KindOpsJob, "", execution.StatusFailed, w7Until)                         // 2026-11-04 00:00:00 EST (excluded)

		// Exact 25-hour day (2026-11-01) brackets, including BOTH repeated 01:30 instances:
		u01SeedExecRun(t, h.DB, envID, "fb-prev-end", execution.KindOpsJob, "", execution.StatusSucceeded, dstStart.Add(-time.Microsecond))          // 2026-10-31 23:59:59.999999 EDT (11-01T03:59:59.999999Z)
		u01SeedExecRun(t, h.DB, envID, "fb-day-start", execution.KindOpsJob, "", execution.StatusSucceeded, dstStart)                                // 2026-11-01 00:00:00 EDT (04:00Z)
		u01SeedExecRun(t, h.DB, envID, "fb-first-0130", execution.KindOpsJob, "", execution.StatusFailed, dstStart.Add(90*time.Minute))              // 2026-11-01 01:30:00 EDT (05:30Z)
		u01SeedExecRun(t, h.DB, envID, "fb-second-0130", execution.KindTemplate, "tpl-fb", execution.StatusSucceeded, dstStart.Add(150*time.Minute)) // 2026-11-01 01:30:00 EST (06:30Z)
		u01SeedExecRun(t, h.DB, envID, "fb-day-end", execution.KindOpsJob, "", execution.StatusFailed, dstEnd.Add(-time.Microsecond))                // 2026-11-01 23:59:59.999999 EST (24h59m59.999999s after midnight!)
		u01SeedExecRun(t, h.DB, envID, "fb-next-start", execution.KindOpsJob, "", execution.StatusSucceeded, dstEnd)                                 // 2026-11-02 00:00:00 EST (exactly 25h after 11-01 midnight!)

		ov7, _ := u01GetOverview(t, h, envID, "days=7")
		if ov7.Timezone != "America/New_York" || ov7.Days[0].Day != "2026-10-28" || ov7.Days[6].Day != "2026-11-03" {
			t.Fatalf("DST-25h 7d header mismatch: tz=%q range=%s..%s", ov7.Timezone, ov7.Days[0].Day, ov7.Days[6].Day)
		}
		by7 := u01DayIndex(ov7.Days)
		u01AssertDay(t, "DST-25h-7d(10-28)", by7, "2026-10-28", 1, 1, 0)
		u01AssertDay(t, "DST-25h-7d(10-31)", by7, "2026-10-31", 1, 1, 0)
		u01AssertDay(t, "DST-25h-7d(11-01-25h-day)", by7, "2026-11-01", 4, 2, 2)
		u01AssertDay(t, "DST-25h-7d(11-02)", by7, "2026-11-02", 1, 1, 0)
		u01AssertDay(t, "DST-25h-7d(11-03-upper-bound)", by7, "2026-11-03", 1, 1, 0)
		if tot, done, fail := u01SumDays(ov7.Days); tot != 8 || done != 6 || fail != 2 {
			t.Fatalf("DST-25h 7d sum got %d/%d/%d, want 8/6/2", tot, done, fail)
		}

		ov14, _ := u01GetOverview(t, h, envID, "days=14")
		if ov14.Timezone != "America/New_York" || ov14.Days[0].Day != "2026-10-21" || ov14.Days[13].Day != "2026-11-03" {
			t.Fatalf("DST-25h 14d header mismatch: tz=%q range=%s..%s", ov14.Timezone, ov14.Days[0].Day, ov14.Days[13].Day)
		}
		by14 := u01DayIndex(ov14.Days)
		u01AssertDay(t, "DST-25h-14d(10-21)", by14, "2026-10-21", 1, 1, 0)
		u01AssertDay(t, "DST-25h-14d(10-27)", by14, "2026-10-27", 1, 0, 1)
		u01AssertDay(t, "DST-25h-14d(11-01-25h-day)", by14, "2026-11-01", 4, 2, 2)
		u01AssertDay(t, "DST-25h-14d(11-03-upper-bound)", by14, "2026-11-03", 1, 1, 0)
		if tot, done, fail := u01SumDays(ov14.Days); tot != 10 || done != 7 || fail != 3 {
			t.Fatalf("DST-25h 14d sum got %d/%d/%d, want 10/7/3 (w14From-1µs & w7Until excluded)", tot, done, fail)
		}

		// Explicit ?timezone=UTC splits the same 2026-11-01 23:59:59 EST (= 2026-11-02T04:59:59Z) into UTC 2026-11-02!
		ovUTC, _ := u01GetOverview(t, h, envID, "days=7&timezone=UTC")
		byUTC := u01DayIndex(ovUTC.Days)
		u01AssertDay(t, "DST-25h-UTC(11-01)", byUTC, "2026-11-01", 4, 3, 1) // prev-end (03:59Z) + day-start (04:00Z) + first-0130 (05:30Z) + second-0130 (06:30Z)
		u01AssertDay(t, "DST-25h-UTC(11-02)", byUTC, "2026-11-02", 2, 1, 1) // day-end (04:59Z) + next-start (05:00Z)
		u01AssertDay(t, "DST-25h-UTC(11-03)", byUTC, "2026-11-03", 0, 0, 0) // fb-w7-last-in is 11-04T04:59Z (outside UTC 11-03)
		t.Logf("[D30-DST-25H] 2026-11-01 (25h): NY 7d(169h)=8/6/2 [10-28:1, 10-31:1, 11-01:4, 11-02:1, 11-03:1], 14d(337h)=10/7/3 | UTC [11-01:4, 11-02:2, 11-03:0]")
	})
}
