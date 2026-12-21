package app_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"hiops/internal/testkit/previoushttp"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"
	"hiops/internal/app"
	"hiops/internal/approval"
	"hiops/internal/delivery/engineering"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/transport"
	"hiops/internal/environment"
	"hiops/internal/flow"
	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/keyring"
	"hiops/internal/node"
	"hiops/internal/node/enroll"
	"hiops/internal/node/peerprobe"
	"hiops/internal/node/saltjob"
	"hiops/internal/ops"
	"hiops/internal/release"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/upgrade"
)

const (
	apiV1Prefix                      = httpx.APIV1Prefix
	legacyAPIV1Prefix                = httpx.LegacyPrefix + "/api/v1"
	agentAPIPrefix                   = "/agent/v1"
	legacyAgentPrefix                = httpx.LegacyPrefix + "/api/v1/agent"
	testNativeAPI                    = apiV1Prefix
	testSystemEnvironments           = testNativeAPI + "/system/environments"
	testEnvironmentPassword          = "Isolated-Env-Test-Pass-01"
	sessionCookieName                = httpx.SessionCookieName
	baseSchema                       = store.BaseSchema
	catalogSchema                    = release.CatalogSchema
	releaseSchema                    = release.ReleaseSchema
	environmentSchema                = environment.EnvironmentSchema
	systemEnvironmentSchema          = environment.SystemEnvironmentSchema
	nodeEnrollmentSchema             = enroll.NodeEnrollmentSchema
	nodeLifecycleSchema              = node.NodeLifecycleSchema
	installedServicesSchema          = node.InstalledServicesSchema
	nodePeerProbeSchema              = peerprobe.NodePeerProbeSchema
	nodeAgentInstallSchema           = enroll.NodeAgentInstallSchema
	enrollmentPath                   = enroll.EnrollmentPath
	nodeProvisionPath                = enroll.NodeProvisionPath
	peerProbePermitPath              = peerprobe.PermitPath
	peerProbeStatusPath              = peerprobe.StatusPath
	originalSaltAPI                  = saltjob.OriginalSaltAPI
	originalConnection               = node.OriginalConnection
	installationAPI                  = upgrade.InstallationAPI
	legacyRiskAPI                    = approval.LegacyRiskAPI
	riskSendFile                     = approval.RiskSendFile
	riskLegacyFileMethod             = approval.RiskLegacyFileMethod
	engineeringAPI                   = engineering.EngineeringAPI
	engineeringServiceAPI            = engineering.EngineeringServiceAPI
	engineeringTemplatePrefix        = engineering.EngineeringTemplatePrefix
	engineeringFileApprovalField     = engineering.FileApprovalField
	unsupportedCheckChannelMessage   = engineering.UnsupportedCheckChannelMessage
	validationInstallationKey        = engineering.ValidationInstallationKey
	stackConfigFileFingerprintPrefix = ops.StackConfigFileFingerprintPrefix
	scheduleLocalLayout              = flow.ScheduleLocalLayout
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
	registryConfiguration     = environment.RegistryConfig
	registrySecret            = environment.RegistrySecret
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
	flowNode                  = flow.FlowNode
	flowSpec                  = flow.FlowSpec
	scheduleRecord            = flow.ScheduleRecord
	scheduleInput             = flow.ScheduleInput
	scheduleBinding           = flow.ScheduleBinding
	scheduleOccurrence        = flow.ScheduleOccurrence
	nodeEnrollmentInput       = enroll.NodeEnrollmentInput
	installedService          = node.InstalledService
	installedServiceOperation = node.InstalledServiceOperation
	installedServiceInput     = node.InstalledServiceInput
	basicServer               = ops.BasicServer
	basicParameters           = ops.BasicParameters
	basicScriptParameter      = ops.BasicScriptParameter
	basicJobInput             = ops.BasicJobInput
	schemaMigration           = store.Migration
	testJSONRequest           func(method, path, raw string, status int) map[string]any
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

func uid() string                                  { return store.UID() }
func tokenDigest(v string) string                  { return store.TokenDigest(v) }
func releaseHash(b []byte) string                  { return release.ReleaseHash(b) }
func portalText(m map[string]any, k string) string { return httpx.PortalText(m, k) }
func catalogToken() (string, string, error)        { return release.CatalogToken() }
func catalogConflict(err error) bool               { return release.CatalogConflict(err) }
func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	return store.LockReleaseProject(ctx, tx, project)
}
func updateReleaseReport(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, task string, report releaseTaskReport) (releaseAgentView, error) {
	return release.UpdateReleaseReport(ctx, tx, agent, task, report)
}
func registryCredentialsWire(cfg registryConfiguration, secret registrySecret) (string, error) {
	return environment.RegistryCredentialsWire(cfg, secret)
}
func ExtractExplicitCheckTargetHosts(explicit []string, goRelease map[string]any) []string {
	return engineering.ExtractExplicitCheckTargetHosts(explicit, goRelease)
}
func engineeringKey(kind, project, id string) string { return engineering.Key(kind, project, id) }
func engineeringInt(v any) int64                     { return engineering.Int(v) }
func marshalEngineering(v any) string                { return engineering.Marshal(v) }
func isIACInstallProvision(id string) bool           { return transport.IsIACInstallProvision(id) }
func validModelIACInstallAction(a string) bool       { return transport.ValidModelIACInstallAction(a) }
func readRegisteredIACNodes(ctx context.Context, tx *sql.Tx, env, appID, actor string, names []string, native bool) (map[string]contract.IACNode, error) {
	return transport.ReadRegisteredIACNodes(ctx, tx, env, appID, actor, names, native)
}
func validModelFileOrder(order contract.ModelFileOrder) bool {
	return transport.ValidModelFileOrder(order)
}
func stackConfigSnapshotOwner(order contract.ModelFileOrder, fp string) string {
	return transport.StackConfigSnapshotOwner(order, fp)
}
func validIACInstallOrigin(order contract.IACInstallOrder, target string) bool {
	return transport.ValidIACInstallOrigin(order, target)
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

// setFirstPassword finishes a new account's first sign-in over HTTP (docs/design/页面设计.md 7.9): log in with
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
		req := httptest.NewRequest("POST", "https:/"+httpx.LegacyPrefix+".invalid"+testNativeAPI+path, bytes.NewReader(raw))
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

func isolateSaltTestCA(t *testing.T, name string) bool {
	t.Helper()
	const child = "HIOPS_TEST_SALT_OPS_CHILD"
	if os.Getenv(child) == "1" {
		return false
	}
	if os.Getenv("HIOPS_TEST_DATABASE_URL") == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	srv := httptest.NewTLSServer(nil)
	cert := srv.Certificate().Raw
	srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0600); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^"+name+"$")
	cmd.Env = append(os.Environ(), child+"=1", "SSL_CERT_FILE="+ca)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("isolated HTTPS integration (%s): %v\n%s", name, err, output)
	}
	return true
}

type mockSaltFileAttr struct {
	owner, group, mode string
}

type mockSaltServer struct {
	server *httptest.Server
	mu     sync.Mutex
	jobs   map[string]any
	files  map[string][]byte
	attrs  map[string]mockSaltFileAttr
	hashes map[string]string
	seq    int
}

func newMockSaltServer(t *testing.T) *mockSaltServer {
	t.Helper()
	m := &mockSaltServer{
		jobs:   map[string]any{},
		files:  map[string][]byte{},
		attrs:  map[string]mockSaltFileAttr{},
		hashes: map[string]string{},
	}
	m.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/login" {
			exp := float64(time.Now().Add(time.Hour).Unix())
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []map[string]any{{"token": "mock-salt-token", "expire": exp}}})
			return
		}
		var calls []struct {
			Client string         `json:"client"`
			Fun    string         `json:"fun"`
			Tgt    []string       `json:"tgt"`
			Arg    []string       `json:"arg"`
			Kwarg  map[string]any `json:"kwarg"`
			JID    string         `json:"jid"`
		}
		if err := json.NewDecoder(r.Body).Decode(&calls); err != nil || len(calls) != 1 {
			w.WriteHeader(400)
			return
		}
		c := calls[0]
		m.mu.Lock()
		defer m.mu.Unlock()
		switch c.Fun {
		case "test.ping":
			out := map[string]any{}
			for _, host := range c.Tgt {
				out[host] = true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{out}})
		case "cp.hash_file":
			h := m.hashes[c.Arg[0]]
			out := map[string]any{}
			if h != "" {
				out[c.Tgt[0]] = map[string]any{"hash_type": "sha256", "hsum": h}
			} else {
				out[c.Tgt[0]] = map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{out}})
		case "file.stats":
			targetPath := c.Arg[0]
			data, ok := m.files[targetPath]
			out := map[string]any{}
			if !ok {
				isDir := false
				prefix := strings.TrimSuffix(targetPath, "/") + "/"
				for p := range m.files {
					if strings.HasPrefix(p, prefix) {
						isDir = true
						break
					}
				}
				if isDir {
					out[c.Tgt[0]] = map[string]any{"type": "dir", "target": targetPath, "mode": "0755"}
				} else {
					out[c.Tgt[0]] = "ERROR: Path not found: " + targetPath
				}
			} else {
				sum := sha256.Sum256(data)
				at, hasAttr := m.attrs[targetPath]
				if !hasAttr {
					at = mockSaltFileAttr{owner: "root", group: "root", mode: "0644"}
				}
				st := map[string]any{
					"type": "file", "target": targetPath, "size": len(data),
					"mode": at.mode, "user": at.owner, "group": at.group,
				}
				if c.Kwarg["hash_type"] == "sha256" {
					st["sum"] = hex.EncodeToString(sum[:])
				}
				out[c.Tgt[0]] = st
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{out}})
		case "file.is_hardlink":
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{c.Tgt[0]: false}}})
		case "file.chown":
			at, hasAttr := m.attrs[c.Arg[0]]
			if !hasAttr {
				at = mockSaltFileAttr{owner: "root", group: "root", mode: "0644"}
			}
			at.owner, at.group = c.Arg[1], c.Arg[2]
			m.attrs[c.Arg[0]] = at
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{c.Tgt[0]: nil}}})
		case "file.set_mode":
			at, hasAttr := m.attrs[c.Arg[0]]
			if !hasAttr {
				at = mockSaltFileAttr{owner: "root", group: "root", mode: "0644"}
			}
			at.mode = c.Arg[1]
			m.attrs[c.Arg[0]] = at
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{c.Tgt[0]: at.mode}}})
		case "hashutil.base64_encodefile":
			data := m.files[c.Arg[0]]
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{c.Tgt[0]: base64.StdEncoding.EncodeToString(data) + "\n"}}})
		case "cp.push":
			m.seq++
			jid := fmt.Sprintf("20261205120000%06d", m.seq)
			m.jobs[jid] = map[string]any{c.Tgt[0]: true}
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{"jid": jid, "minions": c.Tgt}}})
		case "cmd.run_all", "cmd.script":
			stdout := "OK"
			if c.Fun == "cmd.run_all" {
				if c.Arg[0] == "uname -s" {
					stdout = "Linux\n"
				} else if stdin, _ := c.Kwarg["stdin"].(string); strings.Contains(stdin, "@hiops-output:") {
					idx := strings.Index(stdin, "@hiops-output:")
					rest := stdin[idx:]
					marker, _, _ := strings.Cut(rest, " begin")
					stdout = "iac-log\n" + marker + " begin\nRESULT 11\nsalt-v96-ok\n" + marker + " end\n"
				} else if env, ok := c.Kwarg["env"].(map[string]any); ok && env["APP_ENV"] != nil {
					stdout = fmt.Sprintf("ENV=%v\n", env["APP_ENV"])
				}
			} else {
				stdout = "SCRIPT:" + c.Arg[0] + ":" + fmt.Sprint(c.Kwarg["args"]) + "\n"
			}
			res := map[string]any{"pid": 4242, "retcode": 0, "stdout": stdout, "stderr": ""}
			if c.Client == "local" {
				_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{c.Tgt[0]: res}}})
				return
			}
			m.seq++
			jid := fmt.Sprintf("20261205120000%06d", m.seq)
			m.jobs[jid] = map[string]any{c.Tgt[0]: res}
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{"jid": jid, "minions": c.Tgt}}})
		case "jobs.lookup_jid":
			if val, ok := m.jobs[c.JID]; ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{val}})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{}}})
			}
		default:
			w.WriteHeader(400)
		}
	}))
	t.Cleanup(m.server.Close)
	return m
}

func seedSaltHostFixture(t *testing.T, s *Server, key, endpoint, appID, asset, host, ip, minion string) string {
	t.Helper()
	secret, err := keyring.SealCredential(key, "master/main/701", "salt-pass")
	if err != nil {
		t.Fatal(err)
	}
	envDB := mainEnvDB(t, s)
	for _, stmt := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO node_salt_masters(id,endpoint,address,username,secret,properties,creator,updater) OVERRIDING SYSTEM VALUE
 VALUES(701,$1,'127.0.0.1','saltuser',$2,'{"eauth":"pam"}','initial-admin','initial-admin')`, []any{endpoint, secret}},
		{`INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t',$1,jsonb_build_object(
 'id',$1::text,'appid',$2::text,'host_name',$3::text,'host_innerip',$4::text,'pip','701'))`, []any{asset, appID, host, ip}},
		{`INSERT INTO node_salt_minion_bindings(app_id,asset_id,host_name,host_ip,master_id,minion_id,actor)
 VALUES($1,$2,$3,$4,701,$5,'initial-admin')`, []any{appID, asset, host, ip, minion}},
	} {
		if _, err := envDB.Exec(stmt.q, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}
	var grant string
	if err := envDB.QueryRow(`SELECT grant_id::text FROM node_salt_minion_bindings WHERE app_id=$1 AND asset_id=$2`, appID, asset).Scan(&grant); err != nil {
		t.Fatal(err)
	}
	return grant
}

// Historical integration samples are explicitly opted into the previous
// format fixture. The actual server must reject each old URL before replay.
func historicalHandler(t testing.TB, s *Server, opt ...Options) http.Handler {
	var o Options
	if len(opt) > 0 {
		o = opt[0]
	}
	origins, err := gateway.ParseUpstreams(o.Upstreams)
	if err != nil {
		t.Fatal(err)
	}
	return previoushttp.Handler(t, s, nil, func(server *Server) previoushttp.Options {
		return previoushttp.Options{ConfigCenter: o.ConfigCenter, CMDB: o.CMDB, Software: o.Software, SM4WorkKey: o.SM4WorkKey, EncryptUseSM4: o.EncryptUseSM4, Upstreams: origins, GatewayUpstreamTLS: o.GatewayUpstreamTLS}
	})
}
func previousProjection(t *testing.T, opts Options) (*Server, http.Handler) {
	t.Helper()
	s, _ := projectionServer(t, opts)
	return s, historicalHandler(t, s, opts)
}
