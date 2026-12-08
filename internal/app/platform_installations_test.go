package app

import (
	"context"
	"hiops/internal/store"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestInstalledBinaryHistoryAndPublishedPage(t *testing.T) {
	ctx := context.Background()
	db := environmentTestDB(t)
	s, e := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if e != nil {
		t.Fatal(e)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	user := grantProjectionUser(t, h, admin, "main", "release-viewer", "viewer")
	viewer := loginProjectionUser(t, h, user.Username)
	if e = s.RecordRunningInstallation(ctx); e != nil {
		t.Fatal(e)
	}
	var actual string
	if e = db.QueryRow("SELECT digest FROM " + store.LegacyTablePrefix + "platform_installs").Scan(&actual); e != nil || len(actual) != 64 {
		t.Fatal(actual, e)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for range 3 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- s.recordInstallDigest(ctx, actual) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	other := strings.Repeat("a", 64)
	if e = s.recordInstallDigest(ctx, other); e != nil {
		t.Fatal(e)
	}
	if e = s.recordInstallDigest(ctx, actual); e != nil {
		t.Fatal(e)
	}
	get := func(method, path string, cookie *http.Cookie, status int) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, method, installationAPI+path, nil, cookie, status, &out)
		return out
	}
	res := get("GET", "/updateLog?pageNum=1&pageSize=2", admin, 200)
	page := res["data"].(map[string]any)
	if page["total"] != float64(3) || page["totalPage"] != float64(2) {
		t.Fatal(page)
	}
	rows := page["list"].([]any)
	latest := rows[0].(map[string]any)
	prior := rows[1].(map[string]any)
	if latest["binarySha256"] != actual || prior["binarySha256"] != other {
		t.Fatal("actual installed images not ordered")
	}
	id := prior["id"].(string)
	if v := get("GET", "/projectLog/"+id, admin, 200)["data"].(map[string]any); len(v["logs"].([]any)) != 1 || !strings.Contains(v["logs"].([]any)[0].(map[string]any)["logText"].(string), other) {
		t.Fatal(v)
	}
	for _, path := range []string{"/serviceList", "/getDeoloyServiceList/" + id} {
		list := get("GET", path, admin, 200)["data"].([]any)
		if len(list) != 1 || list[0].(map[string]any)["healthyUrl"] != "/readyz" {
			t.Fatal(list)
		}
	}
	get("DELETE", "/clear/"+id, viewer, 403)
	if out := get("DELETE", "/clear/"+id, admin, 200); out["code"] != "200" {
		t.Fatal(out)
	}
	if out := get("GET", "/projectLog/"+id, admin, 200); out["code"] == "200" {
		t.Fatal(out)
	}
	if out := get("GET", "/updateLog?status=failed", admin, 200); out["data"].(map[string]any)["total"] != float64(0) {
		t.Fatal(out)
	}
	if out := get("GET", "/updateLog", admin, 200); out["data"].(map[string]any)["total"] != float64(2) {
		t.Fatal(out)
	}
}
