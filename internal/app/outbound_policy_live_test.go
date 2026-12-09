package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/objectstore"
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
