package app

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/deploy"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/observe"
	"hiops/internal/store"
)

func TestOutboundSecuritySettingsLiveToggleWithoutRestart(t *testing.T) {
	t.Cleanup(func() { objectstore.SetOutboundPolicyProvider(nil) })

	localTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer localTarget.Close()

	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")

	// 1. Create a platform-side HTTP service check pointing at loopback 127.0.0.1.
	var createdCheck struct {
		ID string `json:"id"`
	}
	identityRequest(t, h, "POST", testNativeAPI+"/environments/main/checks", map[string]any{
		"name":           "live-outbound-loopback-check",
		"scopeType":      "periodic",
		"checkType":      "http",
		"executor":       "platform",
		"timeoutSeconds": 3,
		"config": map[string]any{
			"url":             localTarget.URL,
			"method":          "GET",
			"expectStatusMin": 200,
			"expectStatusMax": 200,
		},
	}, admin, 201, &createdCheck)

	runCheck := func() (string, string) {
		t.Helper()
		var runResp struct {
			Status  string `json:"status"`
			Results []struct {
				Verdict string `json:"verdict"`
				Message string `json:"message"`
			} `json:"results"`
		}
		identityRequest(t, h, "POST", testNativeAPI+"/environments/main/checks/"+createdCheck.ID+"/run", map[string]any{}, admin, 200, &runResp)
		msg := ""
		if len(runResp.Results) > 0 {
			msg = runResp.Results[0].Message
		}
		return runResp.Status, msg
	}

	// Default non-strict mode: loopback check passes and integrations/status reports strictMode=false.
	if verdict, msg := runCheck(); verdict != "passed" {
		t.Fatalf("expected loopback check passed in default mode, got %s (%s)", verdict, msg)
	}
	var statusResp map[string]any
	identityRequest(t, h, "GET", testNativeAPI+"/system/integrations/status", nil, admin, 200, &statusResp)
	if sec, _ := statusResp["outboundSecurity"].(map[string]any); sec["strictMode"] != false {
		t.Fatalf("expected integrations status strictMode=false, got %v", sec)
	}

	// Invalid allowlist entry (cloud metadata IP or bad CIDR) is rejected with 422.
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"169.254.169.254"},
	}, admin, 422, nil)
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"not-an-ip"},
	}, admin, 422, nil)

	// 2. Enable strict mode via DB system settings -> IMMEDIATELY blocks 127.0.0.1 without restart!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{},
	}, admin, 200, nil)

	if verdict, msg := runCheck(); verdict != "failed" || !strings.Contains(msg, "出站地址防护") {
		t.Fatalf("expected loopback check immediately blocked after enabling strictMode, got %s (%s)", verdict, msg)
	}
	statusResp = nil
	identityRequest(t, h, "GET", testNativeAPI+"/system/integrations/status", nil, admin, 200, &statusResp)
	if sec, _ := statusResp["outboundSecurity"].(map[string]any); sec["strictMode"] != true {
		t.Fatalf("expected integrations status strictMode=true, got %v", sec)
	}

	// Platform audit log must record the security settings update.
	var auditCount int
	if err := s.DB.QueryRow(`SELECT count(*) FROM audit_platform_logs WHERE action='system.settings.security.update'`).Scan(&auditCount); err != nil || auditCount < 1 {
		t.Fatalf("expected platform audit log for security settings update, got count=%d err=%v", auditCount, err)
	}

	// 3. Disable strict mode via DB system settings -> IMMEDIATELY restores access without restart!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":    false,
		"outboundAllowlist": []string{},
	}, admin, 200, nil)

	if verdict, msg := runCheck(); verdict != "passed" {
		t.Fatalf("expected loopback check restored immediately after disabling strictMode, got %s (%s)", verdict, msg)
	}
}

// TestOutboundPolicyFailClosedOnDBReadFailureAndAPICallDNSRebinding covers Audit Issue 9:
//   - A DB read failure NEVER relaxes strict mode: a fresh cache fails closed (strict=true),
//     and a cached strict policy stays strict when subsequent DB reads fail (blocking both
//     platform checks and API call steps against 127.0.0.1).
//   - An API call step (sendAPI) whose target hostname resolves to a public IP on precheck
//     and rebinds to 127.0.0.1 at dial time is blocked by SafeOutboundClient with 0 hits.
func TestOutboundPolicyFailClosedOnDBReadFailureAndAPICallDNSRebinding(t *testing.T) {
	t.Cleanup(func() {
		objectstore.SetOutboundPolicyProvider(nil)
		objectstore.SetOutboundLookupHost(nil)
	})

	// 1. Fresh cache whose DB load fails immediately MUST fail closed (strict=true, empty allowlist).
	var dbBroken atomic.Bool
	dbBroken.Store(true)
	freshCache := environment.NewOutboundPolicyCache(func(ctx context.Context) (objectstore.OutboundPolicy, error) {
		if dbBroken.Load() {
			return objectstore.OutboundPolicy{}, errors.New("simulated db outage")
		}
		return objectstore.OutboundPolicy{Strict: true}, nil
	}, 5*time.Millisecond)
	if p := freshCache.Policy(t.Context()); !p.Strict || len(p.Allowlist) != 0 {
		t.Fatalf("expected unloaded cache on DB failure to fail closed (strict=true), got %+v", p)
	}

	// 2. Enable strict mode via DB, then break DB reads -> platform check AND sendAPI MUST stay blocked!
	var hits atomic.Int32
	localTarget := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":"200","msg":"should-not-reach"}`))
	}))
	defer localTarget.Close()

	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")

	// Enable strict mode via live API.
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{},
	}, admin, 200, nil)
	if !objectstore.CurrentOutboundPolicy(t.Context()).Strict {
		t.Fatal("expected strict mode enabled after PUT /system/settings/security")
	}

	// Now simulate DB read outage on the outbound policy provider (keeping last-known strict policy).
	cache := environment.NewOutboundPolicyCache(func(ctx context.Context) (objectstore.OutboundPolicy, error) {
		if dbBroken.Load() {
			return objectstore.OutboundPolicy{}, errors.New("simulated pool exhaustion")
		}
		return environment.ReadOutboundPolicyStrict(ctx, s.DB)
	}, time.Millisecond)
	dbBroken.Store(false)
	if p := cache.Policy(t.Context()); !p.Strict {
		t.Fatalf("expected loaded strict policy, got %+v", p)
	}
	dbBroken.Store(true)
	cache.Invalidate()
	objectstore.SetOutboundPolicyProvider(cache.Policy)

	// Platform-side HTTP check to 127.0.0.1 MUST still be rejected despite DB read error!
	runner := observe.DefaultPlatformRunner()
	chkRes := runner.ExecuteAttempt(t.Context(), observe.CheckDefinition{
		CheckType:      observe.CheckTypeHTTP,
		Executor:       observe.ExecutorPlatform,
		TimeoutSeconds: 3,
		Config:         observe.CheckConfig{URL: localTarget.URL, ExpectStatusMin: 200, ExpectStatusMax: 299},
	}, 1)
	if chkRes.Verdict != observe.VerdictFailed || !strings.Contains(chkRes.Message, "出站地址防护") {
		t.Fatalf("expected platform HTTP check to remain blocked during DB outage, got %+v", chkRes)
	}

	// 3. API call step (sendAPI) with DNS rebinding: 1st lookup returns public IP (93.184.216.34),
	//    2nd lookup at dial time returns 127.0.0.1 -> SafeOutboundClient MUST reject with 0 hits!
	u, err := url.Parse(localTarget.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	rebindHost := "rebind.example.test"
	rebindBase := "https://" + net.JoinHostPort(rebindHost, port)

	var lookups atomic.Int32
	objectstore.SetOutboundLookupHost(func(ctx context.Context, host string) ([]net.IP, error) {
		if strings.EqualFold(host, rebindHost) {
			if lookups.Add(1) == 1 {
				return []net.IP{net.ParseIP("93.184.216.34")}, nil
			}
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		}
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		out := make([]net.IP, 0, len(addrs))
		for _, a := range addrs {
			out = append(out, a.IP)
		}
		return out, nil
	})

	// Register API call rule for https://rebind.example.test:<port>/v1 and save a sendAPI model.
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "rebind-rule",
		"httpsPrefix": rebindBase + "/v1",
		"authType":    deploy.AuthTypeNone,
	}, admin, http.StatusCreated, nil)

	modelRaw, _ := json.Marshal(portalInput{
		"amId": "model-rebind-api", "amName": "DNS重绑定测试", "amVersion": "1.0", "amType": "app", "appId": "main",
		"steps": []portalInput{{
			"stepName": "rebind-call", "stepType": "sendAPI", "apiType": "GET",
			"apiUrl": rebindBase + "/v1/deploy", "successCode": "200",
		}},
	})
	if _, err := s.DB.Exec(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES('dp_appmodel_t','model-rebind-api',$1::jsonb)`, string(modelRaw)); err != nil {
		t.Fatal(err)
	}
	var deployOut portalInput
	identityRequest(t, h, http.MethodPost, httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "rebind-job", "amId": "model-rebind-api", "regions": "global", "timeOut": "60",
	}, admin, http.StatusOK, &deployOut)
	if deployOut["code"] != "200" {
		t.Fatalf("deployApp failed: %+v", deployOut)
	}
	jobID := deployOut["jobId"].(string)
	for range 3 {
		if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var jobStatus, taskLogPayload string
	if err := s.DB.QueryRow(`SELECT payload->>'status' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, jobID).Scan(&jobStatus); err != nil {
		t.Fatal(err)
	}
	_ = s.DB.QueryRow(`SELECT l.payload::text
		FROM `+store.LegacyTablePrefix+`deployment_doc l
		JOIN `+store.LegacyTablePrefix+`deployment_doc t ON t.family='dp_appmodel_task_t' AND t.id=l.payload->>'taskId'
		WHERE l.family='dp_appmodel_tasklog_t' AND t.payload->>'jobId'=$1
		LIMIT 1`, jobID).Scan(&taskLogPayload)
	if jobStatus != "fail" || hits.Load() != 0 {
		t.Fatalf("expected DNS rebinding sendAPI step to fail with 0 hits, got status=%q hits=%d log=%s", jobStatus, hits.Load(), taskLogPayload)
	}
	if lookups.Load() < 2 {
		t.Fatalf("expected >=2 DNS lookups (precheck + dial-time), got %d", lookups.Load())
	}
	if !strings.Contains(taskLogPayload, "不允许访问内网地址") && !strings.Contains(taskLogPayload, "出站安全校验") {
		t.Fatalf("expected outbound SSRF denial message in task log payload, got %s", taskLogPayload)
	}
}
