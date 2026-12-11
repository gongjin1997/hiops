package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
	"hiops/internal/httpx"
	"hiops/internal/iam"

	hienvironment "hiops/internal/environment"
	"hiops/internal/testkit"
)

const (
	testNativeAPI           = httpx.LegacyPrefix + "/api/v1"
	testSystemEnvironments  = testNativeAPI + "/system/environments"
	testEnvironmentPassword = "Isolated-Env-Test-Pass-01"
)

type testJSONRequest func(method, path, raw string, status int) map[string]any

func attachTestCSRF(client *http.Client, req *http.Request) {
	testkit.AttachCSRF(client, req)
}

func freshIntegrationDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	return testkit.FreshDB(t, dsn)
}

func environmentTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	return freshIntegrationDB(t, dsn)
}

func mainEnvDB(t *testing.T, s *Server) *sql.DB {
	t.Helper()
	db, err := s.OpenEnvironmentDB(t.Context(), s.LegacyProject())
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func closeProjectionScopes(s *Server) {
	_ = s.Close()
}

func projectionServer(t *testing.T, options Options) (*Server, http.Handler) {
	t.Helper()
	db := environmentTestDB(t)
	options.AdminPassword = testEnvironmentPassword
	options.EnvironmentDSN = os.Getenv("HIOPS_TEST_DATABASE_URL")
	if strings.TrimSpace(options.Delivery.CredentialKey) == "" {
		options.Delivery.CredentialKey = strings.Repeat("5c", 32)
	}
	s, err := New(t.Context(), db, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeProjectionScopes(s)
		rows, err := db.Query("SELECT current_schema(),environment_id,namespace FROM env_storages")
		if err != nil {
			t.Error(err)
			return
		}
		var names []string
		for rows.Next() {
			var central, environment, namespace string
			if err = rows.Scan(&central, &environment, &namespace); err != nil {
				t.Error(err)
				break
			}
			if namespace == environmentNamespace(central, environment) {
				names = append(names, namespace)
			}
		}
		if err = rows.Err(); err != nil {
			t.Error(err)
		}
		if err = rows.Close(); err != nil {
			t.Error(err)
		}
		for _, name := range names {
			if _, err := db.Exec("DROP SCHEMA IF EXISTS " + pq.QuoteIdentifier(name) + " CASCADE"); err != nil {
				t.Error(err)
			}
		}
	})
	mux := s.Handler(nil)
	return s, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func identityRequest(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie, status int, result any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, "https:/"+httpx.LegacyPrefix+".invalid"+path, bytes.NewReader(raw))
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("%s %s got HTTP %d, want %d: %s", method, path, w.Code, status, w.Body.String())
	}
	if result != nil {
		if err = json.Unmarshal(w.Body.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func loginProjectionUser(t *testing.T, h http.Handler, user string) *http.Cookie {
	t.Helper()
	login := identityRequest(t, h, "POST", testNativeAPI+"/login",
		map[string]string{"username": user, "password": testEnvironmentPassword}, nil, 200, nil)
	return login.Result().Cookies()[0]
}

func createProjectionEnvironment(t *testing.T, h http.Handler, admin *http.Cookie, name string) string {
	t.Helper()
	var env hienvironment.EnvironmentView
	identityRequest(t, h, "POST", testSystemEnvironments, map[string]string{"name": name, "class": "staging"}, admin, 201, &env)
	return env.ID
}

func grantProjectionUser(t *testing.T, h http.Handler, admin *http.Cookie, environment, user, role string) iam.NativeAccount {
	t.Helper()
	var credential iam.AccountCredential
	identityRequest(t, h, "POST", testNativeAPI+"/accounts", map[string]string{"username": user, "name": user}, admin, 201, &credential)
	identityRequest(t, h, "POST", testNativeAPI+"/account/activate", map[string]string{"code": credential.Code, "password": testEnvironmentPassword}, nil, 200, nil)
	identityRequest(t, h, "PUT", testSystemEnvironments+"/"+environment+"/members/"+credential.Account.ID, map[string]string{"role": role}, admin, 200, nil)
	return credential.Account
}

func projectionSchema(t *testing.T, s *Server, environment string) string {
	t.Helper()
	var namespace string
	if err := s.DB.QueryRow("SELECT namespace FROM env_storages WHERE environment_id=$1", environment).Scan(&namespace); err != nil {
		t.Fatal(err)
	}
	return pq.QuoteIdentifier(namespace)
}

func provisionEnvironmentMember(t *testing.T, request testJSONRequest, environment, username, name, password, role string) string {
	t.Helper()
	post := func(method, path string, body map[string]string, status int) map[string]any {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return request(method, testNativeAPI+path, string(raw), status)
	}
	credential := post("POST", "/accounts", map[string]string{"username": username, "name": name}, 201)
	account, _ := credential["account"].(map[string]any)
	id, _ := account["id"].(string)
	code, _ := credential["code"].(string)
	if id == "" || len(code) != 64 {
		t.Fatal("account provisioning did not return an ID and activation code")
	}
	post("POST", "/account/activate", map[string]string{"code": code, "password": password}, 200)
	post("PUT", "/system/environments/"+environment+"/members/"+id, map[string]string{"role": role}, 200)
	return id
}

func setTestEnvRole(t *testing.T, db *sql.DB, envID, userID, role string) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := iam.SyncLegacyMembershipBindingTx(t.Context(), tx, envID, userID, role, "test"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func setTestPlatformAdmin(t *testing.T, db *sql.DB, userID string, isAdmin bool) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), `UPDATE iam_users SET is_admin=$1 WHERE id=$2`, isAdmin, userID); err != nil {
		t.Fatal(err)
	}
	if err := iam.SyncLegacyPlatformAdminBindingTx(t.Context(), tx, userID, isAdmin, "test"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
