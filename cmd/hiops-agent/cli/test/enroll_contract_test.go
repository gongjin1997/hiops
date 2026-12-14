package cli_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"hiops/internal/agent/enroll"
	"hiops/internal/agentproto"
)

const cliSyntheticToken = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

func buildHiopsAgentBinary(t *testing.T) (string, string) {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	binPath := filepath.Join(t.TempDir(), "hiops-agent")
	cmd := exec.Command("go", "build", "-mod=readonly", "-o", binPath, "./cmd/hiops-agent")
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build hiops-agent: %v\n%s", err, string(out))
	}
	raw, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatalf("read built binary: %v", err)
	}
	sum := sha256.Sum256(raw)
	return binPath, hex.EncodeToString(sum[:])
}

func isolatedEnrollDir(t *testing.T) (string, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	stateDir := filepath.Join(base, "state")
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	if err := os.Chmod(stateDir, 0700); err != nil {
		t.Fatalf("chmod state: %v", err)
	}
	return base, stateDir
}

func writeExactModeFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod %04o %s: %v", mode, path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.Mode().Perm() != mode {
		t.Fatalf("%s mode = %04o, want %04o", path, info.Mode().Perm(), mode)
	}
}

func TestEnrollBinaryValidTicketFileAndPipeToMockEndpoint(t *testing.T) {
	binPath, binDigest := buildHiopsAgentBinary(t)
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatalf("os.Hostname: %v", err)
	}

	modes := []string{"file_0600", "stdin_pipe_dash", "stdin_pipe_default"}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			const (
				enrollID = "enroll-cli-0001"
				nodeID   = "node-cli-0001"
				envSlug  = "staging"
			)

			var (
				mu          sync.Mutex
				order       []string
				claimedHash string
				observedKey string
				claimReady  = make(chan struct{})
				readyOnce   sync.Once
			)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case agentproto.EnrollClaimPath:
					if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+cliSyntheticToken {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					var in agentproto.EnrollClaim
					if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if in.ID != enrollID || in.Name != hostname || in.Address != "127.0.0.1" ||
						in.AgentSHA256 != binDigest || in.CredentialHash == "" ||
						in.CredentialHash == enroll.DigestText(cliSyntheticToken) {
						w.WriteHeader(http.StatusConflict)
						return
					}
					claimedHash = in.CredentialHash
					order = append(order, "enroll-claim")
					_ = json.NewEncoder(w).Encode(agentproto.EnrollRecord{
						ID:          enrollID,
						NodeID:      nodeID,
						Name:        hostname,
						Address:     "127.0.0.1",
						Environment: envSlug,
						Status:      "claimed",
						ExpiresAt:   time.Now().Add(15 * time.Minute).UTC(),
					})
				case agentproto.EnrollObservePath:
					if r.Method != http.MethodPost || r.Header.Get("X-Node-ID") != nodeID {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					cred, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
					if !ok || enroll.DigestText(cred) != claimedHash || cred == cliSyntheticToken {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					var in agentproto.EnrollObserve
					if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if in.ID != enrollID || in.Name != hostname || in.Address != "127.0.0.1" || in.AgentSHA256 != binDigest {
						w.WriteHeader(http.StatusConflict)
						return
					}
					observedKey = cred
					order = append(order, "enroll-observe")
					_ = json.NewEncoder(w).Encode(agentproto.EnrollRecord{
						ID:          enrollID,
						NodeID:      nodeID,
						Name:        hostname,
						Address:     "127.0.0.1",
						Environment: envSlug,
						Status:      "online",
						ExpiresAt:   time.Now().Add(15 * time.Minute).UTC(),
					})
				case "/agent/v1/claim":
					if r.Method != http.MethodPost || r.Header.Get("X-Node-ID") != nodeID {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					cred, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
					if !ok || cred != observedKey || cred == cliSyntheticToken {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					order = append(order, "agent-claim")
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"work":null,"operations":false}`))
					readyOnce.Do(func() { close(claimReady) })
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			ticket := agentproto.EnrollTicket{
				Version:     1,
				Server:      srv.URL,
				ID:          enrollID,
				NodeID:      nodeID,
				Name:        hostname,
				Address:     "127.0.0.1",
				Environment: envSlug,
				ExpiresAt:   time.Now().Add(15 * time.Minute).UTC(),
				Token:       cliSyntheticToken,
			}
			ticketJSON, err := json.Marshal(ticket)
			if err != nil {
				t.Fatalf("marshal ticket: %v", err)
			}

			baseDir, stateDir := isolatedEnrollDir(t)
			args := []string{"enroll", "--state-dir", stateDir, "--foreground"}
			var stdin io.Reader
			switch mode {
			case "file_0600":
				ticketPath := filepath.Join(baseDir, "enroll-ticket.json")
				writeExactModeFile(t, ticketPath, ticketJSON, 0600)
				args = append(args, "--ticket-file", ticketPath)
			case "stdin_pipe_dash":
				args = append(args, "--ticket-file", "-")
				stdin = bytes.NewReader(ticketJSON)
			case "stdin_pipe_default":
				stdin = bytes.NewReader(ticketJSON)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binPath, args...)
			cmd.Dir = baseDir
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"),
				"HOME=" + baseDir,
				"XDG_DATA_HOME=" + filepath.Join(baseDir, "xdg-data"),
				"XDG_CONFIG_HOME=" + filepath.Join(baseDir, "xdg-config"),
				"HIOPS_AGENT_REPORT_INVENTORY=0",
			}
			cmd.Stdin = stdin
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr

			if err := cmd.Start(); err != nil {
				t.Fatalf("start hiops-agent: %v", err)
			}

			waitDone := make(chan error, 1)
			go func() { waitDone <- cmd.Wait() }()

			select {
			case <-claimReady:
				_ = cmd.Process.Signal(syscall.SIGTERM)
			case runErr := <-waitDone:
				t.Fatalf("hiops-agent exited early before reaching /agent/v1/claim: %v\nstdout=%s\nstderr=%s", runErr, stdout.String(), stderr.String())
			case <-ctx.Done():
				_ = cmd.Process.Kill()
				t.Fatalf("timed out waiting for mock endpoint sequence\nstdout=%s\nstderr=%s", stdout.String(), stderr.String())
			}

			if runErr := <-waitDone; runErr != nil {
				t.Fatalf("hiops-agent exit error after SIGTERM: %v\nstdout=%s\nstderr=%s", runErr, stdout.String(), stderr.String())
			}

			mu.Lock()
			gotOrder := append([]string(nil), order...)
			gotCred := observedKey
			mu.Unlock()
			if len(gotOrder) < 3 || gotOrder[0] != "enroll-claim" || gotOrder[1] != "enroll-observe" || gotOrder[2] != "agent-claim" {
				t.Fatalf("unexpected endpoint handshake order: %v", gotOrder)
			}

			// Verify persisted state: 0600, phase=online, no bootstrap token.
			profilePath := filepath.Join(stateDir, enroll.ProfileFile)
			info, err := os.Stat(profilePath)
			if err != nil {
				t.Fatalf("stat %s: %v", profilePath, err)
			}
			if info.Mode().Perm() != 0600 {
				t.Fatalf("enrollment.json mode = %04o, want 0600", info.Mode().Perm())
			}
			rawProfile, err := os.ReadFile(profilePath)
			if err != nil {
				t.Fatalf("read enrollment.json: %v", err)
			}
			if strings.Contains(string(rawProfile), cliSyntheticToken) {
				t.Fatal("enrollment.json persisted one-time bootstrap token")
			}
			profile, err := enroll.ReadProfile(stateDir)
			if err != nil {
				t.Fatalf("ReadProfile: %v", err)
			}
			if profile.Phase != "online" || profile.Credential != gotCred {
				t.Fatalf("profile phase=%q credMatch=%t", profile.Phase, profile.Credential == gotCred)
			}

			// Verify stdout/stderr contain expected operator line and ZERO secret material.
			combined := stdout.String() + "\n" + stderr.String()
			if !strings.Contains(stdout.String(), "已领取主机接入") {
				t.Fatalf("stdout missing expected claim notice: %q", stdout.String())
			}
			if strings.Contains(combined, cliSyntheticToken) {
				t.Fatal("stdout/stderr leaked one-time bootstrap token")
			}
			if gotCred != "" && strings.Contains(combined, gotCred) {
				t.Fatal("stdout/stderr leaked long-lived node credential")
			}
		})
	}
}

func TestEnrollBinaryRejectsLegacyFlagsInvalidInputsAndDowngrade(t *testing.T) {
	binPath, _ := buildHiopsAgentBinary(t)
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatalf("os.Hostname: %v", err)
	}

	var (
		mu       sync.Mutex
		hitCount int
	)
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hitCount++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer mockSrv.Close()

	baseDir, stateDir := isolatedEnrollDir(t)
	validTicket := agentproto.EnrollTicket{
		Version:     1,
		Server:      mockSrv.URL,
		ID:          "enroll-neg-0001",
		NodeID:      "node-neg-0001",
		Name:        hostname,
		Address:     "127.0.0.1",
		Environment: "staging",
		ExpiresAt:   time.Now().Add(15 * time.Minute).UTC(),
		Token:       cliSyntheticToken,
	}
	validJSON, err := json.Marshal(validTicket)
	if err != nil {
		t.Fatalf("marshal validTicket: %v", err)
	}

	// Prepare isolated negative fixture files.
	valid0600 := filepath.Join(baseDir, "valid-0600.json")
	writeExactModeFile(t, valid0600, validJSON, 0600)

	rawToken0600 := filepath.Join(baseDir, "enroll-token.txt")
	writeExactModeFile(t, rawToken0600, []byte(cliSyntheticToken+"\n"), 0600)

	open0644 := filepath.Join(baseDir, "open-0644.json")
	writeExactModeFile(t, open0644, validJSON, 0644)

	withStatusMap := map[string]any{
		"version":     1,
		"server":      mockSrv.URL,
		"id":          validTicket.ID,
		"nodeId":      validTicket.NodeID,
		"name":        validTicket.Name,
		"address":     validTicket.Address,
		"environment": validTicket.Environment,
		"status":      "issued",
		"expiresAt":   validTicket.ExpiresAt,
		"token":       cliSyntheticToken,
	}
	withStatusBytes, err := json.Marshal(withStatusMap)
	if err != nil {
		t.Fatalf("marshal withStatus: %v", err)
	}
	withStatus0600 := filepath.Join(baseDir, "with-status.json")
	writeExactModeFile(t, withStatus0600, withStatusBytes, 0600)

	downgradeTicket := validTicket
	downgradeTicket.Server = "http://192.0.2.10:17880"
	downgradeBytes, err := json.Marshal(downgradeTicket)
	if err != nil {
		t.Fatalf("marshal downgradeTicket: %v", err)
	}
	downgrade0600 := filepath.Join(baseDir, "downgrade-http.json")
	writeExactModeFile(t, downgrade0600, downgradeBytes, 0600)

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer devNull.Close()

	cases := []struct {
		name      string
		args      []string
		stdin     func() io.Reader
		wantInErr string
	}{
		{
			name:      "legacy_ui_five_flags",
			args:      []string{"enroll", "--server", mockSrv.URL, "--name", hostname, "--address", "127.0.0.1", "--target", "staging", "--token-file", rawToken0600},
			wantInErr: "不支持的选项",
		},
		{
			name:      "positional_token_on_cmdline",
			args:      []string{"enroll", "--ticket-file", valid0600, "--state-dir", stateDir, "--foreground", cliSyntheticToken},
			wantInErr: "不能作为位置参数",
		},
		{
			name:      "bare_token_file_0600",
			args:      []string{"enroll", "--ticket-file", rawToken0600, "--state-dir", stateDir, "--foreground"},
			wantInErr: "JSON",
		},
		{
			name:      "ticket_file_0644_rejected",
			args:      []string{"enroll", "--ticket-file", open0644, "--state-dir", stateDir, "--foreground"},
			wantInErr: "chmod 600",
		},
		{
			name:      "ticket_with_status_unknown_field",
			args:      []string{"enroll", "--ticket-file", withStatus0600, "--state-dir", stateDir, "--foreground"},
			wantInErr: "JSON",
		},
		{
			name:      "non_loopback_http_without_allow_http",
			args:      []string{"enroll", "--ticket-file", downgrade0600, "--state-dir", stateDir, "--foreground"},
			wantInErr: "--allow-http",
		},
		{
			name:      "stdin_char_device_rejected",
			args:      []string{"enroll", "--ticket-file", "-", "--state-dir", stateDir, "--foreground"},
			stdin:     func() io.Reader { return devNull },
			wantInErr: "--ticket-file",
		},
		{
			name:      "stdin_double_json_rejected",
			args:      []string{"enroll", "--ticket-file", "-", "--state-dir", stateDir, "--foreground"},
			stdin:     func() io.Reader { return bytes.NewReader(append(append([]byte{}, validJSON...), validJSON...)) },
			wantInErr: "JSON",
		},
		{
			name:      "system_and_foreground_conflict",
			args:      []string{"enroll", "--ticket-file", valid0600, "--state-dir", stateDir, "--system", "--foreground"},
			wantInErr: "--system",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(binPath, tc.args...)
			cmd.Dir = baseDir
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"),
				"HOME=" + baseDir,
				"XDG_DATA_HOME=" + filepath.Join(baseDir, "xdg-data"),
				"XDG_CONFIG_HOME=" + filepath.Join(baseDir, "xdg-config"),
				"HIOPS_AGENT_REPORT_INVENTORY=0",
			}
			if tc.stdin != nil {
				cmd.Stdin = tc.stdin()
			}
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr

			runErr := cmd.Run()
			if runErr == nil {
				t.Fatalf("case %s unexpectedly exited 0\nstdout=%s\nstderr=%s", tc.name, stdout.String(), stderr.String())
			}
			var exitErr *exec.ExitError
			if !errors.As(runErr, &exitErr) || exitErr.ExitCode() != 1 {
				t.Fatalf("case %s exit error = %v, want exit code 1", tc.name, runErr)
			}
			combined := stdout.String() + "\n" + stderr.String()
			if tc.wantInErr != "" && !strings.Contains(stderr.String(), tc.wantInErr) {
				t.Fatalf("case %s stderr = %q, want substring %q", tc.name, stderr.String(), tc.wantInErr)
			}
			if strings.Contains(combined, cliSyntheticToken) {
				t.Fatalf("case %s leaked secret token in stdout/stderr", tc.name)
			}
		})
	}

	mu.Lock()
	hits := hitCount
	mu.Unlock()
	if hits != 0 {
		t.Fatalf("negative CLI cases sent %d unexpected HTTP requests to mock server", hits)
	}
}
