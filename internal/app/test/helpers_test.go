package app_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/app"

	"hiops/internal/environment"
	"hiops/internal/flow"
	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/node"
	"hiops/internal/node/enroll"
	"hiops/internal/release"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

const (
	apiV1Prefix             = httpx.APIV1Prefix
	agentAPIPrefix          = "/agent/v1"
	testNativeAPI           = apiV1Prefix
	testSystemEnvironments  = testNativeAPI + "/system/environments"
	testEnvironmentPassword = "Isolated-Env-Test-Pass-01"
	sessionCookieName       = httpx.SessionCookieName
	baseSchema              = store.BaseSchema
	catalogSchema           = release.CatalogSchema
	releaseSchema           = release.ReleaseSchema
	environmentSchema       = environment.EnvironmentSchema
	systemEnvironmentSchema = environment.SystemEnvironmentSchema

	scheduleLocalLayout = flow.ScheduleLocalLayout
)

type (
	Options                   = app.Options
	Server                    = app.Server
	portalInput               = httpx.PortalInput
	releaseError              = httpx.ReleaseError
	environmentView           = environment.EnvironmentView
	systemEnvironmentView     = environment.SystemEnvironmentView
	environmentMember         = environment.EnvironmentMember
	deliveryFileEntry         = environment.DeliveryFileEntry
	registrySettingsView      = environment.RegistrySettingsView
	registryConfiguration     = environment.EnvRegistryConfiguration
	registrySecret            = environment.EnvRegistryCredentialsInput
	nativeAccount             = iam.NativeAccount
	accountCredential         = iam.AccountCredential
	gatewayInput              = gateway.NativeRuleInput
	catalogNode               = release.CatalogNode
	catalogNodeCredential     = release.CatalogNodeCredential
	releaseInput              = release.ReleaseInput
	releaseRecord             = release.ReleaseRecord
	releaseWork               = release.ReleaseWork
	releaseTaskReport         = release.ReleaseTaskReport
	releaseAgentIdentity      = release.ReleaseAgentIdentity
	releaseAgentView          = release.ReleaseAgentView
	changeSpec                = release.ChangeSpec
	changePlan                = release.ChangePlan
	changeDecision            = release.ChangeDecision
	changeBatch               = release.ChangeBatch
	flowNode                  = flow.FlowStepSpec
	flowSpec                  = flow.FlowTemplateSpec
	scheduleRecord            = flow.ScheduleRecord
	scheduleInput             = flow.FlowScheduleCreateRequest
	scheduleBinding           = flow.FlowScheduleBinding
	scheduleOccurrence        = flow.ScheduleOccurrence
	nodeEnrollmentInput       = enroll.NodeEnrollmentRequest
	installedService          = node.InstalledService
	installedServiceOperation = node.InstalledServiceOperation
	installedServiceInput     = node.NodeInstalledServiceOperationRequest

	schemaMigration = store.Migration
	testJSONRequest func(method, path, raw string, status int) map[string]any
)

type catalogItems[T any] = release.CatalogItems[T]

func New(ctx context.Context, db *sql.DB, opts Options) (*Server, error) {
	if opts.EnvironmentDSN == "" {
		opts.EnvironmentDSN = os.Getenv("HIOPS_TEST_DATABASE_URL")
	}
	return app.New(ctx, db, opts)
}

func mainEnvDB(t *testing.T, s *Server) *sql.DB {
	t.Helper()
	db, err := s.OpenEnvironmentDB(t.Context(), s.LegacyProject())
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func mainEnvServer(t *testing.T, s *Server) *Server {
	t.Helper()
	envSrv, err := s.OpenEnvironment(t.Context(), s.LegacyProject())
	if err != nil {
		t.Fatal(err)
	}
	return envSrv
}
func schemaMigrations() []schemaMigration { return app.SchemaMigrations() }
func applySchema(ctx context.Context, tx *sql.Tx) error {
	return app.ApplySchema(ctx, tx)
}
func nodeLifecycleInFlight(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
	return node.NodeLifecycleInFlight(ctx, tx, nodeID)
}

func uid() string                           { return store.UID() }
func tokenDigest(v string) string           { return store.TokenDigest(v) }
func releaseHash(b []byte) string           { return release.ReleaseHash(b) }
func catalogToken() (string, string, error) { return release.CatalogTokenForTest() }
func catalogConflict(err error) bool        { return release.CatalogConflict(err) }
func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	return store.LockReleaseProject(ctx, tx, project)
}
func updateReleaseReport(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, task string, report releaseTaskReport) (releaseAgentView, error) {
	return (&release.Service{}).UpdateReleaseReportForTest(ctx, tx, agent, task, report)
}
func registryCredentialsWire(cfg registryConfiguration, secret registrySecret) (string, error) {
	return environment.RegistryCredentialsWire(cfg, secret)
}
func attachTestCSRF(client *http.Client, req *http.Request) {
	testkit.AttachCSRF(client, req)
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
	return testkit.FreshDB(t, dsn)
}

func environmentNamespace(base, id string) string {
	return store.EnvSchemaPrefix + store.TokenDigest(base + "\x00" + id)[:32]
}

func closeProjectionScopes(s *Server) { _ = s.Close() }

func projectionServer(t *testing.T, options Options) (*Server, http.Handler) {
	t.Helper()
	db := environmentTestDB(t)
	options.AdminPassword = testEnvironmentPassword
	options.EnvironmentDSN = os.Getenv("HIOPS_TEST_DATABASE_URL")
	if strings.TrimSpace(options.Delivery.CredentialKey) == "" {
		options.Delivery.CredentialKey = strings.Repeat("5c", 32)
	}
	s, err := app.New(t.Context(), db, options)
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
			var central, envID, namespace string
			if err = rows.Scan(&central, &envID, &namespace); err != nil {
				t.Error(err)
				break
			}
			if namespace == environmentNamespace(central, envID) {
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
	req := httptest.NewRequest(method, "https://hiops.invalid"+path, bytes.NewReader(raw))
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

// setFirstPassword finishes a new account's first sign-in over HTTP (页面设计「首次改密」): log in with
// the temporary password the administrator was given, then set the final password. The server
// ends every session of the account afterwards, so callers log in again with the final password.
// A per-account client address keeps this setup out of the per-address login limit the rest of
// the test relies on.
func setFirstPassword(t *testing.T, h http.Handler, username, temporary, password string) {
	t.Helper()
	if temporary == "" {
		t.Fatalf("account %s was created without a temporary password", username)
	}
	sum := sha256.Sum256([]byte(username))
	addr := fmt.Sprintf("198.51.100.%d:%d", int(sum[0])%250+1, 40000+int(sum[1]))
	send := func(path string, body any, cookies []*http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "https://hiops.invalid"+testNativeAPI+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = addr
		for _, c := range cookies {
			req.AddCookie(c)
			if c.Name == httpx.CSRFCookieName {
				req.Header.Set("X-CSRF-Token", c.Value)
			}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	login := send("/login", map[string]string{"username": username, "password": temporary}, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("first login of %s got HTTP %d: %s", username, login.Code, login.Body.String())
	}
	var status struct {
		MustChangePassword bool `json:"mustChangePassword"`
	}
	if err := json.Unmarshal(login.Body.Bytes(), &status); err != nil || !status.MustChangePassword {
		t.Fatalf("first login of %s did not require a new password: %s", username, login.Body.String())
	}
	changed := send("/me/password", map[string]string{"current": temporary, "new": password}, login.Result().Cookies())
	if changed.Code != http.StatusOK {
		t.Fatalf("setting the first password of %s got HTTP %d: %s", username, changed.Code, changed.Body.String())
	}
}

func loginProjectionUser(t *testing.T, h http.Handler, user string) *http.Cookie {
	t.Helper()
	login := identityRequest(t, h, "POST", testNativeAPI+"/login",
		map[string]string{"username": user, "password": testEnvironmentPassword}, nil, 200, nil)
	return login.Result().Cookies()[0]
}

func createProjectionEnvironment(t *testing.T, h http.Handler, admin *http.Cookie, name string) string {
	t.Helper()
	var env environmentView
	identityRequest(t, h, "POST", testSystemEnvironments, map[string]string{"name": name, "class": "staging"}, admin, 201, &env)
	return env.ID
}

func grantProjectionUser(t *testing.T, h http.Handler, admin *http.Cookie, envID, user, role string) nativeAccount {
	t.Helper()
	var credential accountCredential
	identityRequest(t, h, "POST", testNativeAPI+"/accounts", map[string]string{"username": user, "name": user}, admin, 201, &credential)
	setFirstPassword(t, h, user, credential.TemporaryPassword, testEnvironmentPassword)
	identityRequest(t, h, "PUT", testSystemEnvironments+"/"+envID+"/members/"+credential.Account.ID, map[string]string{"role": role}, admin, 200, nil)
	return credential.Account
}

func projectionSchema(t *testing.T, s *Server, envID string) string {
	t.Helper()
	var namespace string
	if err := s.DB.QueryRow("SELECT namespace FROM env_storages WHERE environment_id=$1", envID).Scan(&namespace); err != nil {
		t.Fatal(err)
	}
	return pq.QuoteIdentifier(namespace)
}

// provisionEnvironmentMember creates a local account through the administrator's requester,
// lets firstLogin complete the account's first sign-in with its own client, and grants the role.
func provisionEnvironmentMember(t *testing.T, request testJSONRequest, firstLogin func(username, temporary, password string), envID, username, name, password, role string) string {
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
	temporary, _ := credential["temporaryPassword"].(string)
	if id == "" || temporary == "" {
		t.Fatal("account provisioning did not return an ID and a temporary password")
	}
	firstLogin(username, temporary, password)
	post("PUT", "/system/environments/"+envID+"/members/"+id, map[string]string{"role": role}, 200)
	return id
}

func mapField(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

// seedHostAsset registers a host asset that has no hiops-agent node.
func seedHostAsset(t *testing.T, s *Server, appID, asset, host, ip string) {
	t.Helper()
	if _, err := mainEnvDB(t, s).Exec(`INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t',$1,jsonb_build_object(
 'id',$1::text,'appid',$2::text,'host_name',$3::text,'host_innerip',$4::text))`, asset, appID, host, ip); err != nil {
		t.Fatal(err)
	}
}

// Wait until a competing request is blocked by this exact transaction.
func waitBlockedWriter(ctx context.Context, tx *sql.Tx, done <-chan struct{}) error {
	for {
		var waiting bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			return err
		}
		if waiting {
			return nil
		}
		select {
		case <-done:
			return sql.ErrNoRows
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
