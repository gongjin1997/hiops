package upgrade_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/testkit"
	"hiops/internal/upgrade"
)

const e06TestPassword = "TestUpgradeAdmin#2026!"

func TestE06NormalizeAndBuildIdentifierUnits(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"0.9.0", "0.9.0"},
		{" 2.4.6 ", "2.4.6"},
		{"v2.4.6", "v2.4.6"},
		{"9.9.9.1", "9.9.9.1"},
		{"1.9.0-rc.1", "1.9.0-rc.1"},
	}
	for _, tc := range valid {
		if got := upgrade.NormalizeProductVersion(tc.in); got != tc.want {
			t.Fatalf("NormalizeProductVersion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	invalid := []string{
		"",
		"   ",
		"dev",
		"DEV",
		"devel",
		"(devel)",
		"unknown",
		"none",
		"unrecorded",
		upgrade.VersionUnrecordedLabel,
		"Go 177+a0b9b3413eec",
		"1.2.3 extra",
		"1.2.3\n",
	}
	for _, raw := range invalid {
		if got := upgrade.NormalizeProductVersion(raw); got != "" {
			t.Fatalf("NormalizeProductVersion(%q) = %q, want empty", raw, got)
		}
	}

	if got := upgrade.FormatBuildIdentifier(177, "A0B9B3413EEC"+strings.Repeat("0", 52)); got != "Go 177+a0b9b3413eec" {
		t.Fatalf("FormatBuildIdentifier got %q", got)
	}
	if got := upgrade.FormatBuildIdentifier(0, strings.Repeat("a", 64)); got != "" {
		t.Fatalf("FormatBuildIdentifier zero schema got %q, want empty", got)
	}
	if got := upgrade.FormatBuildIdentifier(177, "short"); got != "" {
		t.Fatalf("FormatBuildIdentifier short digest got %q, want empty", got)
	}
}

func e06LoginUser(t *testing.T, h http.Handler, username, password string) []*http.Cookie {
	t.Helper()
	body, err := json.Marshal(map[string]string{"username": username, "password": password})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s failed: %d %s", username, rec.Code, rec.Body.String())
	}
	return rec.Result().Cookies()
}

func e06AttachAuth(req *http.Request, cookies []*http.Cookie) {
	for _, c := range cookies {
		req.AddCookie(c)
		if c.Name == "hiops_csrf" && c.Value != "" {
			req.Header.Set("X-CSRF-Token", c.Value)
		}
	}
}

func e06CreateNonAdminUser(t *testing.T, h http.Handler, adminCookies []*http.Cookie, username string) []*http.Cookie {
	t.Helper()
	body, err := json.Marshal(map[string]string{
		"username": username,
		"name":     "非平台管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/accounts", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	e06AttachAuth(req, adminCookies)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create account %s failed: %d %s", username, rec.Code, rec.Body.String())
	}
	var cred iam.AccountCredential
	if err := json.Unmarshal(rec.Body.Bytes(), &cred); err != nil {
		t.Fatal(err)
	}
	if cred.TemporaryPassword == "" {
		t.Fatalf("expected temporary password in account creation response: %s", rec.Body.String())
	}
	// Grant environment admin role on main so test proves even an environment admin is denied platform upgrades (403).
	memberBody, _ := json.Marshal(map[string]string{"role": "admin"})
	mReq := httptest.NewRequest(http.MethodPut, "/api/v1/system/environments/main/members/"+cred.Account.ID, bytes.NewReader(memberBody))
	mReq.Header.Set("Content-Type", "application/json")
	e06AttachAuth(mReq, adminCookies)
	mRec := httptest.NewRecorder()
	h.ServeHTTP(mRec, mReq)
	if mRec.Code != http.StatusOK {
		t.Fatalf("grant main admin role failed: %d %s", mRec.Code, mRec.Body.String())
	}
	firstCookies := e06LoginUser(t, h, username, cred.TemporaryPassword)
	pwBody, _ := json.Marshal(map[string]string{"current": cred.TemporaryPassword, "new": e06TestPassword})
	pwReq := httptest.NewRequest(http.MethodPost, "/api/v1/me/password", bytes.NewReader(pwBody))
	pwReq.Header.Set("Content-Type", "application/json")
	pwReq.RemoteAddr = "198.51.100.42:41234"
	e06AttachAuth(pwReq, firstCookies)
	pwRec := httptest.NewRecorder()
	h.ServeHTTP(pwRec, pwReq)
	if pwRec.Code != http.StatusOK {
		t.Fatalf("set first password for %s failed: %d %s", username, pwRec.Code, pwRec.Body.String())
	}
	return e06LoginUser(t, h, username, e06TestPassword)
}

func e06DoJSON(t *testing.T, h http.Handler, method, path string, body any, cookies []*http.Cookie, wantStatus int) map[string]any {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(b)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	e06AttachAuth(req, cookies)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: decode JSON failed: %v body=%s", method, path, err, rec.Body.String())
	}
	return out
}

func e06WriteCandidateSource(t *testing.T, version string, schemaVersion int, payload []byte) (upgrade.Source, upgrade.Release) {
	t.Helper()
	archiveBytes, bundleDigest, binDigest := buildTestArchive(t, upgrade.ArchiveBinaryPath, payload)
	drop := t.TempDir()
	if err := os.WriteFile(filepath.Join(drop, upgrade.VersionedArchiveName(version)), archiveBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	rel := upgrade.Release{
		Version:       version,
		SchemaVersion: schemaVersion,
		BundleDigest:  bundleDigest,
		BinaryDigest:  binDigest,
	}
	manifest, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(drop, upgrade.ManifestName), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	return upgrade.Source{Directory: drop, TrustedDigest: bundleDigest}, rel
}

func e06MountCustomService(s *app.Server, db *sql.DB, src upgrade.Source, runVer, runDig func() string) (*upgrade.Service, http.Handler) {
	svc := &upgrade.Service{
		DB:               db,
		Source:           src,
		AccountAdmin:     s.IAMService().AccountAdmin,
		LockLocalSession: iam.LockLocalSession,
		AccountEvent:     iam.AccountEvent,
		RunningVersion:   runVer,
		RunningDigest:    runDig,
	}
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	svc.RegisterV1Routes(mux, httpx.NewRouteRegistry(s.IAMService().AuthorizeMiddleware))
	return svc, mux
}

func TestE06FirstInstallDedupAndNoExecutableActionsPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	s, err := app.New(ctx, db, app.Options{AdminPassword: e06TestPassword})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	appHandler := s.Handler(nil)
	adminCookies := e06LoginUser(t, appHandler, "admin", e06TestPassword)

	digest1 := strings.Repeat("1", 64)
	svc, h := e06MountCustomService(s, db, upgrade.Source{}, func() string { return "2.4.0" }, func() string { return digest1 })

	// 1. First install + concurrent repeated starts of the same image must deduplicate to 1 row.
	if err := svc.RecordRunningInstallation(ctx); err != nil {
		t.Fatalf("RecordRunningInstallation: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- svc.RecordInstallDigest(ctx, digest1)
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatalf("concurrent RecordInstallDigest failed: %v", e)
		}
	}

	var installCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM upgrade_platform_installs`).Scan(&installCount); err != nil {
		t.Fatal(err)
	}
	if installCount != 1 {
		t.Fatalf("expected 1 deduplicated installation row, got %d", installCount)
	}
	var schemaHead int
	if err := db.QueryRowContext(ctx, `SELECT max(version) FROM store_schema_versions`).Scan(&schemaHead); err != nil {
		t.Fatal(err)
	}
	wantBuild := upgrade.FormatBuildIdentifier(schemaHead, digest1)

	// 2. GET /api/v1/system/upgrades shows evidenced product version separated from buildVersion/digest/schemaVersion.
	list := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", nil, adminCookies, http.StatusOK)
	if list["currentVersion"] != "2.4.0" || list["currentVersionRecorded"] != true || list["currentVersionSource"] != upgrade.VersionSourceInstallation {
		t.Fatalf("unexpected current version fields: %+v", list)
	}
	if list["currentBuild"] != wantBuild || list["currentDigest"] != digest1 || list["schemaVersion"] != float64(schemaHead) {
		t.Fatalf("unexpected separated build/digest/schema: %+v", list)
	}
	history := list["history"].([]any)
	if len(history) != 1 {
		t.Fatalf("expected 1 history item for first install, got %d: %+v", len(history), history)
	}
	item := history[0].(map[string]any)
	installID := item["id"].(string)
	if item["recordKind"] != upgrade.RecordKindInstallation ||
		item["eventType"] != upgrade.EventTypeFirstInstall ||
		item["version"] != "2.4.0" ||
		item["productVersion"] != "2.4.0" ||
		item["versionRecorded"] != true ||
		item["versionSource"] != upgrade.VersionSourceInstallation ||
		item["buildVersion"] != wantBuild ||
		item["binaryDigest"] != digest1 ||
		item["schemaVersion"] != float64(schemaHead) ||
		item["message"] != upgrade.DescFirstInstall ||
		item["stage"] != "end" ||
		item["status"] != "success" ||
		item["canConfirm"] != false ||
		item["canClear"] != true {
		t.Fatalf("unexpected first-install v1 history item: %+v", item)
	}

	// 3. GET /api/v1/system/upgrades/{id} is consistent with list and has no executable waiting state or dev jargon.
	detail := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades/"+installID, nil, adminCookies, http.StatusOK)
	info := detail["info"].(map[string]any)
	logs := detail["logs"].([]any)
	if info["id"] != installID ||
		info["recordKind"] != upgrade.RecordKindInstallation ||
		info["eventType"] != upgrade.EventTypeFirstInstall ||
		info["version"] != "2.4.0" ||
		info["productVersion"] != "2.4.0" ||
		info["versionRecorded"] != true ||
		info["versionSource"] != upgrade.VersionSourceInstallation ||
		info["buildVersion"] != wantBuild ||
		info["binaryDigest"] != digest1 ||
		info["binarySha256"] != digest1 ||
		info["schemaVersion"] != float64(schemaHead) ||
		info["description"] != upgrade.DescFirstInstall ||
		info["message"] != upgrade.DescFirstInstall ||
		info["executionStatus"] != "success" ||
		info["stage"] != "end" ||
		info["canConfirm"] != false {
		t.Fatalf("v1 detail mismatch with list: %+v", info)
	}
	if len(logs) != 1 {
		t.Fatalf("expected 1 log entry for installation detail, got %d", len(logs))
	}
	logText := logs[0].(map[string]any)["logText"].(string)
	if !strings.Contains(logText, upgrade.DescFirstInstall) || !strings.Contains(logText, "2.4.0") || !strings.Contains(logText, wantBuild) || !strings.Contains(logText, digest1) {
		t.Fatalf("unexpected install logText: %q", logText)
	}
	if strings.Contains(logText, "Go 服务已启动并连接业务库") || strings.Contains(logText, "Go 服务就绪") {
		t.Fatalf("install logText still contains dev jargon: %q", logText)
	}

	// 4. Legacy /updateLog and /projectLog/{id} stay consistent and preserve legacy fields.
	legacyList := e06DoJSON(t, h, http.MethodGet, upgrade.InstallationAPI+"/updateLog?pageNum=1&pageSize=10", nil, adminCookies, http.StatusOK)
	legacyPage := legacyList["data"].(map[string]any)
	if legacyPage["total"] != float64(1) {
		t.Fatalf("unexpected legacy total: %+v", legacyPage)
	}
	legacyRow := legacyPage["list"].([]any)[0].(map[string]any)
	if legacyRow["id"] != installID || legacyRow["version"] != "2.4.0" || legacyRow["kittingVersion"] != "2.4.0" ||
		legacyRow["buildVersion"] != wantBuild || legacyRow["binarySha256"] != digest1 || legacyRow["description"] != upgrade.DescFirstInstall {
		t.Fatalf("unexpected legacy updateLog row: %+v", legacyRow)
	}
	legacyDetail := e06DoJSON(t, h, http.MethodGet, upgrade.InstallationAPI+"/projectLog/"+installID, nil, adminCookies, http.StatusOK)["data"].(map[string]any)
	legacyInfo := legacyDetail["info"].(map[string]any)
	if legacyInfo["description"] != upgrade.DescFirstInstall || legacyInfo["buildVersion"] != wantBuild || legacyInfo["productVersion"] != "2.4.0" {
		t.Fatalf("unexpected legacy projectLog info: %+v", legacyInfo)
	}

	// 5. Installation history row must reject upgrade execution actions (confirm/retry/cancel).
	e06DoJSON(t, h, http.MethodPost, "/api/v1/system/upgrades/"+installID+"/actions/confirm", map[string]any{}, adminCookies, http.StatusConflict)
	mc := e06DoJSON(t, h, http.MethodPost, upgrade.InstallationAPI+"/manualConfirm", map[string]any{
		"projectId":   installID,
		"stage":       httpx.LegacyUpgradeStageStart,
		"stageStatus": "success",
	}, adminCookies, http.StatusOK)
	if mc["code"] != "5000" {
		t.Fatalf("expected legacy manualConfirm on installation row to fail with code 5000, got %+v", mc)
	}
	rt := e06DoJSON(t, h, http.MethodPost, upgrade.InstallationAPI+"/retry/"+installID, map[string]any{}, adminCookies, http.StatusOK)
	if rt["code"] != "5000" {
		t.Fatalf("expected legacy retry on installation row to fail with code 5000, got %+v", rt)
	}
}

func TestE06UpgradeSuccessFailureCandidateAndRollbackPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	s, err := app.New(ctx, db, app.Options{AdminPassword: e06TestPassword})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	appHandler := s.Handler(nil)
	adminCookies := e06LoginUser(t, appHandler, "admin", e06TestPassword)

	var schemaHead int
	if err := db.QueryRowContext(ctx, `SELECT max(version) FROM store_schema_versions`).Scan(&schemaHead); err != nil {
		t.Fatal(err)
	}

	// Prepare offline candidate 2.5.0.1 and mount service with first install 2.1.0.
	candSrc, rel := e06WriteCandidateSource(t, "2.5.0.1", schemaHead, []byte("#!/bin/sh\necho hiops-v2501\n"))
	digest1 := strings.Repeat("2", 64)
	curVer := "2.1.0"
	curDig := digest1
	svc, h := e06MountCustomService(s, db, candSrc, func() string { return curVer }, func() string { return curDig })

	if err := svc.RecordRunningInstallation(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. Uninstalled candidate alone must NOT pollute currentVersion or history.
	before := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", nil, adminCookies, http.StatusOK)
	if before["currentVersion"] != "2.1.0" || before["candidateAvailable"] != true || before["candidateVersion"] != "2.5.0.1" {
		t.Fatalf("candidate polluted currentVersion: %+v", before)
	}
	if len(before["history"].([]any)) != 1 {
		t.Fatalf("expected only first install in history before starting upgrade, got %+v", before["history"])
	}

	// 2. Start -> confirm -> FAIL upgrade via RunQueuedPlatformUpgrade; failed attempt must NOT become actual installation.
	startedFail := e06DoJSON(t, h, http.MethodPost, "/api/v1/system/upgrades/actions/start", map[string]any{}, adminCookies, http.StatusAccepted)
	failID := startedFail["id"].(string)

	// While waiting, list item & detail expose canConfirm=true, canClear=false, executionStatus=waiting, and DELETE is rejected with 404.
	waitingList := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", nil, adminCookies, http.StatusOK)
	waitingItem := waitingList["history"].([]any)[0].(map[string]any)
	if waitingItem["id"] != failID || waitingItem["canConfirm"] != true || waitingItem["canClear"] != false || waitingItem["buildVersion"] != "" {
		t.Fatalf("unexpected waiting upgrade item: %+v", waitingItem)
	}
	if _, hasFinished := waitingItem["finishedAt"]; hasFinished {
		t.Fatalf("waiting upgrade item must not set finishedAt: %+v", waitingItem)
	}
	waitingDetail := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades/"+failID, nil, adminCookies, http.StatusOK)
	waitingInfo := waitingDetail["info"].(map[string]any)
	if waitingInfo["executionStatus"] != "waiting" || waitingInfo["canConfirm"] != true || waitingInfo["canClear"] != false || waitingInfo["buildVersion"] != "" {
		t.Fatalf("unexpected waiting upgrade detail info: %+v", waitingInfo)
	}
	if runningPage := e06DoJSON(t, h, http.MethodGet, upgrade.InstallationAPI+"/updateLog?status=running", nil, adminCookies, http.StatusOK)["data"].(map[string]any); runningPage["total"] != float64(1) {
		t.Fatalf("expected 1 running legacy upgrade entry, got %+v", runningPage)
	}
	e06DoJSON(t, h, http.MethodDelete, "/api/v1/system/upgrades/"+failID, nil, adminCookies, http.StatusNotFound)

	e06DoJSON(t, h, http.MethodPost, "/api/v1/system/upgrades/"+failID+"/actions/confirm", map[string]any{}, adminCookies, http.StatusAccepted)
	ran, runErr := upgrade.RunQueuedPlatformUpgrade(ctx, db, func(context.Context, upgrade.Release) error {
		return errors.New("synthetic install error")
	})
	if !ran || runErr == nil {
		t.Fatalf("expected failed upgrade run, got ran=%v err=%v", ran, runErr)
	}

	afterFail := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", nil, adminCookies, http.StatusOK)
	if afterFail["currentVersion"] != "2.1.0" || afterFail["currentDigest"] != digest1 {
		t.Fatalf("failed upgrade polluted current installed version: %+v", afterFail)
	}
	failRow := afterFail["history"].([]any)[0].(map[string]any)
	if failRow["id"] != failID || failRow["status"] != "fail" || failRow["buildVersion"] != "" || failRow["canConfirm"] != false || failRow["canClear"] != true {
		t.Fatalf("unexpected failed upgrade row: %+v", failRow)
	}
	if strings.Contains(failRow["message"].(string), "升级到") {
		t.Fatalf("failed upgrade should not claim success description: %+v", failRow)
	}

	// 3. Start -> confirm -> SUCCEED upgrade via RunQueuedPlatformUpgrade.
	// Simulate new binary built without ldflags (curVer="dev") so version MUST be evidenced from upgrade_records!
	startedOK := e06DoJSON(t, h, http.MethodPost, "/api/v1/system/upgrades/actions/start", map[string]any{}, adminCookies, http.StatusAccepted)
	okID := startedOK["id"].(string)
	e06DoJSON(t, h, http.MethodPost, "/api/v1/system/upgrades/"+okID+"/actions/confirm", map[string]any{}, adminCookies, http.StatusAccepted)

	curVer = "dev"
	curDig = rel.BinaryDigest
	ran, runErr = upgrade.RunQueuedPlatformUpgrade(ctx, db, func(installCtx context.Context, r upgrade.Release) error {
		return svc.RecordInstallDigestWithVersion(installCtx, r.BinaryDigest, "")
	})
	if !ran || runErr != nil {
		t.Fatalf("expected successful upgrade run, got ran=%v err=%v", ran, runErr)
	}

	afterOK := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", nil, adminCookies, http.StatusOK)
	wantUpgradeBuild := upgrade.FormatBuildIdentifier(schemaHead, rel.BinaryDigest)
	if afterOK["currentVersion"] != "2.5.0.1" ||
		afterOK["currentVersionRecorded"] != true ||
		afterOK["currentVersionSource"] != upgrade.VersionSourceRelease ||
		afterOK["currentBuild"] != wantUpgradeBuild ||
		afterOK["currentDigest"] != rel.BinaryDigest {
		t.Fatalf("unexpected current fields after successful upgrade: %+v", afterOK)
	}
	// History must have 3 items (ok upgrade, failed upgrade, first install) — linked install row is NOT duplicated!
	histOK := afterOK["history"].([]any)
	if len(histOK) != 3 {
		t.Fatalf("expected 3 history items (no duplicate linked install), got %d: %+v", len(histOK), histOK)
	}
	okRow := histOK[0].(map[string]any)
	if okRow["id"] != okID ||
		okRow["recordKind"] != upgrade.RecordKindUpgrade ||
		okRow["version"] != "2.5.0.1" ||
		okRow["productVersion"] != "2.5.0.1" ||
		okRow["versionRecorded"] != true ||
		okRow["versionSource"] != upgrade.VersionSourceRelease ||
		okRow["buildVersion"] != wantUpgradeBuild ||
		okRow["binaryDigest"] != rel.BinaryDigest ||
		okRow["message"] != "升级到 2.5.0.1" ||
		okRow["canConfirm"] != false ||
		okRow["canClear"] != true {
		t.Fatalf("unexpected successful upgrade row: %+v", okRow)
	}
	// Detail must match list and carry "升级到 2.5.0.1" in both info and final event log.
	okDetail := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades/"+okID, nil, adminCookies, http.StatusOK)
	okInfo := okDetail["info"].(map[string]any)
	okLogs := okDetail["logs"].([]any)
	if okInfo["description"] != "升级到 2.5.0.1" || okInfo["buildVersion"] != wantUpgradeBuild || okInfo["productVersion"] != "2.5.0.1" {
		t.Fatalf("unexpected successful upgrade detail info: %+v", okInfo)
	}
	if len(okLogs) == 0 || okLogs[len(okLogs)-1].(map[string]any)["logText"] != "升级到 2.5.0.1" {
		t.Fatalf("unexpected successful upgrade final log: %+v", okLogs)
	}

	// Verify legacy pre-E06 message "新 Go 进程已就绪并登记实际安装" also normalizes cleanly on read.
	if _, err := db.ExecContext(ctx, `UPDATE upgrade_records SET message = '新 Go 进程已就绪并登记实际安装' WHERE id = $1`, okID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE upgrade_events SET message = '新 Go 进程已就绪并登记实际安装' WHERE upgrade_id = $1 AND status = 'success'`, okID); err != nil {
		t.Fatal(err)
	}
	normDetail := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades/"+okID, nil, adminCookies, http.StatusOK)
	if normDetail["info"].(map[string]any)["description"] != "升级到 2.5.0.1" {
		t.Fatalf("legacy success record message did not normalize: %+v", normDetail["info"])
	}
	normLogs := normDetail["logs"].([]any)
	if normLogs[len(normLogs)-1].(map[string]any)["logText"] != "升级到 2.5.0.1" {
		t.Fatalf("legacy success event logText did not normalize: %+v", normLogs)
	}

	// 4. Rollback to digest1 (2.1.0) records a distinct event and updates currentVersion back to 2.1.0 (not stuck at 2.5.0.1).
	curVer = "2.1.0"
	curDig = digest1
	if err := svc.RecordRunningInstallation(ctx); err != nil {
		t.Fatal(err)
	}
	afterRB1 := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", nil, adminCookies, http.StatusOK)
	if afterRB1["currentVersion"] != "2.1.0" || afterRB1["currentDigest"] != digest1 {
		t.Fatalf("rollback did not update currentVersion back to 2.1.0: %+v", afterRB1)
	}
	rb1Row := afterRB1["history"].([]any)[0].(map[string]any)
	if rb1Row["recordKind"] != upgrade.RecordKindInstallation ||
		rb1Row["eventType"] != upgrade.EventTypeRollback ||
		rb1Row["message"] != "回退到 2.1.0" ||
		rb1Row["productVersion"] != "2.1.0" ||
		rb1Row["canConfirm"] != false {
		t.Fatalf("unexpected rollback-to-2.1.0 row: %+v", rb1Row)
	}

	// 5. Return to previously upgraded image rel.BinaryDigest without ldflags recovers 2.5.0.1 from status='success' release record.
	curVer = "dev"
	curDig = rel.BinaryDigest
	if err := svc.RecordInstallDigest(ctx, rel.BinaryDigest); err != nil {
		t.Fatal(err)
	}
	afterRB2 := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", nil, adminCookies, http.StatusOK)
	if afterRB2["currentVersion"] != "2.5.0.1" || afterRB2["currentVersionSource"] != upgrade.VersionSourceRelease {
		t.Fatalf("return to previously upgraded binary should recover release version 2.5.0.1: %+v", afterRB2)
	}
	rb2Row := afterRB2["history"].([]any)[0].(map[string]any)
	if rb2Row["eventType"] != upgrade.EventTypeRollback || rb2Row["message"] != "回退到 2.5.0.1" || rb2Row["versionSource"] != upgrade.VersionSourceRelease {
		t.Fatalf("unexpected return-to-2.5.0.1 row: %+v", rb2Row)
	}

	// 6. Clearing a linked successful upgrade hides BOTH upgrade_records and its linked installation row.
	var linkedInstallID string
	if err := db.QueryRowContext(ctx, `SELECT installation_id FROM upgrade_records WHERE id = $1`, okID).Scan(&linkedInstallID); err != nil {
		t.Fatal(err)
	}
	// Linked installation ID is not separately addressable on v1 detail or v1 clear.
	e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades/"+linkedInstallID, nil, adminCookies, http.StatusNotFound)
	e06DoJSON(t, h, http.MethodDelete, "/api/v1/system/upgrades/"+linkedInstallID, nil, adminCookies, http.StatusNotFound)

	clearedOK := e06DoJSON(t, h, http.MethodDelete, "/api/v1/system/upgrades/"+okID, nil, adminCookies, http.StatusOK)
	if clearedOK["deleted"] != true {
		t.Fatalf("expected clearing okID to succeed: %+v", clearedOK)
	}
	e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades/"+okID, nil, adminCookies, http.StatusNotFound)
	afterClearOK := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", nil, adminCookies, http.StatusOK)
	for _, raw := range afterClearOK["history"].([]any) {
		m := raw.(map[string]any)
		if m["id"] == okID || m["id"] == linkedInstallID {
			t.Fatalf("cleared upgrade or linked installation leaked back into history: %+v", m)
		}
	}
}

func TestE06HistoricalUnrecoverableRowsNeverBackfilledPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	s, err := app.New(ctx, db, app.Options{AdminPassword: e06TestPassword})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	appHandler := s.Handler(nil)
	adminCookies := e06LoginUser(t, appHandler, "admin", e06TestPassword)

	var schemaHead int
	if err := db.QueryRowContext(ctx, `SELECT max(version) FROM store_schema_versions`).Scan(&schemaHead); err != nil {
		t.Fatal(err)
	}
	var adminID string
	if err := db.QueryRowContext(ctx, `SELECT id FROM iam_users WHERE username = 'admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}

	// Seed two historical unrecoverable rows + a failed upgrade sharing dOld2's digest/schema
	// + a candidate package sharing dOld2's digest.
	dOld1 := "a0b9b3413eec" + strings.Repeat("1", 52)
	candPayload := []byte("#!/bin/sh\necho old-binary-same-bytes\n")
	candSrc, candRel := e06WriteCandidateSource(t, "9.8.7.6", schemaHead, candPayload)
	dOld2 := candRel.BinaryDigest
	dCur := "c0ffee123456" + strings.Repeat("9", 52)

	baseTime := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)
	if _, err := db.ExecContext(ctx, `INSERT INTO upgrade_platform_installs(id, digest, schema_version, build_version, registered)
VALUES ($1, $2, 152, 'Go 152+a0b9b3413eec', $3)`, "hist-old-1", dOld1, baseTime); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO upgrade_platform_installs(id, digest, schema_version, build_version, registered)
VALUES ($1, $2, $3, $4, $5)`, "hist-old-2", dOld2, schemaHead, upgrade.FormatBuildIdentifier(schemaHead, dOld2), baseTime.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Failed upgrade attempt sharing the exact (dOld2, schemaHead) must NEVER be treated as evidenced release version.
	if _, err := db.ExecContext(ctx, `INSERT INTO upgrade_records(id, version, schema_version, bundle_digest, binary_digest, requested_by, status, stage, message, created_at, updated_at, finished_at)
VALUES ('failed-same-digest', '9.8.7.6', $1, $2, $3, $4, 'fail', 'end', '本地安装失败，需检查安装执行器日志', $5, $5, $5)`,
		schemaHead, candRel.BundleDigest, dOld2, adminID, baseTime.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Mount service whose running binary is 4.5.6 (digest dCur != dOld1, dOld2).
	svc, h := e06MountCustomService(s, db, candSrc, func() string { return "4.5.6" }, func() string { return dCur })

	// Before dCur is recorded, latest DB row is hist-old-2 (different digest from running dCur) -> must stay unrecorded!
	beforeCur := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", nil, adminCookies, http.StatusOK)
	if beforeCur["currentVersion"] != "" || beforeCur["currentVersionRecorded"] != false || beforeCur["currentVersionSource"] != upgrade.VersionSourceUnrecorded {
		t.Fatalf("latest unrecoverable row must NOT be backfilled by running 4.5.6, candidate 9.8.7.6, or failed attempt: %+v", beforeCur)
	}

	// Now insert a pre-E06 format row matching the CURRENT running binary (dCur, schemaHead) with raw 'Go <schema>+<dCur12>'.
	if _, err := db.ExecContext(ctx, `INSERT INTO upgrade_platform_installs(id, digest, schema_version, build_version, registered)
VALUES ('hist-cur-runtime', $1, $2, $3, $4)`, dCur, schemaHead, upgrade.FormatBuildIdentifier(schemaHead, dCur), baseTime.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	_ = svc

	list := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", nil, adminCookies, http.StatusOK)
	if list["currentVersion"] != "4.5.6" || list["currentVersionRecorded"] != true || list["currentVersionSource"] != upgrade.VersionSourceRuntime {
		t.Fatalf("matching running binary row should resolve via runtime source: %+v", list)
	}
	byID := map[string]map[string]any{}
	for _, raw := range list["history"].([]any) {
		m := raw.(map[string]any)
		byID[m["id"].(string)] = m
	}

	// Old first install (Go 152+a0b9b3413eec): unrecorded, NEVER backfilled with 4.5.6!
	old1 := byID["hist-old-1"]
	if old1["version"] != upgrade.VersionUnrecordedLabel ||
		old1["productVersion"] != "" ||
		old1["versionRecorded"] != false ||
		old1["versionSource"] != upgrade.VersionSourceUnrecorded ||
		old1["buildVersion"] != "Go 152+a0b9b3413eec" ||
		old1["schemaVersion"] != float64(152) ||
		old1["binaryDigest"] != dOld1 ||
		old1["message"] != upgrade.DescFirstInstall {
		t.Fatalf("historical first install unexpected: %+v", old1)
	}
	old1Detail := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades/hist-old-1", nil, adminCookies, http.StatusOK)
	if old1Detail["info"].(map[string]any)["versionRecorded"] != false ||
		old1Detail["info"].(map[string]any)["buildVersion"] != "Go 152+a0b9b3413eec" ||
		old1Detail["info"].(map[string]any)["description"] != upgrade.DescFirstInstall {
		t.Fatalf("historical first install detail mismatch: %+v", old1Detail)
	}

	// Old second install sharing digest with failed upgrade + candidate: STILL unrecorded!
	old2 := byID["hist-old-2"]
	if old2["version"] != upgrade.VersionUnrecordedLabel ||
		old2["productVersion"] != "" ||
		old2["versionRecorded"] != false ||
		old2["versionSource"] != upgrade.VersionSourceUnrecorded ||
		old2["message"] != "平台程序更新（产品版本未记录）" {
		t.Fatalf("historical second install polluted by failed/candidate/current version: %+v", old2)
	}

	// Current running binary row: resolved cleanly via runtime source!
	cur := byID["hist-cur-runtime"]
	if cur["version"] != "4.5.6" ||
		cur["productVersion"] != "4.5.6" ||
		cur["versionRecorded"] != true ||
		cur["versionSource"] != upgrade.VersionSourceRuntime ||
		cur["message"] != "升级到 4.5.6" {
		t.Fatalf("current running binary row unexpected: %+v", cur)
	}
}

func TestE06PermissionsHiddenRulesAndConcurrencyPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	s, err := app.New(ctx, db, app.Options{
		AdminPassword:  e06TestPassword,
		EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h := s.Handler(nil)
	adminCookies := e06LoginUser(t, h, "admin", e06TestPassword)
	nonAdminCookies := e06CreateNonAdminUser(t, h, adminCookies, "nonadmin_upgrade_e06")

	// Stamp httpx.BuildVersion in this non-parallel test to verify full app.New default wiring.
	origVer := httpx.BuildVersion
	httpx.BuildVersion = "3.1.0"
	t.Cleanup(func() { httpx.BuildVersion = origVer })

	if err := s.UpgradeService().RecordRunningInstallation(ctx); err != nil {
		t.Fatal(err)
	}
	otherDigest := strings.Repeat("b", 64)
	if err := s.UpgradeService().RecordInstallDigestWithVersion(ctx, otherDigest, "3.2.0"); err != nil {
		t.Fatal(err)
	}

	list := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", nil, adminCookies, http.StatusOK)
	hist := list["history"].([]any)
	if len(hist) != 2 {
		t.Fatalf("expected 2 installation history entries, got %d", len(hist))
	}
	secondID := hist[0].(map[string]any)["id"].(string)
	firstID := hist[1].(map[string]any)["id"].(string)
	if hist[1].(map[string]any)["message"] != upgrade.DescFirstInstall || hist[1].(map[string]any)["productVersion"] != "3.1.0" {
		t.Fatalf("expected app.New default BuildVersion 3.1.0 on first install: %+v", hist[1])
	}
	if hist[0].(map[string]any)["message"] != "升级到 3.2.0" || list["currentVersion"] != "3.2.0" {
		t.Fatalf("expected second install 3.2.0 as current: list=%+v item=%+v", list, hist[0])
	}

	// 1. Permissions: unauthenticated -> 401; non-platform-admin -> 403 on v1. Retired routes must remain unavailable to all callers.
	for _, ep := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/system/upgrades"},
		{http.MethodGet, "/api/v1/system/upgrades/" + firstID},
		{http.MethodDelete, "/api/v1/system/upgrades/" + firstID},
		{http.MethodGet, upgrade.InstallationAPI + "/updateLog"},
		{http.MethodGet, upgrade.InstallationAPI + "/projectLog/" + firstID},
		{http.MethodDelete, upgrade.InstallationAPI + "/clear/" + firstID},
	} {
		if strings.HasPrefix(ep.path, upgrade.InstallationAPI) {
			for _, cookies := range [][]*http.Cookie{nil, nonAdminCookies, adminCookies} {
				req := httptest.NewRequest(ep.method, ep.path, nil)
				if cookies != nil {
					e06AttachAuth(req, cookies)
				}
				result := httptest.NewRecorder()
				h.ServeHTTP(result, req)
				if result.Code != http.StatusNotFound {
					t.Fatalf("retired %s %s: %d", ep.method, ep.path, result.Code)
				}
			}
			continue
		}
		reqUnauth := httptest.NewRequest(ep.method, ep.path, nil)
		recUnauth := httptest.NewRecorder()
		h.ServeHTTP(recUnauth, reqUnauth)
		if recUnauth.Code != http.StatusUnauthorized {
			t.Fatalf("unauth %s %s: got %d want 401", ep.method, ep.path, recUnauth.Code)
		}

		reqForbid := httptest.NewRequest(ep.method, ep.path, nil)
		e06AttachAuth(reqForbid, nonAdminCookies)
		recForbid := httptest.NewRecorder()
		h.ServeHTTP(recForbid, reqForbid)
		if recForbid.Code != http.StatusForbidden {
			t.Fatalf("non-admin %s %s: got %d want 403 body=%s", ep.method, ep.path, recForbid.Code, recForbid.Body.String())
		}
		if strings.Contains(recForbid.Body.String(), "CSRF") {
			t.Fatalf("non-admin %s %s failed on CSRF instead of RBAC: %s", ep.method, ep.path, recForbid.Body.String())
		}
	}

	// 2. Hidden record rule: hiding first install removes it from v1 & legacy list/detail,
	// does NOT promote second install to "平台首次安装", and keeps currentVersion intact.
	cleared := e06DoJSON(t, h, http.MethodDelete, "/api/v1/system/upgrades/"+firstID, nil, adminCookies, http.StatusOK)
	if cleared["deleted"] != true || cleared["id"] != firstID {
		t.Fatalf("unexpected delete response: %+v", cleared)
	}
	e06DoJSON(t, h, http.MethodDelete, "/api/v1/system/upgrades/"+firstID, nil, adminCookies, http.StatusNotFound)
	e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades/"+firstID, nil, adminCookies, http.StatusNotFound)
	retired := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, upgrade.InstallationAPI+"/projectLog/"+firstID, nil)
	e06AttachAuth(req, adminCookies)
	h.ServeHTTP(retired, req)
	if retired.Code != http.StatusNotFound {
		t.Fatalf("hidden history leaked via retired path: %d", retired.Code)
	}
	afterHide := e06DoJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", nil, adminCookies, http.StatusOK)
	if afterHide["currentVersion"] != "3.2.0" || afterHide["currentDigest"] != otherDigest {
		t.Fatalf("hiding first install changed current version: %+v", afterHide)
	}
	afterHist := afterHide["history"].([]any)
	if len(afterHist) != 1 || afterHist[0].(map[string]any)["id"] != secondID {
		t.Fatalf("expected only second install remaining, got %+v", afterHist)
	}
	if afterHist[0].(map[string]any)["message"] == upgrade.DescFirstInstall || afterHist[0].(map[string]any)["eventType"] == upgrade.EventTypeFirstInstall {
		t.Fatalf("hiding first install must NOT promote second install to first_install: %+v", afterHist[0])
	}

	// 3. Concurrency under -race: simultaneous reads & idempotent writes produce zero errors.
	var wg sync.WaitGroup
	errCh := make(chan error, 24)
	for i := range 6 {
		wg.Add(4)
		go func() {
			defer wg.Done()
			errCh <- s.UpgradeService().RecordInstallDigestWithVersion(ctx, otherDigest, "3.2.0")
		}()
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/system/upgrades", nil)
			for _, c := range adminCookies {
				req.AddCookie(c)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				errCh <- errors.New("concurrent v1 list failed: " + rec.Body.String())
			}
		}()
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/system/upgrades/"+secondID, nil)
			for _, c := range adminCookies {
				req.AddCookie(c)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				errCh <- errors.New("concurrent v1 detail failed: " + rec.Body.String())
			}
		}()
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/system/upgrades?pageNum=1&pageSize=10", nil)
			for _, c := range adminCookies {
				req.AddCookie(c)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				errCh <- errors.New("concurrent paginated history failed: " + rec.Body.String())
			}
			_ = idx
		}(i)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		if e != nil {
			t.Fatalf("concurrent execution failed: %v", e)
		}
	}
}
