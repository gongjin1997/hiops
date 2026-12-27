package app_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
)

// 环境打开“维护只读”后，逐个接口核对：写操作一律 409，查看和停止、核对正在跑的执行照常。
func TestMaintenanceReadOnlyCoversEveryRoute(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	maintenance := func(on bool) {
		t.Helper()
		var current systemEnvironmentView
		identityRequest(t, h, "GET", testSystemEnvironments+"/main", nil, admin, 200, &current)
		identityRequest(t, h, "PATCH", testSystemEnvironments+"/main", map[string]any{"maintenanceReadOnly": on, "revision": current.Revision}, admin, 200, &current)
		if current.MaintenanceReadOnly != on {
			t.Fatalf("maintenance switch: %+v", current)
		}
	}
	call := func(method, path string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(admin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var reply struct {
			Error struct{ Code string } `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &reply)
		return rec.Code, reply.Error.Code
	}
	writes := func(spec httpx.RouteSpec) bool {
		level, _ := perm.RequiredLevel(slices.Concat([]string{spec.Permission}, spec.AnyOf)...)
		return spec.Scope == httpx.ScopeEnvironment && spec.Method != http.MethodGet && level >= perm.LevelOperate
	}

	maintenance(true)
	refused, allowed := 0, 0
	for _, spec := range s.RegisteredAPIRoutes() {
		if !writes(spec) {
			continue
		}
		path := testNativeAPI + substituteMatrixPath(spec.Pattern)
		if !slices.Contains(spec.DuringMaintenance, "*") {
			refused++
			if status, code := call(spec.Method, path); status != http.StatusConflict || code != httpx.ErrCodeEnvironmentMaintenance {
				t.Errorf("%s %s: %d %s", spec.Method, spec.Pattern, status, code)
			}
		}
		for _, action := range spec.DuringMaintenance {
			allowed++
			pattern := strings.Replace(spec.Pattern, "{action}", action, 1)
			if _, code := call(spec.Method, testNativeAPI+substituteMatrixPath(pattern)); code == httpx.ErrCodeEnvironmentMaintenance {
				t.Errorf("%s %s is refused during maintenance", spec.Method, pattern)
			}
		}
	}
	if refused < 100 || allowed < 10 {
		t.Fatalf("checked %d refused and %d allowed routes", refused, allowed)
	}
	identityRequest(t, h, "GET", testNativeAPI+"/environments/main/overview", nil, admin, 200, nil)
	var list []environmentView
	identityRequest(t, h, "GET", testNativeAPI+"/environments", nil, admin, 200, &list)
	if len(list) != 1 || !list[0].MaintenanceReadOnly {
		t.Fatalf("environment list does not show the maintenance: %+v", list)
	}

	maintenance(false)
	identityRequest(t, h, "PUT", testNativeAPI+"/environments/main/applications/orders", map[string]any{"name": "订单"}, admin, 200, nil)
}
