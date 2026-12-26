package enroll_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"hiops/internal/agent/enroll"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const syntheticTicketToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func loadFixtureBytes(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read testdata/%s: %v", name, err)
	}
	return raw
}

func writeFileWithExactMode(t *testing.T, path string, data []byte, mode os.FileMode) {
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

func assertNoSecretLeak(t *testing.T, label, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("%s leaked secret material", label)
		}
	}
}

func makeTicketMap(overrides map[string]any) map[string]any {
	base := map[string]any{
		"version":     1,
		"server":      "https://ops.example.invalid",
		"id":          "enroll-fixture-0001",
		"nodeId":      "node-fixture-0001",
		"name":        "app-node-01.example.invalid",
		"address":     "192.0.2.10",
		"environment": "staging",
		"expiresAt":   "2026-12-14T12:15:00Z",
		"token":       syntheticTicketToken,
	}
	for k, v := range overrides {
		if v == nil {
			delete(base, k)
		} else {
			base[k] = v
		}
	}
	return base
}

func marshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return raw
}

func TestSyntheticFixtureContractProjection(t *testing.T) {
	issueRaw := loadFixtureBytes(t, "synthetic-issue-response.json")
	ticketRaw := loadFixtureBytes(t, "synthetic-enroll-ticket-v1.json")

	// 1. Validate synthetic server issuance response matches agentproto.EnrollRecord.
	var issued agentproto.EnrollRecord
	dec := json.NewDecoder(bytes.NewReader(issueRaw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&issued); err != nil {
		t.Fatalf("decode synthetic-issue-response.json: %v", err)
	}
	if issued.ID == "" || issued.NodeID == "" || issued.Name == "" || issued.Address == "" ||
		issued.Environment == "" || issued.Status != "issued" || issued.ExpiresAt.IsZero() || len(issued.Token) != 64 {
		t.Fatalf("unexpected synthetic issue record: %+v", issued)
	}

	// 2. Validate exact 9-key set in synthetic V1 ticket fixture.
	var ticketMap map[string]any
	if err := json.Unmarshal(ticketRaw, &ticketMap); err != nil {
		t.Fatalf("unmarshal synthetic-enroll-ticket-v1.json: %v", err)
	}
	gotKeys := make([]string, 0, len(ticketMap))
	for k := range ticketMap {
		gotKeys = append(gotKeys, k)
	}
	slices.Sort(gotKeys)
	wantKeys := []string{"address", "environment", "expiresAt", "id", "name", "nodeId", "server", "token", "version"}
	if !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("ticket keys = %v, want exact %v", gotKeys, wantKeys)
	}

	// 3. Project EnrollRecord + origin -> EnrollTicket (explicitly omitting status).
	projected := agentproto.EnrollTicket{
		Version:     1,
		Server:      "https://ops.example.invalid",
		ID:          issued.ID,
		NodeID:      issued.NodeID,
		Name:        issued.Name,
		Address:     issued.Address,
		Environment: issued.Environment,
		ExpiresAt:   issued.ExpiresAt,
		Token:       issued.Token,
	}
	projectedBytes := marshalJSON(t, projected)

	parsedFixture, err := enroll.ReadTicketForTest("-", bytes.NewReader(ticketRaw), false)
	if err != nil {
		t.Fatalf("ReadTicketReader(fixture): %v", err)
	}
	parsedProjected, err := enroll.ReadTicketForTest("", bytes.NewReader(projectedBytes), false)
	if err != nil {
		t.Fatalf("ReadTicketReader(projected): %v", err)
	}
	if parsedFixture != parsedProjected {
		t.Fatalf("projected ticket mismatch:\nfixture:   %+v\nprojected: %+v", parsedFixture, parsedProjected)
	}

	// 4. Passing EnrollRecord with its status field MUST fail DisallowUnknownFields without leaking token.
	withStatus := makeTicketMap(map[string]any{"status": "issued"})
	if _, err := enroll.ReadTicketForTest("-", bytes.NewReader(marshalJSON(t, withStatus)), false); err == nil {
		t.Fatal("expected ticket containing EnrollRecord.status to be rejected")
	} else {
		assertNoSecretLeak(t, "status unknown-field error", err.Error(), syntheticTicketToken)
	}

	// 5. Passing raw bare token text (old enroll-token.txt bug) MUST fail both 0600 file and pipe reads.
	rawTokenFile := filepath.Join(t.TempDir(), "enroll-token.txt")
	writeFileWithExactMode(t, rawTokenFile, []byte(issued.Token+"\n"), 0600)
	if _, err := enroll.ReadTicketForTest(rawTokenFile, nil, false); err == nil {
		t.Fatal("expected bare token file to be rejected")
	} else {
		assertNoSecretLeak(t, "bare token file error", err.Error(), issued.Token)
	}
	if _, err := enroll.ReadTicketForTest("-", strings.NewReader(issued.Token), false); err == nil {
		t.Fatal("expected bare token pipe to be rejected")
	} else {
		assertNoSecretLeak(t, "bare token pipe error", err.Error(), issued.Token)
	}
}

func TestTicketFilePermissionsAndInputBoundaries(t *testing.T) {
	ticketRaw := loadFixtureBytes(t, "synthetic-enroll-ticket-v1.json")
	tmp := t.TempDir()

	// Valid private regular file modes: 0600 and 0400.
	for _, mode := range []os.FileMode{0600, 0400} {
		p := filepath.Join(tmp, "valid-"+mode.String()+".json")
		writeFileWithExactMode(t, p, ticketRaw, mode)
		got, err := enroll.ReadTicketForTest(p, nil, false)
		if err != nil {
			t.Fatalf("mode %04o rejected valid ticket: %v", mode, err)
		}
		if got.ID != "enroll-fixture-0001" || got.Token != syntheticTicketToken {
			t.Fatalf("mode %04o parsed unexpected ticket", mode)
		}
	}

	// Too-open permissions MUST be rejected with chmod 600 guidance and zero secret echo.
	for _, mode := range []os.FileMode{0640, 0604, 0644, 0666} {
		p := filepath.Join(tmp, "open-"+mode.String()+".json")
		writeFileWithExactMode(t, p, ticketRaw, mode)
		_, err := enroll.ReadTicketForTest(p, nil, false)
		if err == nil {
			t.Fatalf("mode %04o unexpectedly accepted", mode)
		}
		if !strings.Contains(err.Error(), "chmod 600") {
			t.Fatalf("mode %04o error %q missing chmod 600 guidance", mode, err.Error())
		}
		assertNoSecretLeak(t, "open-mode error", err.Error(), syntheticTicketToken)
	}

	// Symlink to a valid 0600 ticket MUST be rejected (O_NOFOLLOW).
	target := filepath.Join(tmp, "real-0600.json")
	writeFileWithExactMode(t, target, ticketRaw, 0600)
	link := filepath.Join(tmp, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := enroll.ReadTicketForTest(link, nil, false); err == nil {
		t.Fatal("symlink ticket file unexpectedly accepted")
	}

	// Directory, nonexistent file, and named FIFO MUST be rejected.
	if _, err := enroll.ReadTicketForTest(tmp, nil, false); err == nil {
		t.Fatal("directory path unexpectedly accepted as ticket file")
	}
	if _, err := enroll.ReadTicketForTest(filepath.Join(tmp, "missing.json"), nil, false); err == nil {
		t.Fatal("missing ticket file unexpectedly accepted")
	}
	fifoPath := filepath.Join(tmp, "ticket.fifo")
	if err := syscall.Mkfifo(fifoPath, 0600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if _, err := enroll.ReadTicketForTest(fifoPath, nil, false); err == nil {
		t.Fatal("FIFO special file unexpectedly accepted as regular ticket file")
	}

	// Oversized ticket (> 16 KiB) MUST be rejected for both file and stdin pipe.
	oversized := append(bytes.Repeat([]byte(" "), (16<<10)+32), ticketRaw...)
	bigPath := filepath.Join(tmp, "oversized.json")
	writeFileWithExactMode(t, bigPath, oversized, 0600)
	if _, err := enroll.ReadTicketForTest(bigPath, nil, false); err == nil {
		t.Fatal("oversized ticket file unexpectedly accepted")
	} else {
		assertNoSecretLeak(t, "oversized file error", err.Error(), syntheticTicketToken)
	}
	if _, err := enroll.ReadTicketForTest("-", bytes.NewReader(oversized), false); err == nil {
		t.Fatal("oversized stdin pipe unexpectedly accepted")
	} else {
		assertNoSecretLeak(t, "oversized pipe error", err.Error(), syntheticTicketToken)
	}

	// Stdin pipe: omitted path ("") and "-" both accept valid JSON; reject empty, truncated, double JSON, char device.
	for _, path := range []string{"", "-"} {
		got, err := enroll.ReadTicketForTest(path, bytes.NewReader(ticketRaw), false)
		if err != nil {
			t.Fatalf("pipe path %q rejected valid ticket: %v", path, err)
		}
		if got.Token != syntheticTicketToken {
			t.Fatalf("pipe path %q parsed wrong token", path)
		}
	}
	badStreams := map[string][]byte{
		"empty":       nil,
		"whitespace":  []byte("   \n\t "),
		"truncated":   ticketRaw[:len(ticketRaw)/2],
		"double_json": append(append([]byte{}, ticketRaw...), ticketRaw...),
		"trailing":    append(append([]byte{}, ticketRaw...), []byte(" trailing")...),
	}
	for name, payload := range badStreams {
		if _, err := enroll.ReadTicketForTest("-", bytes.NewReader(payload), false); err == nil {
			t.Fatalf("bad stdin %s unexpectedly accepted", name)
		} else {
			assertNoSecretLeak(t, "bad stdin "+name, err.Error(), syntheticTicketToken)
		}
	}

	// Character device (/dev/null) on ReadTicket with "-" or "" MUST be rejected cleanly.
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer devNull.Close()
	for _, path := range []string{"", "-"} {
		if _, err := enroll.ReadTicketForTest(path, devNull, false); err == nil {
			t.Fatalf("char device with path %q unexpectedly accepted", path)
		} else if !strings.Contains(err.Error(), "--ticket-file") {
			t.Fatalf("char device error %q missing --ticket-file guidance", err.Error())
		}
	}
}

func TestTicketSchemaAndProtocolDowngradeMatrix(t *testing.T) {
	// Protocol & Origin acceptance matrix (no protocol downgrade allowed).
	originAccepted := []struct {
		name      string
		raw       string
		allowHTTP bool
		want      string
	}{
		{"https_clean", "https://ops.example.invalid", false, "https://ops.example.invalid"},
		{"https_port_trailing_slash", "https://ops.example.invalid:8443/", false, "https://ops.example.invalid:8443"},
		{"loopback_ipv4_no_flag", "http://127.0.0.1:17880", false, "http://127.0.0.1:17880"},
		{"loopback_ipv4_with_allow_http", "http://127.0.0.1:17880", true, "http://127.0.0.1:17880"},
		{"loopback_ipv6_no_flag", "http://[::1]:17880/", false, "http://[::1]:17880"},
		{"loopback_localhost_upper_no_flag", "http://LOCALHOST:17880/", false, "http://LOCALHOST:17880"},
		{"lan_http_with_explicit_allow", "http://192.0.2.10:17880", true, "http://192.0.2.10:17880"},
		{"lan_host_http_with_explicit_allow", "http://ops.example.invalid:17880/", true, "http://ops.example.invalid:17880"},
	}
	for _, tc := range originAccepted {
		t.Run("origin_ok/"+tc.name, func(t *testing.T) {
			raw := marshalJSON(t, makeTicketMap(map[string]any{"server": tc.raw}))
			got, err := enroll.ReadTicketForTest("-", bytes.NewReader(raw), tc.allowHTTP)
			if err != nil {
				t.Fatalf("unexpected reject for %s (allowHTTP=%t): %v", tc.raw, tc.allowHTTP, err)
			}
			if got.Server != tc.want {
				t.Fatalf("normalized server = %q, want %q", got.Server, tc.want)
			}
		})
	}

	// Negative matrix covering protocol downgrade, bad origins, unknown fields, and every schema field.
	badCases := []struct {
		name      string
		overrides map[string]any
		allowHTTP bool
		wantSub   string
	}{
		{"downgrade_non_loopback_ip_http", map[string]any{"server": "http://192.0.2.10:17880"}, false, "--allow-http"},
		{"downgrade_non_loopback_host_http", map[string]any{"server": "http://ops.example.invalid"}, false, "--allow-http"},
		{"server_ftp_scheme", map[string]any{"server": "ftp://ops.example.invalid"}, true, "HTTP(S)"},
		{"server_ws_scheme", map[string]any{"server": "ws://ops.example.invalid"}, true, "HTTP(S)"},
		{"server_with_userinfo", map[string]any{"server": "https://user:pass@ops.example.invalid"}, true, "HTTP(S)"},
		{"server_with_path", map[string]any{"server": "https://ops.example.invalid/api/v1"}, true, "HTTP(S)"},
		{"server_with_query", map[string]any{"server": "https://ops.example.invalid?x=1"}, true, "HTTP(S)"},
		{"server_with_empty_query", map[string]any{"server": "https://ops.example.invalid?"}, true, "HTTP(S)"},
		{"server_with_fragment", map[string]any{"server": "https://ops.example.invalid#frag"}, true, "HTTP(S)"},
		{"server_empty_host", map[string]any{"server": "https://"}, true, "HTTP(S)"},
		{"server_relative", map[string]any{"server": "/api/v1"}, true, "HTTP(S)"},
		{"unknown_extra_field", map[string]any{"extra": "unexpected"}, false, "JSON"},
		{"version_missing", map[string]any{"version": nil}, false, ""},
		{"version_zero", map[string]any{"version": 0}, false, ""},
		{"version_v2", map[string]any{"version": 2}, false, ""},
		{"id_empty", map[string]any{"id": ""}, false, ""},
		{"id_traversal", map[string]any{"id": "../escape"}, false, ""},
		{"id_dotdot", map[string]any{"id": ".."}, false, ""},
		{"id_control_char", map[string]any{"id": "enroll\nid"}, false, ""},
		{"id_too_long", map[string]any{"id": strings.Repeat("a", 129)}, false, ""},
		{"nodeId_empty", map[string]any{"nodeId": ""}, false, ""},
		{"nodeId_slash", map[string]any{"nodeId": "node/1"}, false, ""},
		{"nodeId_too_long", map[string]any{"nodeId": strings.Repeat("n", 129)}, false, ""},
		{"name_empty", map[string]any{"name": ""}, false, ""},
		{"name_backslash", map[string]any{"name": `host\name`}, false, ""},
		{"name_too_long", map[string]any{"name": strings.Repeat("h", 254)}, false, ""},
		{"environment_empty", map[string]any{"environment": ""}, false, ""},
		{"environment_slash", map[string]any{"environment": "prod/sub"}, false, ""},
		{"environment_too_long", map[string]any{"environment": strings.Repeat("e", 129)}, false, ""},
		{"expiresAt_missing", map[string]any{"expiresAt": nil}, false, ""},
		{"expiresAt_zero", map[string]any{"expiresAt": "0001-01-01T00:00:00Z"}, false, ""},
		{"expiresAt_bad_format", map[string]any{"expiresAt": "2026/12/14 12:15:00"}, false, "JSON"},
		{"token_empty", map[string]any{"token": ""}, false, ""},
		{"token_too_short_31", map[string]any{"token": strings.Repeat("a", 31)}, false, ""},
		{"token_too_long_513", map[string]any{"token": strings.Repeat("a", 513)}, false, ""},
		{"token_with_space", map[string]any{"token": "0123456789abcdef 0123456789abcdef"}, false, ""},
		{"token_with_newline", map[string]any{"token": "0123456789abcdef\n0123456789abcdef"}, false, ""},
		{"token_non_ascii", map[string]any{"token": strings.Repeat("a", 31) + "中"}, false, ""},
		{"address_empty", map[string]any{"address": ""}, false, "IP"},
		{"address_hostname", map[string]any{"address": "app-node-01.example.invalid"}, false, "IP"},
		{"address_cidr", map[string]any{"address": "192.0.2.10/24"}, false, "IP"},
		{"address_invalid_octets", map[string]any{"address": "999.999.999.999"}, false, "IP"},
	}
	for _, tc := range badCases {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			raw := marshalJSON(t, makeTicketMap(tc.overrides))
			_, err := enroll.ReadTicketForTest("-", bytes.NewReader(raw), tc.allowHTTP)
			if err == nil {
				t.Fatalf("case %s unexpectedly accepted", tc.name)
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("case %s error = %q, want substring %q", tc.name, err.Error(), tc.wantSub)
			}
			assertNoSecretLeak(t, "case "+tc.name, err.Error(), syntheticTicketToken)
		})
	}

	// VerifyHost rejects unspecified, multicast, zoned, foreign IP, and mismatched hostname.
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatalf("os.Hostname: %v", err)
	}
	for _, tc := range []struct {
		name    string
		host    string
		address string
	}{
		{"unspecified_v4", hostname, "0.0.0.0"},
		{"unspecified_v6", hostname, "::"},
		{"multicast_v4", hostname, "224.0.0.1"},
		{"ipv6_zone", hostname, "fe80::1%lo"},
		{"unowned_test_net_ip", hostname, "192.0.2.10"},
		{"wrong_hostname", "unrelated-host.example.invalid", "127.0.0.1"},
	} {
		t.Run("verify_host_reject/"+tc.name, func(t *testing.T) {
			if err := enroll.VerifyHost(tc.host, tc.address); err == nil {
				t.Fatalf("VerifyHost(%q, %q) unexpectedly succeeded", tc.host, tc.address)
			}
		})
	}
}

func TestEnrollForegroundAndErrorNoSecretLeak(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatalf("os.Hostname: %v", err)
	}
	digest, err := enroll.CurrentAgentDigest()
	if err != nil {
		t.Fatalf("CurrentAgentDigest: %v", err)
	}

	newStateDir := func(t *testing.T) string {
		t.Helper()
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		dir := filepath.Join(base, "state")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatalf("mkdir state: %v", err)
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatalf("chmod state: %v", err)
		}
		return dir
	}

	runControlledEnroll := func(t *testing.T, mode string) {
		t.Helper()
		var (
			mu           sync.Mutex
			claimCount   int
			observeCount int
			claimedHash  string
			observedKey  string
		)
		const (
			enrollID = "enroll-ctrl-0001"
			nodeID   = "node-ctrl-0001"
			envSlug  = "staging"
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Path {
			case agentproto.EnrollClaimPath:
				if r.Method != http.MethodPost {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				if got := r.Header.Get("Authorization"); got != "Bearer "+syntheticTicketToken {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if r.Header.Get("X-Node-ID") != "" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var in agentproto.EnrollClaim
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if in.ID != enrollID || in.Name != hostname || in.Address != "127.0.0.1" ||
					in.AgentSHA256 != digest || !transport.LowercaseDigest(in.CredentialHash) ||
					in.CredentialHash == enroll.DigestText(syntheticTicketToken) {
					w.WriteHeader(http.StatusConflict)
					return
				}
				claimCount++
				claimedHash = in.CredentialHash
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
				if r.Method != http.MethodPost {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				if r.Header.Get("X-Node-ID") != nodeID {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				cred, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
				if !ok || enroll.DigestText(cred) != claimedHash || cred == syntheticTicketToken {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				var in agentproto.EnrollObserve
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if in.ID != enrollID || in.Name != hostname || in.Address != "127.0.0.1" || in.AgentSHA256 != digest {
					w.WriteHeader(http.StatusConflict)
					return
				}
				observeCount++
				observedKey = cred
				_ = json.NewEncoder(w).Encode(agentproto.EnrollRecord{
					ID:          enrollID,
					NodeID:      nodeID,
					Name:        hostname,
					Address:     "127.0.0.1",
					Environment: envSlug,
					Status:      "online",
					ExpiresAt:   time.Now().Add(15 * time.Minute).UTC(),
				})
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
			Token:       syntheticTicketToken,
		}
		ticketBytes := marshalJSON(t, ticket)
		stateDir := newStateDir(t)

		var (
			opts  = enroll.EnrollmentOptions{StateDir: stateDir, Foreground: true}
			input io.Reader
		)
		switch mode {
		case "file_0600":
			p := filepath.Join(t.TempDir(), "enroll-ticket.json")
			writeFileWithExactMode(t, p, ticketBytes, 0600)
			opts.TicketFile = p
		case "pipe_dash":
			opts.TicketFile = "-"
			input = bytes.NewReader(ticketBytes)
		case "pipe_empty":
			opts.TicketFile = ""
			input = bytes.NewReader(ticketBytes)
		default:
			t.Fatalf("unknown mode %s", mode)
		}

		var out bytes.Buffer
		var runnerCalled bool
		err := enroll.Enroll(context.Background(), opts, input, &out, func(ctx context.Context, agentOpts transport.Options) error {
			runnerCalled = true
			profile, err := enroll.ApplyProfile(&agentOpts)
			if err != nil {
				return err
			}
			if agentOpts.Token == "" || agentOpts.Token == syntheticTicketToken {
				t.Fatalf("ApplyProfile injected missing or bootstrap token")
			}
			return enroll.Confirm(ctx, agentOpts.EnrollmentDir, profile)
		})
		if err != nil {
			t.Fatalf("Enroll(%s) failed: %v", mode, err)
		}
		if !runnerCalled {
			t.Fatalf("Enroll(%s) did not invoke foreground runAgent callback", mode)
		}

		mu.Lock()
		gotClaims, gotObserves, gotCred := claimCount, observeCount, observedKey
		mu.Unlock()
		if gotClaims != 1 || gotObserves != 1 {
			t.Fatalf("Enroll(%s) claim=%d observe=%d, want 1 and 1", mode, gotClaims, gotObserves)
		}

		// Persisted enrollment.json MUST be 0600, phase=online, and contain ZERO bootstrap token.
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
		assertNoSecretLeak(t, "enrollment.json", string(rawProfile), syntheticTicketToken)
		profile, err := enroll.ReadProfile(stateDir)
		if err != nil {
			t.Fatalf("ReadProfile: %v", err)
		}
		if profile.Phase != "online" || profile.Credential != gotCred {
			t.Fatalf("profile phase=%q credMatch=%t, want online & true", profile.Phase, profile.Credential == gotCred)
		}
		assertNoSecretLeak(t, "stdout "+mode, out.String(), syntheticTicketToken, gotCred)
	}

	for _, mode := range []string{"file_0600", "pipe_dash", "pipe_empty"} {
		t.Run("valid/"+mode, func(t *testing.T) { runControlledEnroll(t, mode) })
	}

	// --system + --foreground conflict MUST fail before touching ticket or network.
	t.Run("reject/system_and_foreground", func(t *testing.T) {
		var out bytes.Buffer
		err := enroll.Enroll(context.Background(), enroll.EnrollmentOptions{
			StateDir:   newStateDir(t),
			TicketFile: filepath.Join(t.TempDir(), "does-not-exist.json"),
			System:     true,
			Foreground: true,
		}, nil, &out, nil)
		if err == nil || !strings.Contains(err.Error(), "--system") {
			t.Fatalf("expected --system/--foreground conflict error, got %v", err)
		}
	})

	// Non-loopback HTTP ticket without --allow-http MUST fail before any dial and never echo token.
	t.Run("reject/non_loopback_http_no_downgrade", func(t *testing.T) {
		ticketBytes := marshalJSON(t, makeTicketMap(map[string]any{
			"server":  "http://192.0.2.10:17880",
			"name":    hostname,
			"address": "127.0.0.1",
		}))
		var out bytes.Buffer
		err := enroll.Enroll(context.Background(), enroll.EnrollmentOptions{
			StateDir:   newStateDir(t),
			TicketFile: "-",
			Foreground: true,
			AllowHTTP:  false,
		}, bytes.NewReader(ticketBytes), &out, nil)
		if err == nil || !strings.Contains(err.Error(), "--allow-http") {
			t.Fatalf("expected --allow-http rejection, got %v", err)
		}
		assertNoSecretLeak(t, "downgrade error", err.Error(), syntheticTicketToken)
		assertNoSecretLeak(t, "downgrade stdout", out.String(), syntheticTicketToken)
	})

	// HTTP error mapping & redirect refusal MUST never follow redirects or leak secrets.
	errorCases := []struct {
		name    string
		status  int
		body    string
		wantSub string
	}{
		{"http_401", http.StatusUnauthorized, `{"error":"` + syntheticTicketToken + `"}`, "HTTP 401"},
		{"http_403", http.StatusForbidden, `{"error":"` + syntheticTicketToken + `"}`, "HTTP 403"},
		{"http_409", http.StatusConflict, `{"error":"` + syntheticTicketToken + `"}`, "HTTP 409"},
		{"http_410", http.StatusGone, `{"error":"` + syntheticTicketToken + `"}`, "HTTP 410"},
		{"http_500", http.StatusInternalServerError, `{"error":"` + syntheticTicketToken + `"}`, "HTTP 500"},
		{"redirect_302_not_followed", http.StatusFound, "", "HTTP 302"},
		{"invalid_receipt_json", http.StatusOK, "not-json-" + syntheticTicketToken, "无效的回执"},
	}
	for _, tc := range errorCases {
		t.Run("server_error/"+tc.name, func(t *testing.T) {
			var redirectTargetHits int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirected" {
					redirectTargetHits++
					w.WriteHeader(http.StatusOK)
					return
				}
				if tc.status == http.StatusFound {
					w.Header().Set("Location", "/redirected")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			stateDir := newStateDir(t)
			ticketBytes := marshalJSON(t, agentproto.EnrollTicket{
				Version:     1,
				Server:      srv.URL,
				ID:          "enroll-err-0001",
				NodeID:      "node-err-0001",
				Name:        hostname,
				Address:     "127.0.0.1",
				Environment: "staging",
				ExpiresAt:   time.Now().Add(15 * time.Minute).UTC(),
				Token:       syntheticTicketToken,
			})
			var out bytes.Buffer
			err := enroll.Enroll(context.Background(), enroll.EnrollmentOptions{
				StateDir:   stateDir,
				TicketFile: "-",
				Foreground: true,
			}, bytes.NewReader(ticketBytes), &out, nil)
			if err == nil {
				t.Fatalf("case %s unexpectedly succeeded", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("case %s error = %q, want substring %q", tc.name, err.Error(), tc.wantSub)
			}
			if redirectTargetHits != 0 {
				t.Fatalf("case %s followed redirect %d times", tc.name, redirectTargetHits)
			}
			var savedCred string
			if p, rErr := enroll.ReadProfile(stateDir); rErr == nil {
				savedCred = p.Credential
			}
			assertNoSecretLeak(t, "error "+tc.name, err.Error(), syntheticTicketToken, savedCred)
			assertNoSecretLeak(t, "stdout "+tc.name, out.String(), syntheticTicketToken, savedCred)
		})
	}
}
