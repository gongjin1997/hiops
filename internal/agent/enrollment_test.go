package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/agentproto"
)

func ticketForHost(t *testing.T, origin string) agentproto.EnrollTicket {
	t.Helper()
	name, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	return agentproto.EnrollTicket{Version: 1, Server: origin, ID: "single-use-id", NodeID: "permanent-node", Name: name, Address: "127.0.0.1", Environment: "staging", Token: strings.Repeat("12", 32), ExpiresAt: time.Now().Add(time.Minute).UTC()}
}

func TestEnrollmentProtectsTicketAndLocalBinding(t *testing.T) {
	tkt := ticketForHost(t, "http://127.0.0.1:8080")
	body, _ := json.Marshal(tkt)
	dir := t.TempDir()
	file := filepath.Join(dir, "ticket.json")
	if err := os.WriteFile(file, body, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readTicket(file, nil, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readTicket(file, nil, false); err == nil {
		t.Fatal("read shared token file")
	}
	link := filepath.Join(dir, "ticket-link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readTicket(link, nil, false); err == nil {
		t.Fatal("followed token symlink")
	}
	for _, host := range []string{"https://actor@site.invalid", "https://site.invalid?q=1", "https://site.invalid/path", "http://192.0.2.11", "https://site.invalid/#", "file:///tmp/credential"} {
		if _, err := enrollmentOrigin(host, false); err == nil {
			t.Fatal("unexpected enrollment origin", host)
		}
	}
	if err := verifyEnrollmentHost("foreign-"+tkt.Name, tkt.Address); err == nil {
		t.Fatal("did not verify local hostname")
	}
	if err := verifyEnrollmentHost(tkt.Name, "0.0.0.0"); err == nil {
		t.Fatal("accepted wildcard host address")
	}
	if err := verifyEnrollmentHost(tkt.Name, tkt.Address); err != nil {
		t.Fatal(err)
	}
	if _, err := readTicket("-", strings.NewReader(string(body)+string(body)), false); err == nil {
		t.Fatal("accepted two ticket objects")
	}
}

func TestEnrollmentLostClaimAndConfirmedFirstBoot(t *testing.T) {
	digest, err := currentAgentDigest()
	if err != nil {
		t.Fatal(err)
	}
	tkt := ticketForHost(t, "http://127.0.0.1")
	record := agentproto.EnrollRecord{ID: tkt.ID, NodeID: tkt.NodeID, Name: tkt.Name, Address: tkt.Address, Environment: tkt.Environment, ExpiresAt: tkt.ExpiresAt}
	var mu sync.Mutex
	secretHash := ""
	attempts := 0
	observations := 0
	reject := false
	seenAgent := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if reject {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch r.URL.Path {
		case agentproto.EnrollClaimPath:
			var claim agentproto.EnrollClaim
			if json.NewDecoder(r.Body).Decode(&claim) != nil || claim.AgentSHA256 != digest || claim.Name != tkt.Name || claim.Address != tkt.Address || bearer != tkt.Token || claim.ID != tkt.ID || !lowercaseDigest(claim.CredentialHash) {
				t.Error("incorrect claim")
				w.WriteHeader(400)
				return
			}
			attempts++
			if secretHash != "" && claim.CredentialHash != secretHash {
				t.Error("retry rotated host identity")
			}
			secretHash = claim.CredentialHash
			if attempts == 1 {
				w.WriteHeader(503)
				return
			} // remote accepted, local acknowledgement lost
			record.Status = "claimed"
			_ = json.NewEncoder(w).Encode(record)
		case agentproto.EnrollObservePath:
			var observation agentproto.EnrollObserve
			if json.NewDecoder(r.Body).Decode(&observation) != nil || observation.AgentSHA256 != digest || observation.Name != tkt.Name || observation.Address != tkt.Address || observation.ID != tkt.ID || r.Header.Get("X-Node-ID") != tkt.NodeID || enrollmentDigestText(bearer) != secretHash {
				t.Error("invalid boot proof")
				w.WriteHeader(401)
				return
			}
			observations++
			record.Status = "online"
			_ = json.NewEncoder(w).Encode(record)
		case "/agent/v1/claim":
			if observations < 1 || enrollmentDigestText(bearer) != secretHash {
				t.Error("released work before verified boot")
			}
			select {
			case seenAgent <- struct{}{}:
			default:
			}
			fmt.Fprint(w, `{"work":null}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	tkt.Server = server.URL
	state := filepath.Join(t.TempDir(), "enrolled")
	if _, err = enrollmentDirectory(state); err != nil {
		t.Fatal(err)
	}
	if _, err = stageEnrollment(t.Context(), state, tkt, digest, false); err == nil {
		t.Fatal("ambiguous response reported success")
	}
	initial, err := readEnrollmentProfile(state)
	if err != nil || initial.Phase != "prepared" {
		t.Fatal("local recoverable identity missing", err)
	}
	raw, err := os.ReadFile(filepath.Join(state, enrollmentProfileFile))
	if err != nil || strings.Contains(string(raw), tkt.Token) {
		t.Fatal("persisted bootstrap token", err)
	}
	p, err := stageEnrollment(t.Context(), state, tkt, digest, false)
	if err != nil || p.Phase != "claimed" || p.Credential != initial.Credential {
		t.Fatal("claim retry did not resume", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- Run(ctx, Options{EnrollmentDir: state, PollInterval: 50 * time.Millisecond}) }()
	select {
	case <-seenAgent:
	case <-time.After(10 * time.Second):
		t.Fatal("registered node did not poll")
	}
	cancel()
	if err := <-stopped; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	latest, err := readEnrollmentProfile(state)
	if err != nil || latest.Phase != "online" || latest.Credential != p.Credential {
		t.Fatal("verified receipt not retained", err)
	}
	if _, err = stageEnrollment(t.Context(), state, tkt, digest, false); err != nil {
		t.Fatal("same installed node failed idempotent readback", err)
	}
	mu.Lock()
	reject = true
	mu.Unlock()
	if _, err = stageEnrollment(t.Context(), state, tkt, digest, false); err == nil {
		t.Fatal("stale disk state claimed a revoked node was live")
	}
}

func TestEnrollmentServiceFilesDoNotOverwriteOtherIdentities(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if _, err := enrollmentDirectory(dir); err != nil {
		t.Fatal(err)
	}
	file := "hiops-agent-fixture.service"
	contents := []byte("[Unit]\nDescription=owned fixture\n")
	if err := installEnrollmentUnit(dir, file, contents); err != nil {
		t.Fatal(err)
	}
	if err := installEnrollmentUnit(dir, file, contents); err != nil {
		t.Fatal(err)
	}
	if err := installEnrollmentUnit(dir, file, []byte("different")); err == nil {
		t.Fatal("overwrote independent local unit")
	}
	before, _ := os.ReadFile(filepath.Join(dir, file))
	if string(before) != string(contents) {
		t.Fatal("changed original service")
	}
	unit, err := enrollmentUnitContents("/home/label %n/user data", "/home/label %n/user data/hiops-agent", "user", "default.target")
	if err != nil || !strings.Contains(string(unit), "\nEnvironmentFile=-/home/label %%n/user data/agent.env\n") {
		t.Fatal("user environment file would be ignored", err)
	}
	if _, err := enrollmentUnitContents("/home/policy-*", "/bin/example", "user", "default.target"); err == nil {
		t.Fatal("accepted a wildcard environment file")
	}
	if got := enrollmentUnitArg("/home/label %n/$HOME/agent file"); got != `"/home/label %%n/$$HOME/agent file"` {
		t.Fatal("unsafe systemd interpolation", got)
	}
}

func TestExistingEnrolledNodeUsesHostLocalPaths(t *testing.T) {
	customState := filepath.Join(t.TempDir(), "existing-host-state")
	if _, err := enrollmentDirectory(customState); err != nil {
		t.Fatal(err)
	}
	profile := enrollmentProfile{
		Version:     1,
		Server:      "https://ops.example.invalid",
		ID:          "enr-existing-01",
		NodeID:      "node-existing-01",
		Name:        "existing-host",
		Address:     "192.0.2.91",
		Environment: "staging",
		Credential:  strings.Repeat("b", 64),
		AgentSHA256: strings.Repeat("a", 64),
		Phase:       "online",
	}
	if err := saveEnrollmentProfile(customState, profile); err != nil {
		t.Fatal(err)
	}
	loaded, err := readEnrollmentProfile(customState)
	if err != nil || loaded != profile {
		t.Fatalf("read existing host profile: %+v err=%v", loaded, err)
	}
	unit, err := enrollmentUnitContents(customState, filepath.Join(customState, "hiops-agent"), "system", "multi-user.target")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "Description=Hand Infra OPS enrolled Linux agent") ||
		!strings.Contains(string(unit), "--enrollment-state "+enrollmentUnitArg(customState)) {
		t.Fatalf("unexpected systemd unit contents:\n%s", string(unit))
	}
	if got := (&agentSupervisor{}).binaryName(); got != "hiops-agent" {
		t.Fatalf("unexpected supervisor binary name: %q", got)
	}
	customRoot := filepath.Join(t.TempDir(), "existing-release-root")
	if err := os.MkdirAll(customRoot, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := lockRoot(customRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := os.Stat(filepath.Join(customRoot, ".hiops-agent.lock")); err != nil {
		t.Fatalf("expected .hiops-agent.lock in custom root: %v", err)
	}
}
