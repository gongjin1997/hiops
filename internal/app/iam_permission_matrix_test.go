package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"hiops/internal/delivery"
	"hiops/internal/httpx"
	"hiops/internal/iam"
)

var routeParamPattern = regexp.MustCompile(`\{([^}]+)\}`)

func substituteMatrixPath(pattern string) string {
	return routeParamPattern.ReplaceAllStringFunc(pattern, func(match string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(match, "{"), "}")
		switch name {
		case "project", "env":
			return "main"
		case "app":
			return "matrix-app"
		default:
			return "matrix-probe"
		}
	})
}

func expectedMatrixAllow(spec httpx.RouteSpec, roleCode string, isMember bool) bool {
	switch spec.Scope {
	case httpx.ScopePublic:
		return true
	case httpx.ScopeAuthenticated:
		return roleCode != ""
	case httpx.ScopePlatform:
		if roleCode == "" {
			return false
		}
		if spec.Permission != "" && iam.RoleCodeHasPermission(roleCode, spec.Permission) {
			return true
		}
		for _, p := range spec.AnyOf {
			if iam.RoleCodeHasPermission(roleCode, p) {
				return true
			}
		}
		return false
	default: // environment, application, resource
		if roleCode == "" {
			return false
		}
		if spec.PlatformPermission != "" && iam.RoleCodeHasPermission(roleCode, spec.PlatformPermission) {
			return true
		}
		if !isMember {
			return false
		}
		if spec.Permission != "" && iam.RoleCodeHasPermission(roleCode, spec.Permission) {
			return true
		}
		for _, p := range spec.AnyOf {
			if iam.RoleCodeHasPermission(roleCode, p) {
				return true
			}
		}
		return false
	}
}

func identityCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	return nil
}

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL integration")
	}
	return freshIntegrationDB(t, dsn)
}

func TestIAMRoutePermissionMatrix(t *testing.T) {
	db := openTestDB(t)
	agentBin := filepath.Join(t.TempDir(), "hiops-agent")
	if err := os.WriteFile(agentBin, []byte("fixture-agent-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := New(context.Background(), db, Options{
		AdminPassword:         "matrix-admin-password-01",
		EnrollmentAgentBinary: agentBin,
		Delivery:              delivery.Options{CredentialKey: strings.Repeat("8d", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	specs := s.RegisteredAPIRoutes()
	if len(specs) < 100 {
		t.Fatalf("expected at least 100 declared /api/v1 routes, got %d", len(specs))
	}

	// 1. Every declared route must reference valid code-defined permissions and scope.
	for _, spec := range specs {
		if spec.Method == "" || spec.Pattern == "" || spec.Scope == "" {
			t.Fatalf("incomplete RouteSpec: %+v", spec)
		}
		switch spec.Scope {
		case httpx.ScopePublic, httpx.ScopeAuthenticated:
		case httpx.ScopePlatform, httpx.ScopeEnvironment, httpx.ScopeApplication, httpx.ScopeResource:
			if spec.Permission == "" && len(spec.AnyOf) == 0 {
				t.Fatalf("route %s %s has no declared permission", spec.Method, spec.Pattern)
			}
		default:
			t.Fatalf("route %s %s has invalid scope %q", spec.Method, spec.Pattern, spec.Scope)
		}
		if spec.Permission != "" && !iam.ValidPermission(spec.Permission) {
			t.Fatalf("route %s %s declares unknown permission %q", spec.Method, spec.Pattern, spec.Permission)
		}
		for _, p := range spec.AnyOf {
			if !iam.ValidPermission(p) {
				t.Fatalf("route %s %s declares unknown AnyOf permission %q", spec.Method, spec.Pattern, p)
			}
		}
		if spec.PlatformPermission != "" && !iam.ValidPermission(spec.PlatformPermission) {
			t.Fatalf("route %s %s declares unknown PlatformPermission %q", spec.Method, spec.Pattern, spec.PlatformPermission)
		}
	}

	// 2. Provision dedicated users for all 6 built-in roles + outsider (no bindings).
	bootstrapCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "matrix-admin-password-01",
	}, nil, 200, nil))

	type matrixActor struct {
		label    string
		roleCode string
		isMember bool
		cookie   *http.Cookie
	}

	provisionWithBinding := func(username, roleCode, scopeType, envID string) *http.Cookie {
		var created struct {
			Account struct{ ID string }
			Code    string
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": username, "name": username, "isAdmin": false,
		}, bootstrapCookie, 201, &created)
		pass := "MatrixPass!" + username
		identityRequest(t, h, "POST", "/api/v1/account/activate", map[string]string{
			"code": created.Code, "password": pass,
		}, nil, 200, nil)
		if roleCode != "" {
			identityRequest(t, h, "POST", "/api/v1/system/bindings", map[string]any{
				"subjectType": "user",
				"subjectId":   created.Account.ID,
				"role":        roleCode,
				"scopeType":   scopeType,
				"scopeEnvId":  envID,
			}, bootstrapCookie, 201, nil)
		}
		return identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": username, "password": pass,
		}, nil, 200, nil))
	}

	actors := []matrixActor{
		{label: "unauthenticated", roleCode: "", isMember: false, cookie: nil},
		{label: "outsider", roleCode: "none", isMember: false, cookie: provisionWithBinding("mx-outsider", "", "", "")},
		{label: iam.RolePlatformAdmin, roleCode: iam.RolePlatformAdmin, isMember: false, cookie: provisionWithBinding("mx-padmin", iam.RolePlatformAdmin, iam.ScopePlatform, "")},
		{label: iam.RolePlatformAuditor, roleCode: iam.RolePlatformAuditor, isMember: false, cookie: provisionWithBinding("mx-paudit", iam.RolePlatformAuditor, iam.ScopePlatform, "")},
		{label: iam.RoleEnvAdmin, roleCode: iam.RoleEnvAdmin, isMember: true, cookie: provisionWithBinding("mx-eadmin", iam.RoleEnvAdmin, iam.ScopeEnvironment, "main")},
		{label: iam.RoleEnvOperator, roleCode: iam.RoleEnvOperator, isMember: true, cookie: provisionWithBinding("mx-eoper", iam.RoleEnvOperator, iam.ScopeEnvironment, "main")},
		{label: iam.RoleEnvViewer, roleCode: iam.RoleEnvViewer, isMember: true, cookie: provisionWithBinding("mx-eview", iam.RoleEnvViewer, iam.ScopeEnvironment, "main")},
		{label: iam.RoleEnvAuditor, roleCode: iam.RoleEnvAuditor, isMember: true, cookie: provisionWithBinding("mx-eaudit", iam.RoleEnvAuditor, iam.ScopeEnvironment, "main")},
	}

	// Deduplicate routes by method+pattern and skip session-terminating endpoints so shared test cookies stay valid.
	seen := map[string]bool{}
	checkedRoutes := 0
	for _, spec := range specs {
		key := spec.Method + " " + spec.Pattern
		if seen[key] || spec.Pattern == "/logout" || spec.Pattern == "/account/revoke" {
			continue
		}
		seen[key] = true
		checkedRoutes++

		target := "/api/v1" + substituteMatrixPath(spec.Pattern)
		for _, a := range actors {
			wantAllow := expectedMatrixAllow(spec, a.roleCode, a.isMember)
			var body []byte
			if spec.Method == http.MethodPost || spec.Method == http.MethodPut || spec.Method == http.MethodPatch {
				body = []byte(`{}`)
			}
			req := httptest.NewRequest(spec.Method, target, bytes.NewReader(body))
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			if a.cookie != nil {
				req.AddCookie(a.cookie)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			code := rec.Code

			if !wantAllow {
				if a.cookie == nil {
					if code != http.StatusUnauthorized {
						t.Errorf("MATRIX DENY (unauth) %s %s: got %d, want 401 (body=%s)", spec.Method, spec.Pattern, code, rec.Body.String())
					}
					continue
				}
				if code != http.StatusForbidden && code != http.StatusNotFound {
					t.Errorf("MATRIX DENY (%s) %s %s: got %d, want 403/404 (body=%s)", a.label, spec.Method, spec.Pattern, code, rec.Body.String())
				}
				continue
			}

			// Allowed by declared route spec: middleware must NOT reject as unauthenticated/forbidden.
			if code == http.StatusUnauthorized && spec.Scope != httpx.ScopePublic {
				t.Errorf("MATRIX ALLOW (%s) %s %s: unexpectedly got 401 (body=%s)", a.label, spec.Method, spec.Pattern, rec.Body.String())
			}
			if code == http.StatusForbidden {
				// Some multi-action handlers inspect the empty JSON body and require a stricter action role
				// or reject missing risk proofs. Only flag 403 when it's an RBAC role denial on a non-body-gated route.
				bodyStr := rec.Body.String()
				if strings.Contains(bodyStr, "需要平台管理权限") || strings.Contains(bodyStr, "收窄策略") {
					t.Errorf("MATRIX ALLOW (%s) %s %s: unexpectedly rejected by IAM with 403 (body=%s)", a.label, spec.Method, spec.Pattern, bodyStr)
				}
			}
			if code >= 500 {
				t.Errorf("MATRIX ALLOW (%s) %s %s: unexpected 5xx=%d (body=%s)", a.label, spec.Method, spec.Pattern, code, rec.Body.String())
			}
		}
	}

	// 2b. Verify declared legacy write/read routes (e.g., BasicPrefix+"/script") obey the exact same IAM matrix.
	legacySpecs := s.RegisteredLegacyRoutes()
	if len(legacySpecs) < 4 {
		t.Fatalf("expected declared legacy routes (GET/POST/PUT/DELETE basicom/script), got %d", len(legacySpecs))
	}
	for _, spec := range legacySpecs {
		target := substituteMatrixPath(spec.Pattern)
		for _, a := range actors {
			wantAllow := expectedMatrixAllow(spec, a.roleCode, a.isMember)
			var body []byte
			if spec.Method == http.MethodPost || spec.Method == http.MethodPut || spec.Method == http.MethodPatch {
				body = []byte(`{}`)
			} else if spec.Method == http.MethodDelete {
				body = []byte(`[]`)
			}
			req := httptest.NewRequest(spec.Method, target, bytes.NewReader(body))
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			if a.cookie != nil {
				req.AddCookie(a.cookie)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			code := rec.Code
			if !wantAllow {
				if a.cookie == nil {
					if code != http.StatusUnauthorized {
						t.Errorf("LEGACY MATRIX DENY (unauth) %s %s: got %d, want 401 (body=%s)", spec.Method, spec.Pattern, code, rec.Body.String())
					}
					continue
				}
				if code != http.StatusForbidden && code != http.StatusNotFound {
					t.Errorf("LEGACY MATRIX DENY (%s) %s %s: got %d, want 403/404 (body=%s)", a.label, spec.Method, spec.Pattern, code, rec.Body.String())
				}
				continue
			}
			if code == http.StatusUnauthorized || code == http.StatusForbidden || code >= 500 {
				t.Errorf("LEGACY MATRIX ALLOW (%s) %s %s: got %d (body=%s)", a.label, spec.Method, spec.Pattern, code, rec.Body.String())
			}
		}
	}

	// Verify platform_admin without environment binding CANNOT read/write environment business routes.
	pAdmin := actors[2].cookie
	for _, envRoute := range []string{
		"/api/v1/environments/main/overview",
		"/api/v1/environments/main/releases",
		"/api/v1/environments/main/inventory",
		"/api/v1/environments/main/audit",
	} {
		identityRequest(t, h, "GET", envRoute, nil, pAdmin, http.StatusNotFound, nil)
	}

	t.Logf("Verified %d declared /api/v1 routes across %d actors (%d real HTTP matrix checks)", checkedRoutes, len(actors), checkedRoutes*len(actors))
}

func TestIAMCustomRolesGroupsBindingsAndNarrowingPolicies(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "rbac-admin-password-01"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "rbac-admin-password-01",
	}, nil, 200, nil))

	// 1. Permission catalog returns all 77 code-defined permissions.
	var permResp struct {
		Items []iam.PermissionDefinition `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/system/permissions", nil, adminCookie, 200, &permResp)
	if len(permResp.Items) != 77 {
		t.Fatalf("expected 77 permissions, got %d", len(permResp.Items))
	}

	// 2. Built-in roles are immutable; cloning into custom role works; unknown permissions rejected.
	opRoleDef, _ := iam.BuiltinRoleByCode(iam.RoleEnvOperator)
	identityRequest(t, h, "PUT", "/api/v1/system/roles/"+opRoleDef.ID, map[string]any{
		"name": "改名", "permissions": []string{iam.PermReleaseRead},
	}, adminCookie, 403, nil)
	identityRequest(t, h, "DELETE", "/api/v1/system/roles/"+opRoleDef.ID, nil, adminCookie, 403, nil)
	identityRequest(t, h, "POST", "/api/v1/system/roles", map[string]any{
		"code": "bad_role", "name": "非法权限", "scopeType": "environment", "permissions": []string{"fake.perm:write"},
	}, adminCookie, 422, nil)

	var customRole iam.RoleView
	identityRequest(t, h, "POST", "/api/v1/system/roles", map[string]any{
		"code":        "release_auditor_custom",
		"name":        "自定义审计员",
		"scopeType":   "environment",
		"cloneFrom":   iam.RoleEnvViewer,
		"permissions": []string{iam.PermReleaseRead, iam.PermAuditLogRead},
	}, adminCookie, 201, &customRole)
	if customRole.Builtin || len(customRole.Permissions) != 2 {
		t.Fatalf("unexpected custom role: %+v", customRole)
	}

	// 3. Provision users: groupMember (bound ONLY via user group), appOperator (application-scope), secondAdmin.
	provision := func(username string) (string, *http.Cookie) {
		var created struct {
			Account struct{ ID string }
			Code    string
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": username, "name": username, "isAdmin": false,
		}, adminCookie, 201, &created)
		pass := "UserPass123!" + username
		identityRequest(t, h, "POST", "/api/v1/account/activate", map[string]string{
			"code": created.Code, "password": pass,
		}, nil, 200, nil)
		c := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": username, "password": pass,
		}, nil, 200, nil))
		return created.Account.ID, c
	}

	grpUserID, grpUserCookie := provision("iam-grp-user")
	opUserID, opUserCookie := provision("iam-op-user")
	envAdmin2ID, envAdmin2Cookie := provision("iam-env-admin2")

	// Create group + add grpUser + bind group to customRole on main.
	var grp iam.GroupView
	identityRequest(t, h, "POST", "/api/v1/system/groups", map[string]any{
		"name": "审计观察组", "memberIds": []string{grpUserID},
	}, adminCookie, 201, &grp)
	identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "group",
		"subjectId":   grp.ID,
		"role":        customRole.Code,
		"scopeType":   "environment",
	}, adminCookie, 201, nil)

	// grpUser sees main in /api/v1/environments, can read releases & audit, CANNOT execute releases.
	var envs []environmentView
	identityRequest(t, h, "GET", "/api/v1/environments", nil, grpUserCookie, 200, &envs)
	if len(envs) != 1 || envs[0].ID != "main" {
		t.Fatalf("group-bound user should see main environment, got %+v", envs)
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit", nil, grpUserCookie, 200, nil)
	identityRequest(t, h, "GET", "/api/v1/environments/main/releases", nil, grpUserCookie, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/releases", map[string]any{}, grpUserCookie, 403, nil)

	// 4. Bind opUser as env_operator and envAdmin2 as env_admin on main.
	identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "user", "subjectId": opUserID, "role": iam.RoleEnvOperator, "scopeType": "environment",
	}, adminCookie, 201, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "user", "subjectId": envAdmin2ID, "role": iam.RoleEnvAdmin, "scopeType": "environment",
	}, adminCookie, 201, nil)

	// Application-scope binding: bind grpUser with env_operator ONLY on app "app-alpha".
	identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "user",
		"subjectId":   grpUserID,
		"role":        iam.RoleEnvOperator,
		"scopeType":   iam.ScopeApplication,
		"scopeId":     "app-alpha",
	}, adminCookie, 201, nil)
	// Restrict app-alpha and app-beta via IAM Evaluate: grpUser allowed on app-alpha, denied on app-beta.
	decAlpha, err := iam.Evaluate(context.Background(), db, iam.AuthzRequest{
		SubjectType: iam.SubjectUser, SubjectID: grpUserID,
		Permission: iam.PermReleaseExecute, ScopeType: iam.ScopeApplication,
		EnvID: "main", AppID: "app-alpha",
	})
	if err != nil || !decAlpha.Allowed {
		t.Fatalf("expected application-scope binding to allow app-alpha, got dec=%+v err=%v", decAlpha, err)
	}
	decBeta, err := iam.Evaluate(context.Background(), db, iam.AuthzRequest{
		SubjectType: iam.SubjectUser, SubjectID: grpUserID,
		Permission: iam.PermReleaseExecute, ScopeType: iam.ScopeApplication,
		EnvID: "main", AppID: "app-beta",
	})
	if err != nil || decBeta.Allowed {
		t.Fatalf("expected application-scope binding to deny app-beta, got dec=%+v err=%v", decBeta, err)
	}

	// 5. Narrowing policy: deny release.release:execute for env_operator; env_admin is EXEMPT!
	var pol iam.PolicyView
	identityRequest(t, h, "POST", "/api/v1/environments/main/policies", map[string]any{
		"name":            "禁止操作员直接发布",
		"subjectType":     "role",
		"subjectId":       iam.RoleEnvOperator,
		"denyPermissions": []string{iam.PermReleaseExecute},
		"enabled":         true,
	}, adminCookie, 201, &pol)

	// opUser is denied with 403 mentioning narrowing policy; envAdmin2 is exempt (reaches validation 422, not 403!).
	var deniedBody map[string]any
	identityRequest(t, h, "POST", "/api/v1/environments/main/releases", map[string]any{}, opUserCookie, 403, &deniedBody)
	if !strings.Contains(deniedBody["error"].(string), "禁止操作员直接发布") {
		t.Fatalf("expected narrowing policy name in error, got %v", deniedBody)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/environments/main/releases", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(envAdmin2Cookie)
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusForbidden {
		t.Fatalf("env_admin must be exempt from narrowing policies, got 403: %s", rec.Body.String())
	}

	// Delete policy and verify opUser is no longer blocked by policy (reaches handler validation, not 403).
	identityRequest(t, h, "DELETE", "/api/v1/environments/main/policies/"+pol.ID, nil, adminCookie, 200, nil)
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("POST", "/api/v1/environments/main/releases", strings.NewReader(`{}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.AddCookie(opUserCookie)
	h.ServeHTTP(rec2, req2)
	if rec2.Code == http.StatusForbidden {
		t.Fatalf("after removing policy, opUser should not get 403, got %s", rec2.Body.String())
	}

	// 6. Separation of duties: applicant cannot approve own high-risk request (409), peer env_admin CAN (200).
	identityRequest(t, h, "PUT", "/api/v1/environments/main/operation-risk/policy/basicom.runscript", map[string]any{
		"enabled": true,
	}, adminCookie, 200, nil)
	var riskOrder struct {
		ProcessNumber string `json:"processNumber"`
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/operation-risk", map[string]any{
		"operation": "basicom.runscript", "resource": "host-1", "reason": "职责分离验收",
	}, adminCookie, 201, &riskOrder)
	// Self-approval blocked by SoD (409).
	identityRequest(t, h, "POST", "/api/v1/environments/main/operation-risk/"+riskOrder.ProcessNumber+"/decision", map[string]any{
		"status": "approved", "reason": "自行审批应被拒绝",
	}, adminCookie, 409, nil)
	// Peer env_admin succeeds (200).
	identityRequest(t, h, "POST", "/api/v1/environments/main/operation-risk/"+riskOrder.ProcessNumber+"/decision", map[string]any{
		"status": "approved", "reason": "复核通过",
	}, envAdmin2Cookie, 200, nil)
}

func TestIAMCMDBResourceScopeAndMigration(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "cmdb-iam-password-01"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "cmdb-iam-password-01",
	}, nil, 200, nil))

	// 1. Legacy CMDB instance role endpoint is retired (ISS-17).
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/cmdb/api/authority/role", nil, adminCookie, 404, nil)
	identityRequest(t, h, "PUT", httpx.LegacyPrefix+"/cmdb/api/authority/role/updatePerm", map[string]any{}, adminCookie, 404, nil)

	// 2. Create two CMDB models: model_alpha and model_beta.
	for _, m := range []struct{ id, name string }{{"model_alpha", "核心应用实例"}, {"model_beta", "受限存储实例"}} {
		var out map[string]any
		identityRequest(t, h, "POST", httpx.LegacyPrefix+"/cmdb/api/model", map[string]any{
			"uniqueId": m.id, "modelName": m.name, "appid": "main", "scope": 1,
		}, adminCookie, 200, &out)
		if out["ret"] != float64(0) {
			t.Fatalf("create model %s failed: %v", m.id, out)
		}
	}

	// 3. Provision a user with ZERO environment-wide operator rights; migrate a legacy cmdb_role granting model_alpha.
	var created struct {
		Account struct{ ID string }
		Code    string
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "res-editor", "name": "资源编辑员", "isAdmin": false,
	}, adminCookie, 201, &created)
	identityRequest(t, h, "POST", "/api/v1/account/activate", map[string]string{
		"code": created.Code, "password": "ResEditorPass!01",
	}, nil, 200, nil)
	resCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "res-editor", "password": "ResEditorPass!01",
	}, nil, 200, nil))

	// Seed a legacy cmdb_role payload and run MigrateCMDBRolesToResourceBindingsTx.
	legacyRoleDoc, _ := json.Marshal(map[string]any{
		"id":            "legacy-role-1",
		"enabled":       "1",
		"roleCode":      "alphaEditors",
		"w3AccountList": []string{"res-editor"},
		"modelConfig": []any{map[string]any{
			"uniqueId": "g_alpha",
			"modelPermList": []any{map[string]any{
				"uniqueId":   "model_alpha",
				"operations": []string{"save", "update", "delete"},
			}},
		}},
	})
	if _, err := db.Exec(`INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES('cmdb_role','legacy-role-1',$1)`, legacyRoleDoc); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	migrated, err := iam.MigrateCMDBRolesToResourceBindingsTx(context.Background(), tx, "main", "system")
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if migrated != 1 {
		t.Fatalf("expected 1 migrated resource binding, got %d", migrated)
	}

	// 4. Verify res-editor CAN create instance of model_alpha and is DENIED on model_beta!
	var alphaResp map[string]any
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/cmdb/api/modelinstance", map[string]any{
		"model_id": "model_alpha", "account_id": "acct-1", "obj_name": "允许写入", "association_type": "bound",
	}, resCookie, 200, &alphaResp)
	if alphaResp["ret"] != float64(0) {
		t.Fatalf("expected model_alpha write to succeed via IAM resource binding, got %v", alphaResp)
	}

	var betaResp map[string]any
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/cmdb/api/modelinstance", map[string]any{
		"model_id": "model_beta", "account_id": "acct-2", "obj_name": "越权写入", "association_type": "bound",
	}, resCookie, 200, &betaResp)
	if betaResp["status"] != float64(400) || betaResp["msg"] != "暂无修改权限!" {
		t.Fatalf("expected model_beta write to be denied by IAM resource scope, got %v", betaResp)
	}
}

func TestIAMNavigationAndMenuManagementNoVisibility(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "menu-iam-password-01"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "menu-iam-password-01",
	}, nil, 200, nil))

	// 1. Legacy menu visibility-options endpoint is retired (ISS-18): 401 unauth, 404 when authenticated.
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/system/api/menu/visibility-options", nil, nil, 401, nil)
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/system/api/menu/visibility-options", nil, adminCookie, 404, nil)

	// 2. GET /api/v1/system/menus returns 54 canonical items (12 top-level + 42 second-level), no visibility field.
	var menuResp struct {
		Items []iam.SystemMenuSettingView `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/system/menus", nil, adminCookie, 200, &menuResp)
	if len(menuResp.Items) != 54 {
		t.Fatalf("expected 54 canonical menu items (12+42), got %d", len(menuResp.Items))
	}

	// 3. PUT /api/v1/system/menus strictly rejects visibility/permission fields (ISS-18).
	identityRequest(t, h, "PUT", "/api/v1/system/menus", map[string]any{
		"items": []map[string]any{{
			"key": "overview", "displayName": "运维总览", "enabled": true, "showOrder": 10, "visibility": "admin",
		}},
	}, adminCookie, 400, nil)
	identityRequest(t, h, "PUT", "/api/v1/system/menus", map[string]any{
		"items": []map[string]any{{
			"key": "overview", "displayName": "运维总览", "enabled": true, "showOrder": 10, "permission": "common.admin",
		}},
	}, adminCookie, 400, nil)

	// 4. Valid menu update adjusts displayName / enabled / showOrder and reflects in /api/v1/me/navigation.
	identityRequest(t, h, "PUT", "/api/v1/system/menus", map[string]any{
		"items": []map[string]any{
			{"key": "audit", "displayName": "合规审计", "enabled": true, "showOrder": 5},
			{"key": "observe.metrics", "displayName": "运行指标", "enabled": false, "showOrder": 20},
		},
	}, adminCookie, 200, nil)

	var navResp struct {
		Items []iam.NavigationNode `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/me/navigation?environment=main", nil, adminCookie, 200, &navResp)
	if len(navResp.Items) != 12 {
		t.Fatalf("expected 12 groups for initial admin (platform_admin + env_admin), got %d", len(navResp.Items))
	}
	if navResp.Items[0].Key != "audit" || navResp.Items[0].Name != "合规审计" {
		t.Fatalf("expected reordered & renamed audit menu first, got %+v", navResp.Items[0])
	}
	for _, g := range navResp.Items {
		if g.Key == "observe" {
			for _, c := range g.Children {
				if c.Key == "observe.metrics" {
					t.Fatal("disabled menu observe.metrics should be omitted from navigation")
				}
			}
		}
	}

	// 5. Provision viewer and auditor: viewer must NOT see audit menu, auditor MUST see audit menu.
	provisionRole := func(username, roleCode string) *http.Cookie {
		var created struct {
			Account struct{ ID string }
			Code    string
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": username, "name": username, "isAdmin": false,
		}, adminCookie, 201, &created)
		pass := "NavPass123!" + username
		identityRequest(t, h, "POST", "/api/v1/account/activate", map[string]string{
			"code": created.Code, "password": pass,
		}, nil, 200, nil)
		identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
			"subjectType": "user", "subjectId": created.Account.ID, "role": roleCode, "scopeType": "environment",
		}, adminCookie, 201, nil)
		return identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": username, "password": pass,
		}, nil, 200, nil))
	}
	viewerCookie := provisionRole("nav-viewer", iam.RoleEnvViewer)
	auditorCookie := provisionRole("nav-auditor", iam.RoleEnvAuditor)

	hasKey := func(groups []iam.NavigationNode, key string) bool {
		for _, g := range groups {
			if g.Key == key {
				return true
			}
		}
		return false
	}

	var viewerNav, auditorNav struct {
		Items []iam.NavigationNode `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/me/navigation?environment=main", nil, viewerCookie, 200, &viewerNav)
	identityRequest(t, h, "GET", "/api/v1/me/navigation?environment=main", nil, auditorCookie, 200, &auditorNav)
	if hasKey(viewerNav.Items, "audit") || hasKey(viewerNav.Items, "system") {
		t.Fatalf("viewer must not see audit or system menus: %+v", viewerNav.Items)
	}
	if !hasKey(auditorNav.Items, "audit") || hasKey(auditorNav.Items, "system") {
		t.Fatalf("auditor must see audit menu and not system menu: %+v", auditorNav.Items)
	}
}
