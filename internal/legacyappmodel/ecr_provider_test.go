package legacyappmodel

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

const ecrFixtureAttempt = "ad7ed8fa117c49c8a39290fbf26f3c81"

var ecrFixtureRepository = ECRRepository{
	ProjectID: "cloud-project", AccountID: "cloud-account", Region: "cloud-region", Partition: "cloud-partition",
	RepoName: "team/fixture", RepoDesc: "测试\nsecond line", Readonly: true, RepoType: "private",
}

func ecrFixtureConfig(endpoint string) ECRProviderConfig {
	repo := ecrFixtureRepository
	return ECRProviderConfig{
		LocalApp: "fixture-app", Endpoint: endpoint, CreateKey: "registered-create", QueryKey: "registered-detail",
		Authorization: "Bearer synthetic-ecr-runtime",
		Scopes:        []ECRScope{{ProjectID: repo.ProjectID, AccountID: repo.AccountID, Region: repo.Region, Partition: repo.Partition}},
	}
}

func ecrTLSFixture(t *testing.T, handler http.HandlerFunc) (*Provider, *httptest.Server) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	provider, err := NewECRProvider("fixture-env", ecrFixtureConfig(server.URL+"/runtime"), roots)
	if err != nil {
		t.Fatal(err)
	}
	return (*Provider)(nil).WithECRProvider(provider), server
}

func TestECRRuntimeWireAndOutcomes(t *testing.T) {
	repo := ecrFixtureRepository
	var approved, hits atomic.Int32
	var response atomic.Value
	type ecrFixtureReply struct {
		code int
		body string
	}
	response.Store(ecrFixtureReply{200, `{"data":{"attributes":{"repoId":"repo-7141"}}}`})
	p, _ := ecrTLSFixture(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/runtime" || r.Header.Get("appid") != "fixture-app" ||
			r.Header.Get("userid") != "actual-actor" || r.Header.Get("Authorization") != "Bearer synthetic-ecr-runtime" ||
			r.Header.Get("project_id") != repo.ProjectID || r.Header.Get("account_id") != repo.AccountID ||
			r.Header.Get("Content-Type") != "application/json" {
			t.Error("request deviated from the trusted Runtime endpoint or scope")
		}
		switch r.Header.Get("appKey") {
		case "registered-create":
			if approved.Load() == 0 || r.Header.Get(xacRequestIDHeader) != ecrFixtureAttempt || r.Header.Get("repo_id") != "" {
				t.Error("create was sent without the durable write marker or carried query metadata")
			}
			var body map[string]any
			want := map[string]any{"data": map[string]any{"type": "repo", "attributes": map[string]any{
				"repoName": repo.RepoName, "repoDesc": repo.RepoDesc, "hedsRegionCode": repo.Region,
				"hedsPartitionCode": repo.Partition, "readonly": true, "repoType": repo.RepoType,
			}}}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, want) {
				t.Errorf("incorrect create body: %#v (%v)", body, err)
			}
		case "registered-detail":
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != "{}" || r.Header.Get("repo_id") != "repo-7141" || r.Header.Get(xacRequestIDHeader) != "" {
				t.Error("detail did not use only the held repository number and original scope")
			}
		default:
			t.Error("unregistered Runtime operation")
		}
		reply := response.Load().(ecrFixtureReply)
		w.WriteHeader(reply.code)
		_, _ = io.WriteString(w, reply.body)
	})
	ctx := t.Context()
	binding := p.ECRBinding("fixture-app")
	type ecrReceiptExpectation struct {
		outcome    CSBStackOutcome
		id, status string
		terminal   bool
	}
	check := func(t *testing.T, got CSBStackReceipt, err error, want ecrReceiptExpectation) {
		t.Helper()
		if err != nil || got.Outcome != want.outcome || got.ID != want.id || got.Terminal != want.terminal || got.Status != want.status {
			t.Fatalf("receipt=%+v error=%v expected=%+v", got, err, want)
		}
	}
	for _, sample := range []struct {
		name  string
		reply ecrFixtureReply
		want  CSBStackOutcome
	}{
		{"accepted-raw", ecrFixtureReply{200, `{"data":{"attributes":{"repoId":"repo-7141"}}}`}, CSBStackAccepted},
		{"accepted-runtime-wrapper", ecrFixtureReply{200, `{"code":200,"data":"{\"data\":{\"attributes\":{\"repoId\":\"repo-7141\"}}}"}`}, CSBStackAccepted},
		{"accepted-two-envelopes", ecrFixtureReply{200, `{"code":"200","data":{"data":{"attributes":{"repoId":"repo-7141"}}}}`}, CSBStackAccepted},
		{"generic-id-is-insufficient", ecrFixtureReply{200, `{"data":{"attributes":{"id":"repo-7141"}}}`}, CSBStackUnknown},
		{"complete-without-id", ecrFixtureReply{200, `{"data":{"attributes":{}}}`}, CSBStackUnknown},
		{"hijacked-identity", ecrFixtureReply{200, `{"data":{"repoId":"different","attributes":{"repoId":"repo-7141"}}}`}, CSBStackUnknown},
		{"hijacked-scope", ecrFixtureReply{200, `{"data":{"account_id":"different","attributes":{"repoId":"repo-7141"}}}`}, CSBStackUnknown},
		{"hijacked-application", ecrFixtureReply{200, `{"data":{"attributes":{"appId":"other-app","repoId":"repo-7141"}}}`}, CSBStackUnknown},
		{"duplicate-case", ecrFixtureReply{200, `{"data":{"attributes":{"repoId":"other","repoID":"repo-7141"}}}`}, CSBStackUnknown},
		{"echoed-correlation", ecrFixtureReply{200, `{"data":{"attributes":{"repoId":"` + ecrFixtureAttempt + `"}}}`}, CSBStackUnknown},
		{"echoed-credential", ecrFixtureReply{200, `{"data":{"attributes":{"repoId":"synthetic-ecr-runtime"}}}`}, CSBStackUnknown},
		{"http-refusal", ecrFixtureReply{403, `{"msg":"private diagnostic"}`}, CSBStackRejected},
		{"original-envelope-refusal", ecrFixtureReply{200, `{"code":"403","data":null}`}, CSBStackRejected},
		{"inner-refusal", ecrFixtureReply{200, `{"code":200,"data":{"error":{"detail":"private diagnostic"}}}`}, CSBStackRejected},
		{"conflicting-refusal", ecrFixtureReply{200, `{"success":false,"data":{"attributes":{"repoId":"repo-7141"}}}`}, CSBStackUnknown},
		{"server-error", ecrFixtureReply{502, `{"msg":"temporary failure"}`}, CSBStackUnknown},
		{"corrupt-transport-response", ecrFixtureReply{200, `{"data":`}, CSBStackUnknown},
	} {
		t.Run(sample.name, func(t *testing.T) {
			response.Store(sample.reply)
			before := hits.Load()
			got, err := p.submitECR(ctx, "fixture-app", binding, "actual-actor", ecrFixtureAttempt, repo, func(_ context.Context) (bool, error) {
				if hits.Load() != before {
					t.Error("network I/O started before write authorization")
				}
				approved.Add(1)
				return true, nil
			})
			want := ecrReceiptExpectation{outcome: sample.want, terminal: sample.want == CSBStackRejected}
			if sample.want == CSBStackAccepted {
				want.id = "repo-7141"
			}
			check(t, got, err, want)
			if hits.Load() != before+1 {
				t.Fatal("submit did not send exactly one request")
			}
		})
	}
	for _, sample := range []struct {
		name, body string
		outcome    CSBStackOutcome
		status     string
	}{
		{"pending", `{"data":{"attributes":{"repoId":"repo-7141","status":"creating"}}}`, CSBStackWaiting, "creating"},
		{"status-absent", `{"data":{"attributes":{}}}`, CSBStackWaiting, ""},
		{"unknown-status", `{"data":{"attributes":{"status":"READY"}}}`, CSBStackWaiting, ""},
		{"original-detail-without-id", `{"data":{"attributes":{"status":"ready"}}}`, CSBStackSucceeded, "ready"},
		{"detail-attributes-diagnostic", `{"data":{"attributes":{"status":"ready","msg":"diagnostic"}}}`, CSBStackSucceeded, "ready"},
		{"create-error", `{"data":{"attributes":{"status":"createError"}}}`, CSBStackFailed, "createError"},
		{"wrong-region", `{"data":{"attributes":{"status":"ready","hedsRegionCode":"other"}}}`, CSBStackUnknown, ""},
		{"wrong-env", `{"data":{"attributes":{"status":"ready","environment":"other"}}}`, CSBStackUnknown, ""},
		{"wrong-id", `{"data":{"attributes":{"status":"ready","repoId":"different"}}}`, CSBStackUnknown, ""},
		{"malformed-attributes", `{"data":{"attributes":null}}`, CSBStackUnknown, ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			response.Store(ecrFixtureReply{200, sample.body})
			got, err := p.queryECR(ctx, "fixture-app", binding, "actual-actor", "repo-7141", repo)
			check(t, got, err, ecrReceiptExpectation{sample.outcome, "repo-7141", sample.status, sample.outcome == CSBStackSucceeded || sample.outcome == CSBStackFailed})
		})
	}

	before, beforeApprovals := hits.Load(), approved.Load()
	rejected, err := p.submitECR(ctx, "fixture-app", binding, "actual-actor", ecrFixtureAttempt, repo, func(_ context.Context) (bool, error) {
		return false, nil
	})
	check(t, rejected, err, ecrReceiptExpectation{outcome: CSBStackNotSent})
	rejected, err = p.submitECR(ctx, "fixture-app", binding, "actual-actor", ecrFixtureAttempt, repo, nil)
	check(t, rejected, err, ecrReceiptExpectation{outcome: CSBStackNotSent})
	for _, bad := range []struct{ app, binding, actor, attempt, region string }{
		{"different-app", binding, "actual-actor", ecrFixtureAttempt, repo.Region},
		{"fixture-app", "different-provider", "actual-actor", ecrFixtureAttempt, repo.Region},
		{"fixture-app", binding, "actual-actor\nexample", ecrFixtureAttempt, repo.Region},
		{"fixture-app", binding, "actual-actor", "wrong-attempt", repo.Region},
		{"fixture-app", binding, "actual-actor", ecrFixtureAttempt, "different-region"},
	} {
		changed := repo
		changed.Region = bad.region
		got, err := p.submitECR(ctx, bad.app, bad.binding, bad.actor, bad.attempt, changed, func(_ context.Context) (bool, error) {
			approved.Add(1)
			return true, nil
		})
		if got.Outcome != CSBStackNotSent || err == nil {
			t.Fatalf("untrusted arguments were accepted: %+v error=%v", got, err)
		}
	}
	if hits.Load() != before || approved.Load() != beforeApprovals {
		t.Fatal("an unapproved call reached the write marker or the remote endpoint")
	}
}

func TestECRRuntimeManualRecovery(t *testing.T) {
	fixed := func(attrs string) string { return fmt.Sprintf(`{"data":{"attributes":{%s}}}`, attrs) }
	var response atomic.Value
	var hits atomic.Int32
	response.Store("")
	p, _ := ecrTLSFixture(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("repo_id") != "repo-7141" || r.Header.Get("appKey") != "registered-detail" ||
			r.Header.Get(xacRequestIDHeader) != "" || string(body) != "{}" || r.URL.RawQuery != "" {
			t.Error("manual reconciliation sent or requested more than the recorded original ID")
		}
		for _, values := range r.Header {
			for _, v := range values {
				if strings.Contains(v, ecrFixtureAttempt) || strings.Contains(v, ecrFixtureRepository.RepoName) {
					t.Error("manual reconciliation leaked expected identity to the responder")
				}
			}
		}
		_, _ = io.WriteString(w, response.Load().(string))
	})
	binding := p.ECRBinding("fixture-app")
	part := `"repoId":"repo-7141","repoName":"team/fixture","status":"ready",`
	for _, sample := range []struct {
		name, raw string
		want      bool
	}{
		{"held-attempt", fixed(part + `"requestId":"` + ecrFixtureAttempt + `"`), true},
		{"recorded-alias", fixed(part + `"liveops_request_id":"` + ecrFixtureAttempt + `"`), true},
		{"different-attempt", fixed(part + `"requestId":"aa7ed8fa117c49c8a39290fbf26f3c81"`), false},
		{"conflicting-attempt", fixed(part + `"requestId":"` + ecrFixtureAttempt + `","liveops_request_id":"unrelated"`), false},
		{"normal-query-contract", fixed(`"status":"ready"`), false},
		{"missing-name", fixed(`"repoId":"repo-7141","requestId":"` + ecrFixtureAttempt + `"`), false},
		{"missing-explicit-id", fixed(`"id":"repo-7141","repoName":"team/fixture","requestId":"` + ecrFixtureAttempt + `"`), false},
		{"wrong-name", fixed(`"repoId":"repo-7141","repoName":"other","requestId":"` + ecrFixtureAttempt + `"`), false},
		{"wrong-owner", fixed(part + `"requestId":"` + ecrFixtureAttempt + `","account_id":"other"`), false},
		{"denied", `{"success":false,"data":null}`, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			response.Store(sample.raw)
			ok, err := p.confirmECRRequest(t.Context(), "fixture-app", binding, "actual-actor", "repo-7141", ecrFixtureAttempt, ecrFixtureRepository)
			if err != nil || ok != sample.want {
				t.Fatalf("confirmed=%t error=%v, expected %t", ok, err, sample.want)
			}
		})
	}
	if hits.Load() != 10 {
		t.Fatalf("expected one read per independent recovery check, got %d", hits.Load())
	}
}

func TestECRRegistrationStableBindingAndCurrentScope(t *testing.T) {
	var authorization atomic.Value
	authorization.Store("")
	_, server := ecrTLSFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("appKey") != "registered-detail" {
			t.Error("rotation caused a remote write")
		}
		authorization.Store(r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"data":{"attributes":{"status":"ready"}}}`)
	})
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	makeProvider := func(env string, config ECRProviderConfig) *Provider {
		t.Helper()
		site, err := NewECRProvider(env, config, roots)
		if err != nil {
			t.Fatal(err)
		}
		return (*Provider)(nil).WithECRProvider(site)
	}
	base := ecrFixtureConfig(server.URL + "/runtime")
	older := makeProvider("fixture-env", base)
	binding := older.ECRBinding(base.LocalApp)
	scope := older.ECRReceiptScope(base.LocalApp, ecrFixtureRepository)
	south := base.Scopes[0]
	south.Region = "south"
	south.Authorization = "Bearer second-scope"
	rotated := base
	rotated.Authorization = "Bearer first-scope-rotated"
	rotated.Scopes = append(rotated.Scopes, south)
	current := makeProvider("fixture-env", rotated)
	if binding == "" || scope == "" || current.ECRBinding(base.LocalApp) != binding || current.ECRReceiptScope(base.LocalApp, ecrFixtureRepository) != scope {
		t.Fatal("adding an unrelated region and rotating credentials disrupted an already accepted repository")
	}
	read := func(p *Provider, repo ECRRepository, auth string) {
		t.Helper()
		receipt, err := p.queryECR(t.Context(), base.LocalApp, binding, "actual-actor", "repo-7141", repo)
		if err != nil || receipt.Outcome != CSBStackSucceeded || authorization.Load() != auth {
			t.Fatalf("accepted repository could not use current scope credentials: %+v %v", receipt, err)
		}
	}
	read(older, ecrFixtureRepository, base.Authorization)
	read(current, ecrFixtureRepository, rotated.Authorization)
	southRepo := ecrFixtureRepository
	southRepo.Region = south.Region
	read(current, southRepo, south.Authorization)
	rotated.Scopes = rotated.Scopes[1:]
	restricted := makeProvider("fixture-env", rotated)
	if restricted.ECRBinding(base.LocalApp) != binding || restricted.ECRReceiptScope(base.LocalApp, ecrFixtureRepository) != "" ||
		restricted.prepareECR(base.LocalApp, binding, ecrFixtureRepository) == nil {
		t.Fatal("removing a scope changed the fixed site binding or preserved the removed grant")
	}
	got, err := restricted.queryECR(t.Context(), base.LocalApp, binding, "actual-actor", "repo-7141", ecrFixtureRepository)
	if err == nil || got.Outcome != CSBStackNotSent || authorization.Load() != south.Authorization {
		t.Fatalf("removed scope was used to reach a detail endpoint: %+v %v", got, err)
	}
	checked, err := restricted.confirmECRRequest(t.Context(), base.LocalApp, binding, "actual-actor", "repo-7141", ecrFixtureAttempt, ecrFixtureRepository)
	if checked || err == nil {
		t.Fatalf("removed scope was used to reconcile an ambiguous receipt: %t %v", checked, err)
	}
	for _, alter := range []func(*ECRProviderConfig){
		func(c *ECRProviderConfig) { c.Endpoint += "/other" },
		func(c *ECRProviderConfig) { c.CreateKey = "new-create" },
		func(c *ECRProviderConfig) { c.QueryKey = "new-detail" },
		func(c *ECRProviderConfig) { c.Method = http.MethodPut },
		func(c *ECRProviderConfig) { c.LocalApp = "new-app" },
	} {
		changed := base
		alter(&changed)
		if makeProvider("fixture-env", changed).ECRBinding(changed.LocalApp) == binding {
			t.Fatal("changed fixed Runtime identity was accepted by an old job")
		}
	}
	other := makeProvider("other-environment", base)
	if other.ECRBinding(base.LocalApp) == binding || other.ECRReceiptScope(base.LocalApp, ecrFixtureRepository) != scope {
		t.Fatal("local environment binding or the shared physical receipt namespace was incorrect")
	}

	canonical := base
	canonical.Endpoint = "https://EXAMPLE.test.:00443/runtime"
	a := makeProvider("fixture-env", canonical)
	canonical.Endpoint = "https://example.test/runtime"
	b := makeProvider("fixture-env", canonical)
	if a.ECRBinding(base.LocalApp) != b.ECRBinding(base.LocalApp) || a.ECRReceiptScope(base.LocalApp, ecrFixtureRepository) != b.ECRReceiptScope(base.LocalApp, ecrFixtureRepository) {
		t.Fatal("equivalent registered sites split the cloud receipt namespace")
	}
}

func TestECRRegistrationFromEnvironment(t *testing.T) {
	config := ecrFixtureConfig("https://example.test/runtime")
	configs := map[string]ECRProviderConfig{"fixture-env": config}
	raw, err := json.Marshal(configs)
	if err != nil {
		t.Fatal(err)
	}
	registered, err := DecodeECRProviders(string(raw))
	if err != nil || len(registered) != 1 || ((*Provider)(nil).WithECRProvider(registered["fixture-env"])).ECRBinding(config.LocalApp) == "" {
		t.Fatalf("registration did not load: %v", err)
	}
	config.ProjectID, config.AccountID, config.Region, config.Partition = config.Scopes[0].ProjectID, config.Scopes[0].AccountID, config.Scopes[0].Region, config.Scopes[0].Partition
	config.Scopes = nil
	short, err := NewECRProvider("fixture-env", config)
	if err != nil || short.binding != registered["fixture-env"].binding {
		t.Fatalf("single-scope configuration did not preserve the same site identity: %v", err)
	}
	_, err = DecodeECRProviders("")
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(string(raw), "https://", "http://", 1),
		strings.Replace(string(raw), "example.test", "private-fixture-token@example.test", 1),
		strings.Replace(string(raw), "registered-detail", "registered-create", 1),
		strings.Replace(string(raw), `"localApp":`, `"LOCALAPP":"alternate","localApp":`, 1),
		strings.Replace(string(raw), `"region":`, `"region":"alternate","region":`, 1),
		strings.Replace(string(raw), `"scopes":`, `"unrecognized":true,"scopes":`, 1),
		strings.Replace(string(raw), `"createKey":`, `"method":"GET","createKey":`, 1),
	} {
		if _, err := DecodeECRProviders(invalid); err == nil || strings.Contains(err.Error(), "private-fixture-token") {
			t.Fatalf("invalid registration was accepted or echoed a secret: %v", err)
		}
	}
}

func TestECRRuntimeDoesNotFollowRedirectsOrRetry(t *testing.T) {
	var reachedRedirect, sends, approvals atomic.Int32
	trap := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reachedRedirect.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer trap.Close()
	p, _ := ecrTLSFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch sends.Add(1) {
		case 1:
			http.Redirect(w, r, trap.URL+"/wrong-site", http.StatusTemporaryRedirect)
		case 2:
			socket, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error("could not simulate response connection loss")
				return
			}
			_ = socket.Close()
		default:
			t.Error("ambiguous create was submitted again")
		}
	})
	for range 2 {
		receipt, err := p.submitECR(t.Context(), "fixture-app", p.ECRBinding("fixture-app"), "actual-actor", ecrFixtureAttempt, ecrFixtureRepository, func(_ context.Context) (bool, error) {
			approvals.Add(1)
			return true, nil
		})
		if receipt.Outcome != CSBStackUnknown || err != nil {
			t.Fatalf("ambiguous submit had the wrong outcome: %+v %v", receipt, err)
		}
	}
	if sends.Load() != 2 || reachedRedirect.Load() != 0 || approvals.Load() != 2 {
		t.Fatalf("requests=%d redirects=%d approvals=%d", sends.Load(), reachedRedirect.Load(), approvals.Load())
	}
}
