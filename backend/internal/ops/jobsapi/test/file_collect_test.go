package jobsapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/agent/operation"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

// same tests can reproduce the old empty-success behavior on the base.
const (
	collectPath          = "/opt/hiops/files/collect/report.txt"
	collectionCapability = "X-HiOPS-Collection"
	collectionVersion    = "frames-v1"
	collectionUser       = "X-HiOPS-Collection-User"
	collectionPrefix     = "ops-collect-v1/"
)

type collectionReceipt struct {
	Size      int64                      `json:"size"`
	SHA256    string                     `json:"sha256"`
	NodeUser  string                     `json:"nodeUser"`
	Range     agentproto.CollectionRange `json:"range"`
	Download  string                     `json:"download"`
	ExpiresAt time.Time                  `json:"expiresAt"`
}

type collectMap map[string]any

func collectURL(h *sampleproduct.ClusterHarness) string {
	return "/api/v1/environments/" + h.EnvID + "/ops/file-collect"
}

// collectRefused expects a write to be refused because of one named field.
func collectRefused(t *testing.T, h *sampleproduct.ClusterHarness, method, url string, body any, field string) {
	t.Helper()
	if raw := collectRequest(t, h, method, url, body, nil, 422, nil); !bytes.Contains(raw, []byte(`"field":"`+field+`"`)) {
		t.Fatalf("want a refusal of %s, got %s", field, raw)
	}
}

func collectRequest(t *testing.T, h *sampleproduct.ClusterHarness, method, url string, body any, headers map[string]string, code int, out any) []byte {
	t.Helper()
	if method == http.MethodPost && strings.HasSuffix(url, "/ops/file-collect") {
		if _, explicit := headers[httpx.IdempotencyKeyHeader]; !explicit {
			h := map[string]string{httpx.IdempotencyKeyHeader: store.UID()}
			for k, v := range headers {
				h[k] = v
			}
			headers = h
		}
	}
	res := h.DoRaw(method, url, body, headers)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != code {
		var run execution.Run
		_ = json.Unmarshal(data, &run)
		if run.Status == "succeeded" && len(run.Steps) == 1 && run.Steps[0].ExecutorType == "startStep" {
			t.Fatalf("false success: HTTP %d, startStep with no host file", res.StatusCode)
		}
		t.Fatalf("HTTP %d want %d", res.StatusCode, code)
	}
	if code >= 400 && (bytes.Contains(data, []byte("private-marker")) || bytes.Contains(data, []byte(collectPath))) {
		t.Fatal("input in denial")
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		t.Fatal("invalid JSON")
	}
	return data
}

func TestOpsCollectNoControlSuccessPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	url := collectURL(h)
	body := collectMap{"name": "private-marker", "hosts": []string{"sample-missing"}, "path": collectPath}
	before := snapshotOpsDB(t, t.Context(), h.DB)
	collectRequest(t, h, "POST", url, body, map[string]string{httpx.IdempotencyKeyHeader: ""}, http.StatusBadRequest, nil)
	var denied g05ErrorEnvelope
	collectRequest(t, h, http.MethodPost, url, body, nil, 422, &denied)
	if denied.Error.Code != httpx.ErrCodeValidationFailed || len(denied.Error.Details.Fields) == 0 || denied.Error.Details.Fields[0].Field != "hosts" {
		t.Fatal("missing hosts location")
	}
	body["executeUser"] = "sampleoperator"
	invalid := collectRequest(t, h, "POST", url, body, nil, 422, nil)
	assertG05Validation(t, "collect-account", 422, invalid, []string{"body"}, "sampleoperator")
	if before != snapshotOpsDB(t, t.Context(), h.DB) {
		t.Fatal("rejection created execution or audit")
	}
}

func TestOpsCollectProductionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var env struct{ ID string }
	h.API("POST", "/api/v1/system/environments", collectMap{"name": "collect-prod", "class": "production", "stageRoot": t.TempDir()}, 201, &env)
	url := "/api/v1/environments/" + env.ID + "/ops/file-collect"
	before := snapshotOpsDB(t, t.Context(), h.DB)
	for _, name := range []string{"", "wrong", "collect-prod"} {
		var failure g05ErrorEnvelope
		collectRequest(t, h, "POST", url, collectMap{"hosts": []string{"missing"}, "path": collectPath, "confirmEnvironment": name}, nil, 422, &failure)
		if (name != "collect-prod") != (failure.Error.Code == httpx.ErrCodeProductionConfirmRequired) {
			t.Fatal("production confirmation mismatch")
		}
	}
	if before != snapshotOpsDB(t, t.Context(), h.DB) {
		t.Fatal("confirmation bypass")
	}
	t.Log("missing or wrong production name refused, matching name still requires authorized targets")

	// This is only the production classification of the new isolated fixture.
	// The agent and its synthetic workspace run in the same test process tree.
	local := *h
	local.EnvID = env.ID
	local.EnvName = "collect-prod"
	var registered struct{ ID, Token string }
	node := &sampleproduct.ManagedAgent{Name: "sample-collect", Address: "192.0.2.90",
		RootDir: t.TempDir(), ExchangeDir: t.TempDir(), TokenFile: filepath.Join(t.TempDir(), "agent.token")}
	collectRequest(t, &local, "POST", "/api/v1/environments/"+env.ID+"/nodes", collectMap{"name": node.Name, "address": node.Address}, nil, 201, &registered)
	node.NodeID = registered.ID
	if node.NodeID == "" || registered.Token == "" || os.WriteFile(node.TokenFile, []byte(registered.Token), 0600) != nil {
		t.Fatal("cannot prepare isolated enrollment")
	}
	local.Agents = []*sampleproduct.ManagedAgent{node}
	local.StartAgent(node)
	local.WaitAgentsOnline(20 * time.Second)
	local.UseCollectionStore()
	path := filepath.Join(node.ExchangeDir, local.EnvID, "collect")
	payload := []byte("private-marker-verified")
	if os.MkdirAll(path, 0700) != nil || os.WriteFile(filepath.Join(path, "report.txt"), payload, 0600) != nil {
		t.Fatal("fixture unavailable")
	}
	before = snapshotOpsDB(t, t.Context(), h.DB)
	collectRequest(t, &local, "POST", url, collectMap{"hosts": local.AgentNames(), "path": collectPath, "confirmEnvironment": "wrong"}, nil, 422, nil)
	if before != snapshotOpsDB(t, t.Context(), h.DB) {
		t.Fatal("wrong confirmation created work")
	}
	run := submitRealCollection(t, &local, collectPath)
	if run.Status != execution.StatusSucceeded {
		t.Fatalf("confirmed collection status %s", run.Status)
	}
	link := url + "/" + run.ID + "/targets/" + run.Steps[0].Targets[0].ID + "/download"
	if !bytes.Equal(payload, collectRequest(t, &local, "GET", link, nil, nil, 200, nil)) {
		t.Fatal("confirmed target download mismatch")
	}
	t.Log("isolated production label: wrong name zero work, correct name and real receipt, exact download bytes")
}

func TestOpsCollectRequiresStreamPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	node := registerPeer(t, h, "missing-stream")
	user := node.username
	headers := node.headers()
	headers.Del(agentproto.CollectionHeader)
	res, err := node.client.RequestHeaders(t.Context(), "POST", agentproto.OperationPrefix+"claim", "", nil, headers)
	if err != nil {
		t.Fatal("claim without stream failed")
	}
	res.Body.Close()
	before := snapshotOpsDB(t, t.Context(), h.DB)
	req := collectMap{"hosts": []string{node.host}, "path": collectPath}
	// A caller cannot supply the capability through the ops request.
	var rejection httpx.ErrorEnvelope
	collectRequest(t, h, "POST", collectURL(h), req, map[string]string{collectionCapability: collectionVersion, collectionUser: user}, 409, &rejection)
	if rejection.Error.Code != httpx.ErrCodeGateUnsatisfied {
		t.Fatal("missing capability gate")
	}
	for _, path := range []string{"/outside/private-marker", "/opt/hiops/files/../private-marker", "/opt/hiops/files//private-marker", "/opt/hiops/files/collect/", "/opt/hiops/files"} {
		req["path"] = path
		collectRequest(t, h, "POST", collectURL(h), req, nil, 422, nil)
	}
	req["path"] = collectPath
	req["hosts"] = []string{node.host, node.host}
	collectRequest(t, h, "POST", collectURL(h), req, nil, 422, nil)
	req["hosts"] = []string{node.host, "unregistered"}
	collectRequest(t, h, "POST", collectURL(h), req, nil, 422, nil)
	var clean bool
	if h.EnvDB().QueryRow(`SELECT NOT EXISTS (SELECT 1 FROM ops_jobs WHERE kind='pushfile')`).Scan(&clean) != nil || !clean || snapshotOpsDB(t, t.Context(), h.DB) != before {
		t.Fatal("node without streaming received a collection request")
	}
	t.Log("online node without streaming: 409, zero runs, jobs and success audits")
}

func TestOpsCollectAtomicReceiptPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.UseCollectionStore()
	p := newPeer(t, h, "receipt-node")
	db := h.EnvDB()
	body := collectMap{"hosts": []string{p.host}, "path": collectPath}
	key := map[string]string{httpx.IdempotencyKeyHeader: "collect-receipt"}
	before := snapshotOpsDB(t, t.Context(), db)
	jobSQL(t, db, "ALTER TABLE api_idempotency_keys ADD CONSTRAINT reject_receipt CHECK (false) NOT VALID")
	collectRequest(t, h, "POST", collectURL(h), body, key, 500, nil)
	var clean bool
	err := db.QueryRow(`SELECT NOT EXISTS (SELECT FROM ops_jobs WHERE kind='pushfile')
AND NOT EXISTS (SELECT FROM ops_collection_objects)
AND NOT EXISTS (SELECT FROM exec_target_locks)`).Scan(&clean)
	if err != nil || !clean || before != snapshotOpsDB(t, t.Context(), db) || p.claim(t) != nil {
		t.Fatalf("failed receipt left work, audit, lock or storage reservation: %v", err)
	}
	jobSQL(t, db, "ALTER TABLE api_idempotency_keys DROP CONSTRAINT reject_receipt")
	var run execution.Run
	ack := collectRequest(t, h, "POST", collectURL(h), body, key, 202, &run)
	if run.Status != execution.StatusPending || p.claim(t) != nil {
		t.Fatal("node received work before the scheduler advanced the pending run")
	}
	body["tailBytes"] = 8
	collectRequest(t, h, "POST", collectURL(h), body, key, 409, nil)
	delete(body, "tailBytes")
	refreshCollection(t, h, run.ID)
	if !bytes.Equal(ack, collectRequest(t, h, "POST", collectURL(h), body, key, 202, nil)) || p.claim(t) == nil || p.claim(t) != nil {
		t.Fatal("expected one committed receipt and one node claim")
	}
}

// A peer sends fixture bytes to the real endpoints. Real-agent tests cover filesystem reads.
type collectionPeer struct {
	client              *transport.Client
	username, host, app string
}

func registerPeer(t *testing.T, h *sampleproduct.ClusterHarness, name string) *collectionPeer {
	t.Helper()
	var node struct{ ID, Token string }
	collectRequest(t, h, "POST", "/api/v1/environments/"+h.EnvID+"/nodes", collectMap{"name": name, "address": "192.0.2.77"}, nil, 201, &node)
	c := &transport.Client{Base: h.HTTP.URL, HTTP: h.HTTP.Client(), Opts: transport.Options{NodeID: node.ID, Token: node.Token}}
	if _, err := c.Claim(t.Context(), nil); err != nil {
		t.Fatal("test peer heartbeat failed")
	}
	return &collectionPeer{client: c, username: sampleproduct.CurrentOSUser(t), host: name, app: h.EnvID}
}
func newPeer(t *testing.T, h *sampleproduct.ClusterHarness, name string) *collectionPeer {
	t.Helper()
	p := registerPeer(t, h, name)
	if p.claim(t) != nil {
		t.Fatal("unexpected work before submission")
	}
	return p
}

func (p *collectionPeer) headers() http.Header {
	hdr := http.Header{}
	hdr.Set(collectionCapability, collectionVersion)
	hdr.Set(collectionUser, p.username)
	return hdr
}
func (p *collectionPeer) claimAs(t *testing.T, headers http.Header) *agentproto.OperationWork {
	t.Helper()
	res, err := p.client.RequestHeaders(t.Context(), "POST", agentproto.OperationPrefix+"claim", "", nil, headers)
	if err != nil {
		t.Fatal("test peer claim failed")
	}
	defer res.Body.Close()
	w, err := operation.DecodeBasicOperationClaim(io.LimitReader(res.Body, 32<<10))
	if err != nil {
		t.Fatal(err)
	}
	return w
}
func (p *collectionPeer) claim(t *testing.T) *agentproto.OperationWork {
	t.Helper()
	w := p.claimAs(t, p.headers())
	if w != nil && (w.Path != collectPath || w.User != p.username || w.Kind != "collectFile" || w.Environment != p.app || w.ID == "") {
		t.Fatal("unbound work")
	}
	return w
}
func (p *collectionPeer) file(t *testing.T, w *agentproto.OperationWork, contents []byte, wrong bool) int {
	t.Helper()
	if w == nil || w.Path != collectPath || w.User != sampleproduct.CurrentOSUser(t) {
		t.Fatal("missing file identity")
	}
	return putStream(t.Context(), p, w, contents, wrong)
}

func putStream(ctx context.Context, p *collectionPeer, w *agentproto.OperationWork, data []byte, wrong bool) int {
	headers := p.headers()
	digest := sha256.Sum256(data)
	if wrong {
		digest[0] ^= 1
	}
	headers.Set("X-Content-Sha256", hex.EncodeToString(digest[:]))
	headers.Set(agentproto.CollectionSourceHeader, strconv.Itoa(len(data)))
	headers.Set("Content-Type", "application/octet-stream")
	res, err := p.client.RequestHeaders(ctx, "PUT", agentproto.OperationPrefix+w.ID+"/file", w.Lease, bytes.NewReader(data), headers)
	if err != nil {
		var response *transport.ResponseError
		if errors.As(err, &response) {
			return response.Code
		}
		return 0
	}
	res.Body.Close()
	return res.StatusCode
}

func peerRun(t *testing.T, h *sampleproduct.ClusterHarness, hosts ...string) execution.Run {
	t.Helper()
	var run execution.Run
	body := collectMap{"hosts": hosts, "path": collectPath}
	key := map[string]string{httpx.IdempotencyKeyHeader: "collection-" + strings.Join(hosts, "-")}
	first := collectRequest(t, h, "POST", collectURL(h), body, key, 202, &run)
	replay := collectRequest(t, h, "POST", collectURL(h), body, key, 202, nil)
	if !bytes.Equal(first, replay) || run.Status != execution.StatusPending || len(run.Steps) != 1 || run.Steps[0].ExecutorType != "opsFileCollect" || len(run.Steps[0].Targets) != len(hosts) {
		t.Fatal("false success, replay drift or missing host targets")
	}
	return refreshCollection(t, h, run.ID)
}
func refreshCollection(t *testing.T, h *sampleproduct.ClusterHarness, id string) execution.Run {
	t.Helper()
	if _, err := h.Server.Execution.AdvanceRun(t.Context(), id); err != nil {
		t.Fatal("advance failed")
	}
	var run execution.Run
	raw := collectRequest(t, h, "GET", "/api/v1/environments/"+h.EnvID+"/executions/"+id, nil, nil, 200, &run)
	if bytes.Contains(raw, []byte("private-marker")) {
		t.Fatal("file content leaked in execution")
	}
	return run
}

func TestOpsCollectPeerFilesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.UseCollectionStore()
	a, b := newPeer(t, h, "sample-one"), newPeer(t, h, "sample-two")
	run := peerRun(t, h, a.host, b.host)
	for _, target := range run.Steps[0].Targets {
		want := map[string]string{a.host: a.client.Opts.NodeID, b.host: b.client.Opts.NodeID}
		var node string
		if err := h.EnvDB().QueryRow(`SELECT node_id FROM ops_job_targets WHERE id=$1`, target.ID).Scan(&node); err != nil || node != want[target.TargetKey] {
			t.Fatalf("wrong node for %s: %s %v", target.TargetKey, node, err)
		}
	}
	files := map[string][]byte{a.host: []byte("private-marker-a\x00\n"), b.host: []byte("private-marker-b\x00\n")}
	for _, p := range []*collectionPeer{a, b} {
		w := p.claim(t)
		if w == nil {
			t.Fatal("no node work")
		}
		if got := p.file(t, w, nil, false); got != 422 {
			t.Fatalf("empty upload HTTP %d", got)
		}
		if got := p.file(t, w, files[p.host], true); got != 422 {
			t.Fatalf("digest mismatch HTTP %d", got)
		}
		if got := p.file(t, w, files[p.host], false); got != 200 {
			t.Fatalf("file receipt HTTP %d", got)
		}
		if got := p.file(t, w, files[p.host], false); got != 200 {
			t.Fatalf("idempotent receipt HTTP %d", got)
		}
	}
	run = refreshCollection(t, h, run.ID)
	if run.Status != execution.StatusSucceeded {
		t.Fatalf("two verified targets status %s", run.Status)
	}
	db := h.EnvDB()
	var safe bool
	if err := h.DB.QueryRow(`SELECT count(*)=1 FROM audit_env_events WHERE environment_id=$1 AND resource_id=$2 AND action='ops.file_collect.create'`, h.EnvID, run.ID).Scan(&safe); err != nil || !safe {
		t.Fatal("unexpected acceptance audit count")
	}
	// The acceptance audit names the file, the nodes and the account each node reads with.
	if err := h.DB.QueryRow(`SELECT bool_and(detail->>'path'=$3 AND detail->'hosts'=jsonb_build_array($4::text,$5::text)
 AND detail->'nodeUsers'->>$4=$6 AND detail->'nodeUsers'->>$5=$7) FROM audit_env_events
 WHERE environment_id=$1 AND resource_id=$2 AND action='ops.file_collect.create'`,
		h.EnvID, run.ID, collectPath, a.host, b.host, a.username, b.username).Scan(&safe); err != nil || !safe {
		t.Fatal("acceptance audit misses the file, nodes or node accounts")
	}
	if err := db.QueryRow(`SELECT count(*)=2 AND bool_and(j.kind='pushfile' AND j.payload IS NULL AND j.parameters->>'archivePin'<>'')
 AND NOT EXISTS(SELECT 1 FROM delivery_files) FROM ops_jobs j WHERE starts_with(j.fingerprint,$1)`, collectionPrefix).Scan(&safe); err != nil || !safe {
		t.Fatal("unsafe storage or replay created duplicates")
	}
	links := map[string]string{}
	for _, target := range run.Steps[0].Targets {
		var result collectionReceipt
		if target.TargetKind != execution.TargetHost || target.Status != execution.StatusSucceeded || json.Unmarshal(target.Output, &result) != nil {
			t.Fatal("missing host receipt")
		}
		expected := files[target.TargetKey]
		digest := sha256.Sum256(expected)
		if result.SHA256 != hex.EncodeToString(digest[:]) || result.Size != int64(len(expected)) || !result.ExpiresAt.After(time.Now()) || result.Download != collectURL(h)+"/"+run.ID+"/targets/"+target.ID+"/download" {
			t.Fatal("digest or ownership mismatch")
		}
		if result.Range != (agentproto.CollectionRange{Mode: "full", SourceSize: result.Size, Length: result.Size}) {
			t.Fatal("missing or inconsistent full-file range")
		}
		if result.NodeUser != a.username {
			t.Fatalf("node account %q not reported", result.NodeUser)
		}
		links[target.TargetKey] = result.Download
		raw := collectRequest(t, h, "GET", result.Download, nil, map[string]string{"appid": "other"}, 200, nil)
		if !bytes.Equal(expected, raw) {
			t.Fatal("download bytes mismatch")
		}
		collectRequest(t, h, "GET", strings.Replace(result.Download, run.ID, "other-run", 1), nil, nil, 404, nil)
		collectRequest(t, h, "GET", strings.Replace(result.Download, h.EnvID, "main", 1), nil, nil, 404, nil)
	}
	other := collectionMember(t, h, "collect-other", "operate")
	collectRequest(t, other, "GET", links[a.host], nil, nil, 404, nil)
	reader := collectionMember(t, h, "collect-reader", "read")
	collectRequest(t, reader, "GET", links[a.host], nil, nil, 403, nil)
	collectRequest(t, reader, "POST", collectURL(h), collectMap{"hosts": []string{a.host}, "path": collectPath}, nil, 403, nil)
	if _, err := db.Exec(`UPDATE ops_job_targets SET finished_at=now()-interval '25 hours' WHERE node_name=$1`, a.host); err != nil {
		t.Fatal(err)
	}
	collectRequest(t, h, "GET", links[a.host], nil, nil, 410, nil)
	collectRequest(t, h, "GET", links[b.host], nil, nil, 200, nil)
	t.Log("local test peers, two files matched per-host digest, bytes, size and node account, bad upload refused, replay stable, cross-run/environment 404, expired 410")
}

func collectionMember(t *testing.T, h *sampleproduct.ClusterHarness, name, level string) *sampleproduct.ClusterHarness {
	t.Helper()
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	collectRequest(t, h, "POST", "/api/v1/accounts", collectMap{"username": name, "name": name}, nil, 201, &account)
	member := "/api/v1/system/environments/" + h.EnvID + "/members/" + account.Account.ID
	collectRequest(t, h, "PUT", member, collectMap{"level": level}, nil, 200, nil)
	other := *h
	login := func(pass string) {
		other.AdminCookie, other.CSRFCookie = nil, nil
		res := other.DoRaw("POST", "/api/v1/login", collectMap{"username": name, "password": pass}, nil)
		defer res.Body.Close()
		for _, c := range res.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				other.AdminCookie = c
			case httpx.CSRFCookieName:
				other.CSRFCookie = c
			}
		}
		if res.StatusCode != 200 || other.AdminCookie == nil || other.CSRFCookie == nil {
			t.Fatal("sample login failed")
		}
	}
	login(account.TemporaryPassword)
	replacement := "Test!6" + account.Account.ID
	collectRequest(t, &other, "POST", "/api/v1/me/password", collectMap{"current": account.TemporaryPassword, "new": replacement}, nil, 200, nil)
	login(replacement)
	return &other
}

func TestOpsCollectFailedHostPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.UseCollectionStore()
	a, b := newPeer(t, h, "success-host"), newPeer(t, h, "missing-host")
	c, d := newPeer(t, h, "absent-host"), newPeer(t, h, "denied-host")
	run := peerRun(t, h, a.host, b.host, c.host, d.host)
	ok, missing, absent, denied := a.claim(t), b.claim(t), c.claim(t), d.claim(t)
	if ok == nil || missing == nil || absent == nil || denied == nil {
		t.Fatal("claim failed")
	}
	if got := a.file(t, missing, []byte("private-marker"), false); got != 404 {
		t.Fatalf("wrong host accepted %d", got)
	}
	if got := a.file(t, ok, []byte("private-marker"), false); got != 200 {
		t.Fatalf("expected complete receipt %d", got)
	}
	result := func(p *collectionPeer, w *agentproto.OperationWork, success bool, message string) int {
		raw, _ := json.Marshal(agentproto.OperationResult{Success: success, Message: message})
		res, err := p.client.Request(t.Context(), "POST", agentproto.OperationPrefix+w.ID+"/result", w.Lease, bytes.NewReader(raw))
		if err != nil {
			var remote *transport.ResponseError
			if errors.As(err, &remote) {
				return remote.Code
			}
			t.Fatal("result transport failed")
		}
		res.Body.Close()
		return res.StatusCode
	}
	if got := result(b, missing, true, "private-marker"); got != 422 {
		t.Fatalf("missing file reported as success %d", got)
	}
	// The node's listed reasons reach the execution detail; any other text
	// from a node, which could name a path, is replaced.
	failures := map[string]struct {
		p       *collectionPeer
		w       *agentproto.OperationWork
		message string
		shown   string
	}{
		b.host: {b, missing, "private-marker", "受管节点未返回已核验的文件"},
		c.host: {c, absent, agentproto.CollectionFailMissing, agentproto.CollectionFailMissing},
		d.host: {d, denied, agentproto.CollectionReadDenied(d.username), agentproto.CollectionReadDenied(d.username)},
	}
	for host, f := range failures {
		if got := result(f.p, f.w, false, f.message); got != 200 {
			t.Fatalf("failure on %s not recorded %d", host, got)
		}
	}
	run = refreshCollection(t, h, run.ID)
	if run.Status != execution.StatusFailed {
		t.Fatalf("missing file outcome %s", run.Status)
	}
	for _, target := range run.Steps[0].Targets {
		if target.TargetKey == a.host {
			if target.Status != execution.StatusSucceeded {
				t.Fatal("success host lost")
			}
		} else if target.Status != execution.StatusFailed || bytes.Contains(target.Output, []byte("download")) {
			t.Fatal("failed host has a download")
		} else if want := "未获得当前主机已核验的文件：" + failures[target.TargetKey].shown; target.ErrorMessage != want {
			t.Fatalf("host %s shows %q, want %q", target.TargetKey, target.ErrorMessage, want)
		}
	}
	collectRequest(t, h, "GET", collectURL(h)+"/"+run.ID+"/targets/"+missing.ID+"/download", nil, nil, 404, nil)
	if _, err := h.Server.Execution.RetryRun(t.Context(), h.EnvID, run.ID, execution.ResolutionInput{ActorID: run.Actor}); err == nil {
		t.Fatal("implicit replay bypassed fresh authorization")
	}
	t.Log("wrong node 404, missing file success rejected 422, one success and three failures, node reasons shown, other text replaced, run failed, no failed-target download")
}

func TestOpsCollectInvalidationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.UseCollectionStore()
	peer := newPeer(t, h, "only-node")
	operator := collectionMember(t, h, "collect-worker", "operate")
	run := peerRun(t, operator, peer.host)
	w := peer.claim(t)
	if w == nil {
		t.Fatal("missing claim")
	}
	if code := peer.readStatus(t, w); code != 200 {
		t.Fatalf("authorized read check HTTP %d", code)
	}
	if _, err := h.Server.Execution.ConfirmSucceeded(t.Context(), h.EnvID, run.ID, execution.ResolutionInput{ActorID: run.Actor, Rationale: "manual"}); err == nil {
		t.Fatal("manual success without file")
	}
	collectRequest(t, h, "DELETE", "/api/v1/system/environments/"+h.EnvID+"/members/"+run.Actor, nil, nil, 200, nil)
	if code := peer.readStatus(t, w); code != 403 {
		t.Fatalf("revoked read check HTTP %d", code)
	}
	if code := peer.file(t, w, []byte("private-marker"), false); code != 422 {
		t.Fatalf("revoked upload %d", code)
	}
	run = refreshCollection(t, h, run.ID)
	if run.Status != execution.StatusFailed {
		t.Fatalf("revoked run=%s", run.Status)
	}
	var clean bool
	if h.EnvDB().QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM ops_jobs WHERE payload IS NOT NULL)`).Scan(&clean) != nil || !clean {
		t.Fatal("archive after revocation")
	}
	t.Log("after claim read check 200, revocation read check 403, no upload or archive")
}

func TestOpsCollectNoBypassPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.UseCollectionStore()
	peer := newPeer(t, h, "cancel-test")

	req := collectMap{"hosts": []string{peer.host}, "path": collectPath}
	collectRequest(t, h, "POST", "/api/v1/environments/"+h.EnvID+"/executions", collectMap{"kind": execution.KindOpsJob, "steps": []collectMap{{"stepKey": "file-collect", "executorType": "opsFileCollect", "input": req}}}, nil, 422, nil)
	run := peerRun(t, h, peer.host)
	s := h.Server.Execution
	if _, err := s.CancelRun(t.Context(), h.EnvID, run.ID, execution.ResolutionInput{ActorID: run.Actor}); err != nil {
		t.Fatal("cancel failed")
	}
	if peer.claim(t) != nil {
		t.Fatal("cancelled work delivered")
	}
	run = refreshCollection(t, h, run.ID)
	if run.Status == execution.StatusSucceeded || run.Status == execution.StatusRunning {
		t.Fatalf("cancelled status %s", run.Status)
	}
	t.Log("generic execution, legacy control step and cancelled handoff rejected")
}

func TestOpsCollectDamagedArchivePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	backend := h.UseCollectionStore()
	a, b := newPeer(t, h, "tamper-test"), newPeer(t, h, "retire-test")
	run := peerRun(t, h, a.host, b.host)
	wa, wb := a.claim(t), b.claim(t)
	if a.file(t, wa, []byte("private-marker"), false) != 200 || b.file(t, wb, []byte("private-marker"), false) != 200 {
		t.Fatal("upload failed")
	}
	var object string
	if err := h.DB.QueryRow("SELECT object_key FROM ops_collection_objects WHERE environment_id=$1 AND target_id=$2", h.EnvID, wa.ID).Scan(&object); err != nil {
		t.Fatal(err)
	}
	backend.Replace(object, nil)
	if got := a.file(t, wa, []byte("private-marker"), false); got != 409 {
		t.Fatalf("receipt replay after archive loss HTTP %d", got)
	}
	run = refreshCollection(t, h, run.ID)
	if run.Status != execution.StatusFailed {
		t.Fatal("missing archive counted as success")
	}
	collectRequest(t, h, "GET", collectURL(h)+"/"+run.ID+"/targets/"+wa.ID+"/download", nil, nil, 404, nil)
	if _, err := h.DB.Exec(`UPDATE node_agents SET disabled_at=now() WHERE id=$1`, b.client.Opts.NodeID); err != nil {
		t.Fatal(err)
	}
	collectRequest(t, h, "GET", collectURL(h)+"/"+run.ID+"/targets/"+wb.ID+"/download", nil, nil, 404, nil)
	t.Log("missing archive blocks replay and success, disabled node revokes download")
}

func TestOpsCollectStaleAndForeignPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	p := newPeer(t, h, "registered-one")
	req := collectMap{"hosts": []string{p.host}, "path": collectPath}
	other := *h
	other.EnvID = "main"
	// The node is registered in this environment only.
	collectRequest(t, &other, "POST", collectURL(&other), req, nil, 422, nil)
	if _, err := h.DB.Exec(`UPDATE node_agents SET last_seen=now()+interval '10 minutes' WHERE id=$1`, p.client.Opts.NodeID); err != nil {
		t.Fatal(err)
	}
	collectRequest(t, h, "POST", collectURL(h), req, nil, 422, nil)
	if _, err := h.DB.Exec(`UPDATE node_agents SET last_seen=now()-interval '10 minutes' WHERE id=$1`, p.client.Opts.NodeID); err != nil {
		t.Fatal(err)
	}
	collectRequest(t, h, "POST", collectURL(h), req, nil, 422, nil)
	// A claim without the collection declaration clears the capability.
	if _, err := p.client.Claim(t.Context(), nil); err != nil {
		t.Fatal("heartbeat failed")
	}
	collectRequest(t, h, "POST", collectURL(h), req, nil, 409, nil)
	var clean bool
	if err := h.EnvDB().QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM ops_jobs WHERE kind='pushfile') AND NOT EXISTS(SELECT 1 FROM exec_steps WHERE executor_type='opsFileCollect')`).Scan(&clean); err != nil || !clean {
		t.Fatal("invalid batch created tasks")
	}
	t.Log("foreign node, stale heartbeat and a node without the collection declaration create no work")
}

func TestOpsCollectExpiredHandoffPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.UseCollectionStore()
	a, b := newPeer(t, h, "late-claim"), newPeer(t, h, "late-upload")
	run := peerRun(t, h, a.host, b.host)
	work := b.claim(t)
	if work == nil {
		t.Fatal("no work before deadline")
	}
	if _, err := h.EnvDB().Exec(`UPDATE ops_jobs SET deadline=clock_timestamp()-interval '1 minute' WHERE starts_with(fingerprint,$1)`, collectionPrefix); err != nil {
		t.Fatal(err)
	}
	if a.claim(t) != nil {
		t.Fatal("expired work delivered")
	}
	if code := b.file(t, work, []byte("private-marker"), false); code != 409 {
		t.Fatalf("late receipt HTTP %d", code)
	}
	run = refreshCollection(t, h, run.ID)
	if run.Status != execution.StatusFailed {
		t.Fatalf("expired handoff status %s", run.Status)
	}
	for _, target := range run.Steps[0].Targets {
		if target.Status == execution.StatusSucceeded || bytes.Contains(target.Output, []byte("download")) {
			t.Fatal("expired target has a success receipt")
		}
		collectRequest(t, h, "GET", collectURL(h)+"/"+run.ID+"/targets/"+target.ID+"/download", nil, nil, 404, nil)
	}
	t.Log("expired claim withheld, late upload 409, both targets without download")
}

func (p *collectionPeer) readStatus(t *testing.T, w *agentproto.OperationWork) int {
	t.Helper()
	res, err := p.client.RequestHeaders(t.Context(), "POST", agentproto.OperationPrefix+w.ID+"/heartbeat", w.Lease, nil, p.headers())
	if err != nil {
		var remote *transport.ResponseError
		if errors.As(err, &remote) {
			return remote.Code
		}
		t.Fatal("read authorization transport failed")
	}
	defer res.Body.Close()
	var ack struct{ Status, CollectionBinding string }
	if json.NewDecoder(res.Body).Decode(&ack) != nil || ack.Status != "running" || len(ack.CollectionBinding) != 64 {
		t.Fatal("missing live read binding")
	}
	return res.StatusCode
}

func submitRealCollection(t *testing.T, h *sampleproduct.ClusterHarness, file string) execution.Run {
	t.Helper()
	req := collectMap{"hosts": h.AgentNames(), "path": file, "confirmEnvironment": h.EnvName}
	// A node can be listed online just before its first claim publishes capabilities.
	key := map[string]string{httpx.IdempotencyKeyHeader: store.UID()}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		response := h.DoRaw("POST", collectURL(h), req, key)
		var run execution.Run
		if response.StatusCode == 409 {
			var denied httpx.ErrorEnvelope
			err := json.NewDecoder(response.Body).Decode(&denied)
			response.Body.Close()
			if err != nil || denied.Error.Code != httpx.ErrCodeGateUnsatisfied {
				t.Fatal("unexpected admission failure")
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		err := json.NewDecoder(response.Body).Decode(&run)
		response.Body.Close()
		if err != nil || response.StatusCode != 202 || run.Status != execution.StatusPending || run.ID == "" || len(run.Steps) != 1 || run.Steps[0].ExecutorType != "opsFileCollect" || len(run.Steps[0].Targets) != len(h.Agents) {
			t.Fatalf("unexpected real-node admission HTTP %d", response.StatusCode)
		}
		for time.Now().Before(deadline) {
			run = refreshCollection(t, h, run.ID)
			if execution.IsTerminalStatus(run.Status) {
				return run
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("real node handoff timed out")
	}
	t.Fatal("service identity or workspace capability unavailable")
	return execution.Run{}
}

func TestOpsCollectRealAgentsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	h.UseCollectionStore()
	// No execution account is registered: each node reads with the account
	// its node program runs as, root included.
	user := sampleproduct.CurrentOSUser(t)
	hosts := h.AgentNames()
	expected := map[string][]byte{}
	dirs := map[string]string{}
	for _, node := range h.Agents {
		dir := filepath.Join(node.ExchangeDir, h.EnvID, "collect")
		dirs[node.Name] = dir
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal("cannot prepare agent sample")
		}
		expected[node.Name] = []byte("private-marker-" + node.Name + "\x00\n")
		if err := os.WriteFile(filepath.Join(dir, "report.txt"), expected[node.Name], 0600); err != nil {
			t.Fatal("cannot prepare agent sample")
		}
	}
	run := submitRealCollection(t, h, collectPath)
	if run.Status != execution.StatusSucceeded || run.FinishedAt == nil || run.Steps[0].FinishedAt == nil {
		t.Fatalf("real run %s", run.Status)
	}
	for _, target := range run.Steps[0].Targets {
		want := expected[target.TargetKey]
		var result collectionReceipt
		if len(want) == 0 || target.Status != execution.StatusSucceeded || json.Unmarshal(target.Output, &result) != nil || result.Download != collectURL(h)+"/"+run.ID+"/targets/"+target.ID+"/download" {
			t.Fatal("invalid real receipt")
		}
		digest := sha256.Sum256(want)
		content := collectRequest(t, h, "GET", result.Download, nil, nil, 200, nil)
		if !bytes.Equal(content, want) || result.SHA256 != hex.EncodeToString(digest[:]) || result.Size != int64(len(want)) {
			t.Fatal("agent bytes or digest mismatch")
		}
		var bound bool
		if err := h.EnvDB().QueryRow(`SELECT j.requester=$1 AND t.receipt->>'fileUser'=$2 AND j.digest=$3 AND t.status='success'
  AND t.lease_hash IS NOT NULL AND t.finished_at IS NOT NULL AND t.node_name=$4 AND j.payload IS NULL AND j.parameters->>'archivePin'<>''
  FROM ops_jobs j JOIN ops_job_targets t ON t.job=j.id WHERE t.id=$5`, run.Actor, user, result.SHA256, target.TargetKey, target.ID).Scan(&bound); err != nil || !bound {
			t.Fatal("missing authenticated agent receipt or sealed bytes")
		}
		delete(expected, target.TargetKey)
	}
	if len(expected) != 0 {
		t.Fatal("missing node receipt")
	}
	t.Log("two real hiops-agent processes: 2/2 authenticated receipts, individual encrypted archives, exact SHA256, size and download bytes")
	// One missing file must fail the run but leave the other real receipt intact.
	if err := os.WriteFile(filepath.Join(dirs[hosts[0]], "partial.txt"), []byte("private-marker"), 0600); err != nil {
		t.Fatal("cannot prepare partial sample")
	}
	run = submitRealCollection(t, h, "/opt/hiops/files/collect/partial.txt")
	if run.Status != execution.StatusFailed {
		t.Fatalf("partial run %s", run.Status)
	}
	for _, tgt := range run.Steps[0].Targets {
		if tgt.TargetKey == hosts[0] {
			if tgt.Status != execution.StatusSucceeded {
				t.Fatal("good receipt lost")
			}
		} else {
			if tgt.Status != execution.StatusFailed || bytes.Contains(tgt.Output, []byte("download")) {
				t.Fatal("missing file did not fail")
			}
			collectRequest(t, h, "GET", collectURL(h)+"/"+run.ID+"/targets/"+tgt.ID+"/download", nil, nil, 404, nil)
		}
	}
	// Links are followed like any ordinary read (2026-12-15).
	reports := map[string][]byte{}
	for name, dir := range dirs {
		if err := os.Symlink("report.txt", filepath.Join(dir, "link.txt")); err != nil {
			t.Fatal("cannot prepare link sample")
		}
		reports[name] = []byte("private-marker-" + name + "\x00\n")
	}
	run = submitRealCollection(t, h, "/opt/hiops/files/collect/link.txt")
	if run.Status != execution.StatusSucceeded {
		t.Fatalf("link run %s", run.Status)
	}
	for _, tgt := range run.Steps[0].Targets {
		var result collectionReceipt
		if tgt.Status != execution.StatusSucceeded || json.Unmarshal(tgt.Output, &result) != nil || result.NodeUser != user ||
			!bytes.Equal(collectRequest(t, h, "GET", result.Download, nil, nil, 200, nil), reports[tgt.TargetKey]) {
			t.Fatal("link target not collected")
		}
	}
	t.Log("real nodes without an execution account: missing file fails run with one valid target, links followed on both nodes")
}
