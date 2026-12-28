package agent_test

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agentproto"
)

type fixtureUnitState struct {
	state, mainPID, result, exitPID, exitCode, exitStatus string
}

type installedServiceFixture struct {
	agent           *swAgent
	policy          servicePolicy
	work            agentproto.LifecycleWork
	env             string
	dir             string
	receipt         string
	fragment        string
	executable      string
	state           string
	execStart       string
	dropIn          string
	reload          bool
	noState         bool
	unconfirmed     bool
	mutations       []string
	unitState       fixtureUnitState
	stopOutcome     *fixtureUnitState
	resetNotApplied bool
}

func newInstalledServiceFixture(t *testing.T, format string, healthURL string, healthFiles ...string) *installedServiceFixture {
	t.Helper()
	bin, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	policy := servicePolicy{
		Application: "fixture", Unit: "fixture.service", Package: &softwarePackagePolicy{Format: format},
		HealthURL: healthURL, RestartSeconds: 1, HealthSeconds: 1,
	}
	if len(healthFiles) > 0 {
		policy.HealthCAFile, policy.HealthAuthorizationFile = healthFiles[0], healthFiles[1]
	}
	const config = "fixture: configured\n"
	if format == softwareElasticTar {
		const prefix = "elasticsearch-8.17.0/"
		raw := softwareFixtureArchive(t, []softwareFixtureTarEntry{
			{path: prefix + "bin/elasticsearch", kind: tar.TypeReg, content: []byte("#!/bin/sh\nexit 0\n")},
			{path: prefix + "jdk/bin/java", kind: tar.TypeReg, content: payload},
			{path: prefix + "config/elasticsearch.yml", kind: tar.TypeReg, content: []byte("# fixture\n")},
		})
		digest := fmt.Sprintf("%x", sha512.Sum512(raw))
		policy.Package.CacheDir = t.TempDir()
		cache := filepath.Join(policy.Package.CacheDir, digest+".tar.gz")
		if err := os.WriteFile(cache, raw, 0600); err != nil {
			t.Fatal(err)
		}
		payload, err = json.Marshal(elasticPackage{Kind: "elasticsearch", Version: "8.17.0", SHA512: digest})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := validateServicePolicy(&policy); err != nil {
		t.Fatal(err)
	}
	m := manifest{
		PackageFormat: format, TaskID: "task-v85", ReleaseID: "release-v85", ArtifactID: "artifact-v85",
		ArtifactSHA: fmt.Sprintf("%x", sha256.Sum256(payload)),
		ConfigSHA:   fmt.Sprintf("%x", sha256.Sum256([]byte(config))), Size: int64(len(payload)),
	}
	f := &installedServiceFixture{
		agent:  newSwAgent(Options{Root: root}, "", nil, map[string]servicePolicy{policy.Application: policy}, nil, localHealthClient()),
		policy: policy, env: filepath.Join(root, policy.Application),
		fragment: filepath.Join(t.TempDir(), policy.Unit), state: "inactive",
		work: agentproto.LifecycleWork{ID: "fixture-operation", Lease: strings.Repeat("a", 64), Application: policy.Application,
			Installed: &agentproto.LifecycleInstallation{TaskID: m.TaskID, ReleaseID: m.ReleaseID, ArtifactSHA256: m.ArtifactSHA,
				ConfigSHA256: m.ConfigSHA, PackageFormat: m.PackageFormat}},
	}
	f.dir = filepath.Join(f.env, "versions", m.TaskID)
	f.executable = filepath.Join(f.env, "current", "software", softwareExecutablePaths(format)[0])
	if err := os.MkdirAll(f.dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeFileSynced(filepath.Join(f.dir, "payload"), payload); err != nil {
		t.Fatal(err)
	}
	if err := writeFileSynced(filepath.Join(f.dir, "config"), []byte(config)); err != nil {
		t.Fatal(err)
	}
	if err := stageSoftwarePackage(t.Context(), f.dir, policy.Package); err != nil {
		t.Fatal(err)
	}
	if format == softwareElasticTar {
		if err := stageElasticConfiguration(t.Context(), f.dir, config); err != nil {
			t.Fatal(err)
		}
		// Service actions must work after the offline archive has been pruned.
		if err := os.RemoveAll(policy.Package.CacheDir); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeActivationJSON(filepath.Join(f.dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	f.receipt, err = activationReceiptPath(f.env, m.TaskID, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeActivationJSON(f.receipt, activationReceipt{
		Task: m, Policy: policyHash(policy), Result: activationResult{Status: "succeeded", Message: "activated by existing installer"}, CompletedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := switchCurrent(t.Context(), f.env, m.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.fragment, []byte("[Service]\nExecStart="+f.executable+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.execStart = f.executable
	f.agent.Units = newSystemd("--user", func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] != "--user" || args[len(args)-2] != "--" || args[len(args)-1] != policy.Unit {
			t.Fatalf("unexpected unit selection %v", args)
		}
		switch action := args[3]; action {
		case "show":
			if f.noState {
				return nil, errors.New("manager unavailable")
			}
			start := fmt.Sprintf("{ path=%s ; argv[]=%s -fixture %s ; ignore_errors=no ; }", f.execStart, f.execStart, filepath.Join(f.env, "current", "config"))
			return fmt.Appendf(nil, "Id=%s\nLoadState=loaded\nActiveState=%s\nExecStart=%s\nFragmentPath=%s\nDropInPaths=%s\nNeedDaemonReload=%s\nRootDirectory=\nRootImage=\nMainPID=%s\nResult=%s\nExecMainPID=%s\nExecMainCode=%s\nExecMainStatus=%s\n",
				policy.Unit, f.state, start, f.fragment, f.dropIn, map[bool]string{false: "no", true: "yes"}[f.reload],
				f.unitState.mainPID, f.unitState.result, f.unitState.exitPID, f.unitState.exitCode, f.unitState.exitStatus), nil
		case "start", "restart", "stop":
			if len(args) != 6 {
				t.Fatalf("unexpected command arguments %v", args)
			}
			f.mutations = append(f.mutations, action)
			if f.unconfirmed {
				f.noState = true
				return nil, errors.New("dispatch acknowledgement lost")
			}
			f.state = "active"
			if action == "stop" {
				f.state = "inactive"
				if f.stopOutcome != nil {
					f.state, f.unitState = f.stopOutcome.state, *f.stopOutcome
				}
			}
			return nil, nil
		case "reset-failed":
			if len(args) != 6 {
				t.Fatalf("unexpected reset arguments %v", args)
			}
			f.mutations = append(f.mutations, action)
			if f.resetNotApplied {
				return nil, errors.New("reset-failed refused")
			}
			f.state = "inactive"
			return nil, nil
		default:
			t.Fatalf("unexpected local command %v", args)
		}
		return nil, nil
	})
	return f
}

func (f *installedServiceFixture) action(t *testing.T, action string, want agentproto.LifecycleResult) {
	t.Helper()
	f.work.Action = action
	want.Lease = f.work.Lease
	if got := f.agent.ApplyInstalledService(t.Context(), &f.work); got != want {
		t.Fatalf("%s gave %+v, want %+v", action, got, want)
	}
}

func TestInstalledServiceLifecycleExecutable(t *testing.T) {
	var healthy atomic.Bool
	var healthRequests atomic.Int64
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		healthRequests.Add(1)
		if !healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer health.Close()

	f := newInstalledServiceFixture(t, softwareExecutable, health.URL)
	down := agentproto.LifecycleResult{State: "inactive", Health: agentproto.HealthNotRunning, Success: true}
	up := agentproto.LifecycleResult{State: "active", Health: agentproto.HealthHealthy, Success: true}
	sick := agentproto.LifecycleResult{State: "active", Health: agentproto.HealthUnhealthy, Reason: agentproto.ReasonHealthCheckFailed}
	f.action(t, "status", down)
	f.action(t, "stop", down)
	if healthRequests.Load() != 0 {
		t.Fatal("queried business health of an inactive service")
	}
	healthy.Store(true)
	f.action(t, "start", up)
	f.action(t, "start", up)
	f.action(t, "restart", up)
	f.action(t, "status", up)
	healthy.Store(false)
	query := sick
	query.Success = true
	f.action(t, "status", query)
	f.action(t, "start", sick)
	f.action(t, "restart", sick)
	f.action(t, "stop", down)
	f.action(t, "stop", down)
	f.unconfirmed = true
	f.action(t, "start", unconfirmedInstalledService(f.work.Lease))
	f.action(t, "status", agentproto.LifecycleResult{Health: agentproto.HealthUnknown, Reason: agentproto.ReasonServiceUnavailable})
	if !slices.Equal(f.mutations, []string{"start", "restart", "restart", "stop", "start"}) {
		t.Fatalf("unexpected mutations %+v", f.mutations)
	}
}

func TestInstalledServiceElasticsearchTLSAndHealth(t *testing.T) {
	var response atomic.Value
	response.Store(`{"status":"yellow","timed_out":false}`)
	health := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_cluster/health" || r.Header.Get("Authorization") != "Basic Zml4dHVyZQ==" {
			t.Error("missing local ES health path or authentication")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprint(w, response.Load().(string))
	}))
	defer health.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	authorization := filepath.Join(dir, "auth")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: health.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authorization, []byte("Basic Zml4dHVyZQ==\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f := newInstalledServiceFixture(t, softwareElasticTar, health.URL+"/_cluster/health", ca, authorization)
	ready := agentproto.LifecycleResult{State: "active", Health: agentproto.HealthHealthy, Success: true}
	f.action(t, "start", ready)
	for _, answer := range []string{`{"status":"green","timed_out":false}`, `{"status":"yellow","timed_out":false}`} {
		response.Store(answer)
		f.action(t, "status", ready)
	}
	notReady := agentproto.LifecycleResult{State: "active", Health: agentproto.HealthUnhealthy, Reason: agentproto.ReasonHealthCheckFailed, Success: true}
	for _, answer := range []string{`{"status":"red","timed_out":false}`, `{"status":"yellow","timed_out":true}`, `{"status":"green"}`} {
		response.Store(answer)
		f.action(t, "status", notReady)
	}
	if err := os.Chmod(authorization, 0644); err != nil {
		t.Fatal(err)
	}
	f.action(t, "status", notReady)
}

func TestInstalledServiceRejectsChangedLocalOwnership(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*testing.T, *installedServiceFixture)
		reason string
	}{
		{"missing policy", func(t *testing.T, f *installedServiceFixture) {
			delete(f.agent.Services, f.policy.Application)
		}, agentproto.ReasonPolicyUnavailable},
		{"changed current pointer", func(t *testing.T, f *installedServiceFixture) {
			if err := switchCurrent(t.Context(), f.env, "different-task"); err != nil {
				t.Fatal(err)
			}
		}, agentproto.ReasonInstallationChanged},
		{"failed activation receipt", func(t *testing.T, f *installedServiceFixture) {
			var receipt activationReceipt
			if err := readActivationJSON(f.receipt, &receipt); err != nil {
				t.Fatal(err)
			}
			receipt.Result.Status = "failed"
			if err := writeActivationJSON(f.receipt, receipt); err != nil {
				t.Fatal(err)
			}
		}, agentproto.ReasonInstallationChanged},
		{"forged release manifest", func(t *testing.T, f *installedServiceFixture) {
			var m manifest
			path := filepath.Join(f.dir, "manifest.json")
			if err := readActivationJSON(path, &m); err != nil {
				t.Fatal(err)
			}
			m.ReleaseID = "forged-release"
			f.work.Installed.ReleaseID = m.ReleaseID
			if err := writeActivationJSON(path, m); err != nil {
				t.Fatal(err)
			}
		}, agentproto.ReasonInstallationChanged},
		{"payload changed", func(t *testing.T, f *installedServiceFixture) {
			if err := os.WriteFile(filepath.Join(f.dir, "payload"), []byte("fake"), 0600); err != nil {
				t.Fatal(err)
			}
		}, agentproto.ReasonInstallationChanged},
		{"configuration changed", func(t *testing.T, f *installedServiceFixture) {
			if err := os.WriteFile(filepath.Join(f.dir, "config"), []byte("fake"), 0600); err != nil {
				t.Fatal(err)
			}
		}, agentproto.ReasonInstallationChanged},
		{"executable replaced", func(t *testing.T, f *installedServiceFixture) {
			if err := os.Remove(f.executable); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/bin/true", f.executable); err != nil {
				t.Fatal(err)
			}
		}, agentproto.ReasonInstallationChanged},
		{"unit rebound", func(t *testing.T, f *installedServiceFixture) { f.execStart = "/bin/true" }, agentproto.ReasonServiceUnavailable},
		{"unit needs reload", func(t *testing.T, f *installedServiceFixture) { f.reload = true }, agentproto.ReasonServiceUnavailable},
		{"untrusted fragment", func(t *testing.T, f *installedServiceFixture) {
			if err := os.Chmod(f.fragment, 0666); err != nil {
				t.Fatal(err)
			}
		}, agentproto.ReasonServiceUnavailable},
		{"untrusted drop-in", func(t *testing.T, f *installedServiceFixture) {
			f.dropIn = filepath.Join(t.TempDir(), "override.conf")
			if err := os.WriteFile(f.dropIn, []byte("[Service]"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(f.dropIn, 0666); err != nil {
				t.Fatal(err)
			}
		}, agentproto.ReasonServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newInstalledServiceFixture(t, softwareExecutable, "http://127.0.0.1:8080/ready")
			test.change(t, f)
			for _, action := range []string{"status", "start", "stop", "restart"} {
				f.action(t, action, agentproto.LifecycleResult{Health: agentproto.HealthUnknown, Reason: test.reason})
			}
			if len(f.mutations) != 0 {
				t.Fatalf("dispatched to unconfirmed service: %v", f.mutations)
			}
		})
	}
}

func TestInstalledServiceUsesRestoredInstallation(t *testing.T) {
	f := newInstalledServiceFixture(t, softwareExecutable, "http://127.0.0.1:8080/ready")
	restore := *f.work.Installed
	const other = "newer-task"
	if err := switchCurrent(t.Context(), f.env, other); err != nil {
		t.Fatal(err)
	}
	f.action(t, "status", agentproto.LifecycleResult{Health: agentproto.HealthUnknown, Reason: agentproto.ReasonInstallationChanged})
	if err := switchCurrent(t.Context(), f.env, restore.TaskID); err != nil {
		t.Fatal(err)
	}
	f.work.Installed.TaskID = other
	f.action(t, "stop", agentproto.LifecycleResult{Health: agentproto.HealthUnknown, Reason: agentproto.ReasonInstallationChanged})
	*f.work.Installed = restore
	f.action(t, "status", agentproto.LifecycleResult{State: "inactive", Health: agentproto.HealthNotRunning, Success: true})
}

func TestInstalledServiceTransportSeparatesClaims(t *testing.T) {
	f := newInstalledServiceFixture(t, softwareExecutable, "http://127.0.0.1:8080/ready")
	type input struct {
		work *agentproto.LifecycleWork
		path string
		raw  string
	}
	var current atomic.Pointer[input]
	var receipts atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := current.Load()
		switch r.URL.Path {
		case c.path:
			if c.raw != "" {
				_, _ = fmt.Fprint(w, c.raw)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"work": c.work})
		case agentproto.LifecycleResultPath + f.work.ID:
			var result agentproto.LifecycleResult
			if json.NewDecoder(r.Body).Decode(&result) != nil || !result.Success || result.Lease != f.work.Lease ||
				result.State != "inactive" || result.Health != agentproto.HealthNotRunning || result.Reason != "" {
				t.Errorf("invalid installed-service result %+v", result)
			}
			receipts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()
	f.agent.Base, f.agent.HTTP = api.URL, api.Client()
	f.work.Action = "status"
	current.Store(&input{work: &f.work, path: agentproto.InstalledServicesClaimPath})
	if err := f.agent.ServeInstalledServiceOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	legacy := f.work
	legacy.Installed = nil
	reload := f.work
	reload.Action = "reload"
	genericTyped := f.work
	genericTyped.Action = "start"
	for _, test := range []input{
		{work: &legacy, path: agentproto.InstalledServicesClaimPath},
		{work: &reload, path: agentproto.InstalledServicesClaimPath},
		{work: &genericTyped, path: agentproto.LifecycleClaimPath},
		{raw: `{"work":null}{"work":null}`, path: agentproto.InstalledServicesClaimPath},
		{raw: `{"work":{"action":"start","unit":"foreign.service"}}`, path: agentproto.InstalledServicesClaimPath},
	} {
		current.Store(&test)
		poll := f.agent.ServeInstalledServiceOnce
		if test.path == agentproto.LifecycleClaimPath {
			poll = f.agent.ServeLifecycleOnce
		}
		if err := poll(t.Context()); err == nil {
			t.Fatal("accepted a claim with the wrong schema")
		}
	}
	current.Store(&input{path: "/missing-installed-service-route"})
	if err := f.agent.ServeInstalledServiceOnce(t.Context()); err != nil {
		t.Fatalf("new agent failed to poll older server: %v", err)
	}
	if receipts.Load() != 1 || len(f.mutations) != 0 {
		t.Fatalf("received %d receipts and %v mutations", receipts.Load(), f.mutations)
	}
}

func TestInstalledServiceEnrollmentPolling(t *testing.T) {
	t.Setenv("HIOPS_AGENT_SYSTEMD_SCOPE", "")
	credential := strings.Repeat("c", 64)
	// Any service policy makes the node poll for local service actions from the nodes page
	// (页面设计「执行节点」); only a policy with a package also polls for
	// installed-service actions. Without a services file the node polls for neither.
	for _, test := range []struct {
		name, packageField string
		noPolicy           bool
	}{
		{name: "no policy", noPolicy: true},
		{name: "generic only"},
		{name: "installed policy", packageField: `,"package":{"format":"executable"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var claims, genericCount, typedCount atomic.Int64
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case agentproto.LifecycleClaimPath:
					genericCount.Add(1)
				case agentproto.InstalledServicesClaimPath:
					typedCount.Add(1)
				case "/agent/v1/claim":
					// Starting a second claim proves the first round (including all policy checks) finished.
					if claims.Add(1) == 2 {
						cancel()
					}
					_, _ = fmt.Fprint(w, `{"work":null,"pending":["lifecycle","installed-services"]}`)
					return
				case agentproto.ScriptRegistryKeyPath:
					w.WriteHeader(http.StatusNotFound)
					return
				case "/agent/v1/inventory":
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
				}
				if r.Header.Get("X-Node-ID") != "enrolled-node" || r.Header.Get("Authorization") != "Bearer "+credential {
					t.Error("poll omitted the enrolled identity")
				}
				_, _ = fmt.Fprint(w, `{"work":null}`)
			}))
			defer api.Close()
			root := t.TempDir()
			p, err := enrollmentDirectory(filepath.Join(root, "enrolled"))
			if err != nil {
				t.Fatal(err)
			}
			profile := enrollmentProfile{Version: 1, Phase: "online", ID: "enroll-fixture", NodeID: "enrolled-node",
				Name: "host", Address: "127.0.0.1", AgentSHA256: strings.Repeat("a", 64),
				Server: api.URL, Credential: credential}
			if err := saveEnrollmentProfile(p, profile); err != nil {
				t.Fatal(err)
			}
			policy := ""
			if !test.noPolicy {
				policy = filepath.Join(t.TempDir(), "services.json")
				data := fmt.Sprintf(`{"services":[{"application":"fixture","unit":"fixture.service","healthURL":"http://127.0.0.1:8080/ready"%s}]}`, test.packageField)
				if err := os.WriteFile(policy, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := Run(ctx, Options{EnrollmentDir: p, ServicesFile: policy, PollInterval: 10 * time.Millisecond}); err != nil {
				t.Fatal(err)
			}
			if claims.Load() < 2 {
				t.Fatal("agent did not finish the initial polling round")
			}
			if (genericCount.Load() > 0) == test.noPolicy || (typedCount.Load() > 0) != (test.packageField != "") {
				t.Fatalf("polling did not match the services file: typed=%d generic=%d", typedCount.Load(), genericCount.Load())
			}
		})
	}
}

func TestInstalledServiceLinkedUnitOwnership(t *testing.T) {
	f := newInstalledServiceFixture(t, softwareExecutable, "http://127.0.0.1:8080/ready")
	private := t.TempDir()
	shared := filepath.Join(private, "systemd")
	if err := os.Mkdir(shared, 0775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0775); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(shared, f.policy.Unit)
	fragment := f.fragment
	if err := os.Symlink(fragment, link); err != nil {
		t.Fatal(err)
	}
	f.fragment = link
	f.action(t, "status", agentproto.LifecycleResult{State: "inactive", Health: agentproto.HealthNotRunning, Success: true})

	// The linked file itself remains protected even if its link cannot be edited.
	if err := os.Chmod(fragment, 0666); err != nil {
		t.Fatal(err)
	}
	refused := agentproto.LifecycleResult{Health: agentproto.HealthUnknown, Reason: agentproto.ReasonServiceUnavailable}
	f.action(t, "restart", refused)
	if err := os.Chmod(fragment, 0600); err != nil {
		t.Fatal(err)
	}

	// A protected source link must not be able to grant trust to an accessible
	// group-writable directory in its target chain.
	public, err := os.MkdirTemp("/tmp", "hiops-unit-ownership-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(public)
	if err := os.Chmod(public, 0775); err != nil {
		t.Fatal(err)
	}
	rebound := filepath.Join(public, f.policy.Unit)
	if err := os.Symlink(fragment, rebound); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rebound, link); err != nil {
		t.Fatal(err)
	}
	f.action(t, "restart", refused)
	if len(f.mutations) != 0 {
		t.Fatalf("dispatched through an untrusted unit link: %v", f.mutations)
	}
}

func TestInstalledServiceLegacyElasticStop(t *testing.T) {
	failed := agentproto.LifecycleResult{State: "failed", Health: agentproto.HealthNotRunning, Reason: agentproto.ReasonServiceUnavailable}
	stopped := agentproto.LifecycleResult{State: "inactive", Health: agentproto.HealthNotRunning, Success: true}
	for _, test := range []struct {
		name      string
		format    string
		change    func(*installedServiceFixture)
		want      agentproto.LifecycleResult
		mutations []string
	}{
		{"old Elasticsearch unit", softwareElasticTar, nil, stopped, []string{"stop", "reset-failed"}},
		{"ordinary executable exit 143", softwareExecutable, nil, failed, []string{"stop"}},
		{"pre-existing failed unit", softwareElasticTar, func(f *installedServiceFixture) { f.state = "failed" }, failed, nil},
		{"different process exit", softwareElasticTar, func(f *installedServiceFixture) { f.stopOutcome.exitPID = "12346" }, failed, []string{"stop"}},
		{"missing initial PID", softwareElasticTar, func(f *installedServiceFixture) { f.unitState.mainPID = "" }, failed, []string{"stop"}},
		{"other exit code", softwareElasticTar, func(f *installedServiceFixture) { f.stopOutcome.exitStatus = "78" }, failed, []string{"stop"}},
		{"ongoing main process", softwareElasticTar, func(f *installedServiceFixture) { f.stopOutcome.mainPID = "12345" }, failed, []string{"stop"}},
		{"unit timeout", softwareElasticTar, func(f *installedServiceFixture) { f.stopOutcome.result = "timeout" }, failed, []string{"stop"}},
		{"signal rather than normal exit", softwareElasticTar, func(f *installedServiceFixture) { f.stopOutcome.exitCode = "2" }, failed, []string{"stop"}},
		{"reset refused", softwareElasticTar, func(f *installedServiceFixture) { f.resetNotApplied = true }, failed, []string{"stop", "reset-failed"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newInstalledServiceFixture(t, test.format, "http://127.0.0.1:8080/ready")
			f.state = "active"
			f.unitState = fixtureUnitState{mainPID: "12345"}
			f.stopOutcome = &fixtureUnitState{state: "failed", mainPID: "0", exitPID: "12345", exitCode: "1", exitStatus: "143", result: "exit-code"}
			if test.change != nil {
				test.change(f)
			}
			f.action(t, "stop", test.want)
			if !slices.Equal(f.mutations, test.mutations) {
				t.Fatalf("got %v, want %v", f.mutations, test.mutations)
			}
		})
	}
}
