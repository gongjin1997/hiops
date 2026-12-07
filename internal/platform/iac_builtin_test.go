package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"liveops/internal/legacyappmodel"
	"liveops/internal/nodeagent"
	"liveops/internal/nodeoperation"
)

type builtinTestResponse struct {
	Code string            `json:"code"`
	Msg  string            `json:"msg"`
	Data map[string]string `json:"data"`
}

func callIACBuiltin(t *testing.T, ctx context.Context, handler http.Handler, cookie *http.Cookie, key, agent, command string, hosts ...string) builtinTestResponse {
	t.Helper()
	body, err := json.Marshal(map[string]any{"hosts": hosts, "command": command, "agent": agent})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, legacyappmodel.IACExecScriptPath, bytes.NewReader(body))
	r.AddCookie(cookie)
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var result builtinTestResponse
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusOK {
		t.Fatalf("script route HTTP %d, %q, %v", w.Code, w.Body.String(), err)
	}
	return result
}

func TestIACBuiltinSynchronousAgentPostgres(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	const first, second = "fixture-check-one", "fixture-check-two"
	hosts := []string{first, second}
	nodes := []struct{ name, address, token string }{{first, "192.0.2.91", strings.Repeat("a7", 24)}, {second, "192.0.2.92", strings.Repeat("b8", 24)}}
	for _, node := range nodes {
		if _, err := db.Exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash,last_seen)
 VALUES($1,'main',$1,'staging',$2,$3,clock_timestamp())`, node.name, node.address, tokenDigest(node.token)); err != nil {
			t.Fatal(err)
		}
	}
	api := httptest.NewServer(h)
	defer api.Close()
	agents, stop := context.WithCancel(t.Context())
	var finished []chan error
	for _, node := range nodes {
		done := make(chan error, 1)
		finished = append(finished, done)
		opts := nodeagent.Options{ServerURL: api.URL, NodeID: node.name, Token: node.token, Root: t.TempDir(), PollInterval: 25 * time.Millisecond}
		go func() { done <- nodeagent.Run(agents, opts) }()
	}
	defer func() {
		stop()
		for _, done := range finished {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}()
	for index, command := range []string{"hostname", "uptime", "uname -m", "uname -s"} {
		mode := ""
		if index != 0 {
			mode = "go"
		}
		t.Run(command, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			result := callIACBuiltin(t, ctx, h, admin, "fixed-"+command, mode, command, hosts...)
			if result.Code != "200" || len(result.Data) != 2 || result.Data[first] == "" || result.Data[second] == "" {
				t.Fatalf("missing real receipt for %s: %+v", command, result)
			}
			if command == "hostname" {
				hostname, err := os.Hostname()
				if err != nil || result.Data[first] != hostname || result.Data[second] != hostname {
					t.Fatal("hostname did not come from the Agent OS identity", result, err)
				}
			}
			if command == "uname -s" && (result.Data[first] != "Linux" || result.Data[second] != "Linux") {
				t.Fatal("uname did not reach the real node check", result)
			}
			resumed := callIACBuiltin(t, ctx, h, admin, "fixed-"+command, mode, command, second, first)
			if resumed.Code != "200" || resumed.Data[first] != result.Data[first] || resumed.Data[second] != result.Data[second] {
				t.Fatalf("retry changed original host receipts: %+v %+v", result, resumed)
			}
		})
	}
	for _, denied := range []struct{ key, mode, command, host string }{
		{"fixed-hostname", "go", "uname -s", first},
		{"", "go", "hostname; uname -s", first},
		{"", "go", " hostname", first},
		{"", "go", "hostname", "unregistered"},
		{"", "saltstack", "hostname", first},
	} {
		res := callIACBuiltin(t, t.Context(), h, admin, denied.key, denied.mode, denied.command, denied.host)
		if res.Code != "201" || res.Data != nil {
			t.Fatal("malformed, conflicting or unregistered operation succeeded", res)
		}
	}
	var jobs, receipts int
	if err := db.QueryRow(`SELECT count(*) FROM liveops_basic_jobs WHERE starts_with(fingerprint,$1)`, iacBuiltinFingerprint).Scan(&jobs); err != nil || jobs != 4 {
		t.Fatal("retry or denial created a duplicate job", jobs, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM liveops_basic_targets t JOIN liveops_basic_jobs j ON j.job=t.job WHERE starts_with(j.fingerprint,$1) AND t.status='success' AND t.lease_hash IS NOT NULL`, iacBuiltinFingerprint).Scan(&receipts); err != nil || receipts != 8 {
		t.Fatal("real receipt count differs from the requested node count", receipts, err)
	}
	identityRequest(t, h, "PUT", "/liveops/api/v1/projects/main/operation-risk/policy/"+riskRunScript,
		map[string]bool{"enabled": true}, admin, 200, nil)
	blocked := callIACBuiltin(t, t.Context(), h, admin, "approval-required", "go", "hostname", first)
	if blocked.Code != "201" || blocked.Data != nil || !strings.Contains(blocked.Msg, "已批准的风控编号") {
		t.Fatal("a fixed check bypassed the script risk approval", blocked)
	}
}

func TestIACBuiltinMissingReceiptAndRevokedHandoffPostgres(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	const name = "fixture-revoked-node"
	token := strings.Repeat("1c", 24)
	if _, err := db.Exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash,last_seen)
 VALUES($1,'main',$1,'staging','192.0.2.73',$2,clock_timestamp())`, name, tokenDigest(token)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	res := callIACBuiltin(t, ctx, h, admin, "waiting", "go", "hostname", name)
	cancel()
	if res.Code != "201" || res.Data != nil {
		t.Fatal("request without a receipt invented success", res)
	}
	var job string
	if err := db.QueryRow(`SELECT job FROM liveops_basic_jobs WHERE starts_with(fingerprint,$1)`, iacBuiltinFingerprint).Scan(&job); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM memberships WHERE project_id='main' AND user_id=(SELECT requester FROM liveops_basic_jobs WHERE job=$1)`, job); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, nodeoperation.Prefix+"claim", nil)
	r.Header.Set("X-Node-ID", name)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var claimed struct{ Work *nodeoperation.Work }
	if err := json.Unmarshal(w.Body.Bytes(), &claimed); err != nil || w.Code != 200 || claimed.Work != nil {
		t.Fatal("revoked actor still handed work to an otherwise legitimate node", w.Body.String(), err)
	}
	var status string
	var lease bool
	if err := db.QueryRow(`SELECT status, lease_hash IS NOT NULL FROM liveops_basic_targets WHERE job=$1`, job).Scan(&status, &lease); err != nil || status != "fail" || lease {
		t.Fatal("revoked assignment incorrectly left a receipt or lease", status, lease, err)
	}
	if _, err := s.readIACBuiltinResults(t.Context(), job, "other-project", "main", "foreign", []string{name}); err == nil {
		t.Fatal("out-of-environment receipt query succeeded")
	} else {
		var expected legacyappmodel.IACScriptRejection
		if !errors.As(err, &expected) {
			t.Fatal(err)
		}
	}
}
