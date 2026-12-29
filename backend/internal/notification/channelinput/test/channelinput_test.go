package channelinput_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/notification/channelinput"
	"hiops/internal/openapi"
)

func requireFieldError(t *testing.T, err error, wantField string, forbiddenSubstrings ...string) httpx.FieldError {
	t.Helper()
	if err == nil {
		t.Fatalf("expected field error on %q, got nil", wantField)
	}
	fe, ok := httpx.AsFieldErrors(err)
	if !ok {
		t.Fatalf("expected *httpx.FieldErrors, got %T: %v", err, err)
	}
	for _, item := range fe.List() {
		for _, bad := range forbiddenSubstrings {
			if bad != "" && strings.Contains(item.Message, bad) {
				t.Fatalf("field error on %q echoed forbidden input %q: %q", item.Field, bad, item.Message)
			}
		}
		if item.Field == wantField {
			return item
		}
	}
	t.Fatalf("expected field error on %q, got %+v", wantField, fe.List())
	return httpx.FieldError{}
}

func requireFieldNames(t *testing.T, err error, wantFields ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected field errors %v, got nil", wantFields)
	}
	fe, ok := httpx.AsFieldErrors(err)
	if !ok {
		t.Fatalf("expected *httpx.FieldErrors, got %T: %v", err, err)
	}
	got := make(map[string]int)
	for _, item := range fe.List() {
		got[item.Field]++
	}
	for _, f := range wantFields {
		if got[f] == 0 {
			t.Fatalf("missing field error %q in %+v", f, fe.List())
		}
	}
	if len(got) != len(wantFields) {
		t.Fatalf("unexpected field error set: got %+v, want fields %v", fe.List(), wantFields)
	}
}

func TestValidateCreate(t *testing.T) {
	t.Run("enabled webhook normalizes fields and dedupes purposes in fixed order", func(t *testing.T) {
		got, err := channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name:          "  平台值班群 Ops  ",
			Kind:          " WEBHOOK ",
			Enabled:       true,
			Purposes:      []string{"task", " ALERT ", "task", "alert"},
			URL:           "  HTTPS://Hooks.Example.ORG:443/services/T01/B02?token=AbC123  ",
			SigningSecret: "  whsec_create_01  ",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Name != "平台值班群 Ops" {
			t.Fatalf("Name = %q, want %q", got.Name, "平台值班群 Ops")
		}
		if got.NameKey != "平台值班群 ops" {
			t.Fatalf("NameKey = %q, want %q", got.NameKey, "平台值班群 ops")
		}
		if got.Kind != channelinput.KindWebhook {
			t.Fatalf("Kind = %q, want %q", got.Kind, channelinput.KindWebhook)
		}
		if !got.Enabled {
			t.Fatalf("Enabled = false, want true")
		}
		wantPurposes := []string{channelinput.PurposeAlert, channelinput.PurposeTask}
		if !reflect.DeepEqual(got.Purposes, wantPurposes) {
			t.Fatalf("Purposes = %v, want %v", got.Purposes, wantPurposes)
		}
		wantURL := "https://hooks.example.org/services/T01/B02?token=AbC123"
		if got.URL != wantURL {
			t.Fatalf("URL = %q, want %q", got.URL, wantURL)
		}
		if got.Credential != "whsec_create_01" {
			t.Fatalf("Credential = %q, want %q", got.Credential, "whsec_create_01")
		}
		if got.ClearCredential || got.ConnectionChanged {
			t.Fatalf("expected ClearSigningSecret=false and ConnectionChanged=false, got %+v", got)
		}
	})

	t.Run("disabled draft allows only name and kind", func(t *testing.T) {
		got, err := channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name:    "待启用渠道",
			Kind:    channelinput.KindWebhook,
			Enabled: false,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Enabled {
			t.Fatalf("Enabled = true, want false")
		}
		if got.URL != "" || got.Credential != "" || len(got.Purposes) != 0 {
			t.Fatalf("expected empty optional fields for disabled draft, got url=%q purposes=%v", got.URL, got.Purposes)
		}
	})

	t.Run("disabled draft still validates non-empty url purposes and secret", func(t *testing.T) {
		_, err := channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name:          "草稿渠道",
			Kind:          channelinput.KindWebhook,
			Enabled:       false,
			Purposes:      []string{"alert", "sms_secret_val"},
			URL:           "http://insecure.example.org/secret-path?k=secret",
			SigningSecret: "bad\nsecret_leak",
		})
		requireFieldNames(t, err, "purposes", "url", "signingSecret")
		requireFieldError(t, err, "purposes", "sms_secret_val")
		requireFieldError(t, err, "url", "insecure.example.org", "secret-path", "secret")
		requireFieldError(t, err, "signingSecret", "secret_leak")
	})

	t.Run("enabled requires purposes and url", func(t *testing.T) {
		_, err := channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name:    "值班告警",
			Kind:    channelinput.KindWebhook,
			Enabled: true,
		})
		requireFieldNames(t, err, "purposes", "url")
	})

	t.Run("name boundaries and control chars", func(t *testing.T) {
		exact128 := strings.Repeat("中", 128)
		got, err := channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name: exact128,
			Kind: channelinput.KindWebhook,
		})
		if err != nil {
			t.Fatalf("128-rune Chinese name should pass, got %v", err)
		}
		if got.Name != exact128 {
			t.Fatalf("unexpected name length %d", len([]rune(got.Name)))
		}

		_, err = channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name: strings.Repeat("中", 129),
			Kind: channelinput.KindWebhook,
		})
		requireFieldError(t, err, "name")

		_, err = channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name: "   ",
			Kind: channelinput.KindWebhook,
		})
		requireFieldError(t, err, "name")

		_, err = channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name: "值班群\n换行",
			Kind: channelinput.KindWebhook,
		})
		requireFieldError(t, err, "name", "换行")
	})

	t.Run("kind rejects empty and unknown without echoing input", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			kind string
		}{
			{name: "empty", kind: ""},
			{name: "unknown", kind: "wechat_bot_internal"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := channelinput.ValidateCreate(channelinput.CreateChannelRequest{
					Name: "测试渠道",
					Kind: tc.kind,
				})
				requireFieldError(t, err, "kind", "wechat_bot_internal")
			})
		}
	})

	t.Run("smtp create validates host port tls emails and auth pairing", func(t *testing.T) {
		n, err := channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name:         "  邮件告警  ",
			Kind:         "SMTP",
			Enabled:      true,
			Purposes:     []string{"task", "alert", "alert"},
			SMTPHost:     "SMTP.Example.ORG",
			SMTPPort:     587,
			SMTPTLSMode:  "STARTTLS",
			SMTPFrom:     "Ops-Alert@Example.ORG",
			SMTPTo:       []string{"OnCall@Example.ORG", "oncall@example.org", "sre@example.org"},
			SMTPUsername: "mailer",
			SMTPPassword: "smtp-secret-value",
		})
		if err != nil {
			t.Fatalf("unexpected smtp create error: %v", err)
		}
		if n.Kind != channelinput.KindSMTP || n.SMTP == nil || n.SMTP.Host != "smtp.example.org" || n.SMTP.Port != 587 || n.SMTP.TLSMode != channelinput.SMTPTLSModeStartTLS {
			t.Fatalf("unexpected normalized smtp: %+v", n)
		}
		if n.SMTP.From != "Ops-Alert@example.org" || len(n.SMTP.To) != 2 || n.SMTP.Username != "mailer" || n.Credential != "smtp-secret-value" {
			t.Fatalf("unexpected normalized smtp addresses/auth: %+v", n.SMTP)
		}
		decoded, valid := channelinput.DecodeSMTPTarget(n.URL)
		if !valid || channelinput.MaskSMTPTarget(decoded) != "smtp.example.org:587" {
			t.Fatal("unexpected masked smtp target")
		}
		draft, err := channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name:    "草稿邮件",
			Kind:    channelinput.KindSMTP,
			Enabled: false,
		})
		if err != nil || draft.URL != "" || draft.SMTP != nil {
			t.Fatalf("expected disabled smtp draft allowed, got %+v err=%v", draft, err)
		}
		_, err = channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name:         "缺密码",
			Kind:         channelinput.KindSMTP,
			Enabled:      true,
			Purposes:     []string{channelinput.PurposeAlert},
			SMTPHost:     "127.0.0.1",
			SMTPPort:     2525,
			SMTPTLSMode:  "none",
			SMTPFrom:     "ops@hiops.local",
			SMTPTo:       []string{"oncall@hiops.local"},
			SMTPUsername: "mailer",
		})
		requireFieldNames(t, err, "smtpPassword")
		_, err = channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name:        "坏输入",
			Kind:        channelinput.KindSMTP,
			Enabled:     true,
			Purposes:    []string{channelinput.PurposeAlert},
			SMTPHost:    "bad host\r\n",
			SMTPPort:    70000,
			SMTPTLSMode: "sslv2",
			SMTPFrom:    "not-an-email\r\n",
			SMTPTo:      []string{"bad\r\n@example.com"},
		})
		requireFieldNames(t, err, "smtpHost", "smtpPort", "smtpTlsMode", "smtpFrom", "smtpTo")
	})

	t.Run("signing secret length limit", func(t *testing.T) {
		secret := strings.Repeat("s", channelinput.MaxSigningSecretLength+1)
		_, err := channelinput.ValidateCreate(channelinput.CreateChannelRequest{
			Name:          "长密钥校验",
			Kind:          channelinput.KindWebhook,
			SigningSecret: secret,
		})
		requireFieldError(t, err, "signingSecret", "sssss")
	})
}

func TestWebhookURLValidationAndMasking(t *testing.T) {
	validCases := []struct {
		name     string
		raw      string
		wantURL  string
		wantMask string
	}{
		{
			name:     "standard https with path and query",
			raw:      "https://hooks.example.org/services/T1/B2?token=XyZ",
			wantURL:  "https://hooks.example.org/services/T1/B2?token=XyZ",
			wantMask: "hooks.example.org",
		},
		{
			name:     "default port 443 stripped and host lowercased",
			raw:      "HTTPS://Hooks.Example.ORG:443/Path/Case?Key=Val",
			wantURL:  "https://hooks.example.org/Path/Case?Key=Val",
			wantMask: "hooks.example.org",
		},
		{
			name:     "non-default port preserved",
			raw:      "https://hooks.example.org:8443/notify?k=v",
			wantURL:  "https://hooks.example.org:8443/notify?k=v",
			wantMask: "hooks.example.org:8443",
		},
		{
			name:     "ipv6 without port",
			raw:      "https://[2001:DB8::1]/hook",
			wantURL:  "https://[2001:db8::1]/hook",
			wantMask: "[2001:db8::1]",
		},
		{
			name:     "ipv6 with custom port",
			raw:      "https://[2001:db8::1]:9443/hook?x=1",
			wantURL:  "https://[2001:db8::1]:9443/hook?x=1",
			wantMask: "[2001:db8::1]:9443",
		},
	}

	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := channelinput.ValidateCreate(channelinput.CreateChannelRequest{
				Name:     "有效地址",
				Kind:     channelinput.KindWebhook,
				Enabled:  true,
				Purposes: []string{channelinput.PurposeAlert},
				URL:      tc.raw,
			})
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.raw, err)
			}
			if got.URL != tc.wantURL {
				t.Fatalf("URL = %q, want %q", got.URL, tc.wantURL)
			}
			if mask := channelinput.MaskWebhookURL(tc.raw); mask != tc.wantMask {
				t.Fatalf("MaskWebhookURL(%q) = %q, want %q", tc.raw, mask, tc.wantMask)
			}
		})
	}

	invalidCases := []struct {
		name      string
		raw       string
		forbidden string
	}{
		{name: "http scheme", raw: "http://hooks.example.org/secret-token", forbidden: "secret-token"},
		{name: "ftp scheme", raw: "ftp://hooks.example.org/file", forbidden: "hooks.example.org"},
		{name: "relative path", raw: "/api/webhook/secret", forbidden: "/api/webhook"},
		{name: "missing scheme", raw: "hooks.example.org/hook", forbidden: "hooks.example.org"},
		{name: "opaque https", raw: "https:hooks.example.org/hook", forbidden: "hooks.example.org"},
		{name: "userinfo user and pass", raw: "https://admin:TopSecretPass@hooks.example.org/hook", forbidden: "TopSecretPass"},
		{name: "userinfo empty", raw: "https://@hooks.example.org/hook", forbidden: "hooks.example.org"},
		{name: "fragment non-empty", raw: "https://hooks.example.org/hook#secret-frag", forbidden: "secret-frag"},
		{name: "fragment empty hash", raw: "https://hooks.example.org/hook#", forbidden: "hooks.example.org"},
		{name: "empty port colon", raw: "https://hooks.example.org:/hook", forbidden: "hooks.example.org"},
		{name: "port zero", raw: "https://hooks.example.org:0/hook", forbidden: "hooks.example.org"},
		{name: "port leading zero", raw: "https://hooks.example.org:0443/hook", forbidden: "0443"},
		{name: "port overflow", raw: "https://hooks.example.org:65536/hook", forbidden: "65536"},
		{name: "port non-numeric", raw: "https://hooks.example.org:abc/hook", forbidden: "abc"},
		{name: "missing host", raw: "https:///only-path", forbidden: "only-path"},
		{name: "double dot host", raw: "https://hooks..example.org/hook", forbidden: "hooks..example.org"},
		{name: "invalid ipv6 bracket", raw: "https://[not-ipv6]/hook", forbidden: "not-ipv6"},
		{name: "ipv6 zone id", raw: "https://[fe80::1%25eth0]/hook", forbidden: "eth0"},
		{name: "control newline", raw: "https://hooks.example.org/hook\nX-Test: 1", forbidden: "X-Test"},
		{name: "control nul", raw: "https://hooks.example.org/hook\x00tail", forbidden: "tail"},
		{name: "control tab", raw: "https://hooks.example.org/a\tb", forbidden: "hooks.example.org"},
		{name: "space in path", raw: "https://hooks.example.org/a b", forbidden: "hooks.example.org"},
		{name: "unicode space", raw: "https://hooks.example.org/a\u00a0b", forbidden: "hooks.example.org"},
		{name: "too long", raw: "https://hooks.example.org/" + strings.Repeat("a", channelinput.MaxURLLength), forbidden: "aaaaa"},
	}

	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			_, err := channelinput.ValidateCreate(channelinput.CreateChannelRequest{
				Name:     "无效地址",
				Kind:     channelinput.KindWebhook,
				Enabled:  true,
				Purposes: []string{channelinput.PurposeAlert},
				URL:      tc.raw,
			})
			requireFieldError(t, err, "url", tc.forbidden)
			if mask := channelinput.MaskWebhookURL(tc.raw); mask != "" {
				t.Fatalf("MaskWebhookURL(%q) = %q, want empty string for invalid URL", tc.raw, mask)
			}
		})
	}

	if mask := channelinput.MaskWebhookURL("   "); mask != "" {
		t.Fatalf("MaskWebhookURL(blank) = %q, want empty", mask)
	}
}

func TestValidateUpdate(t *testing.T) {
	baseOld := channelinput.Existing{
		Kind:          channelinput.KindWebhook,
		URL:           "https://hooks.example.org/v1/tokenA",
		HasCredential: true,
		Revision:      4,
	}

	t.Run("preserves existing url and secret when omitted, inherits omitted kind", func(t *testing.T) {
		got, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 4,
			Name:     "  平台告警群  ",
			Enabled:  true,
			Purposes: []string{channelinput.PurposeTask, channelinput.PurposeAlert},
		}, baseOld)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Kind != channelinput.KindWebhook {
			t.Fatalf("Kind = %q, want webhook", got.Kind)
		}
		if got.URL != baseOld.URL {
			t.Fatalf("URL = %q, want preserved %q", got.URL, baseOld.URL)
		}
		if got.Credential != "" || got.ClearCredential || got.ConnectionChanged {
			t.Fatalf("expected secret preserved and ConnectionChanged=false, got %+v", got)
		}
		if !reflect.DeepEqual(got.Purposes, []string{channelinput.PurposeAlert, channelinput.PurposeTask}) {
			t.Fatalf("Purposes = %v", got.Purposes)
		}
	})

	t.Run("resubmitting canonical equivalent url does not mark changed or require secret re-entry", func(t *testing.T) {
		got, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 4,
			Name:     "平台告警群",
			Kind:     channelinput.KindWebhook,
			Enabled:  true,
			Purposes: []string{channelinput.PurposeAlert},
			URL:      "HTTPS://Hooks.Example.ORG:443/v1/tokenA",
		}, baseOld)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.ConnectionChanged {
			t.Fatalf("expected ConnectionChanged=false for identical canonical URL")
		}
	})

	t.Run("disabling preserves saved url and allows empty purposes", func(t *testing.T) {
		got, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 4,
			Name:     "已停用告警群",
			Enabled:  false,
		}, baseOld)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Enabled {
			t.Fatalf("Enabled = true, want false")
		}
		if got.URL != baseOld.URL {
			t.Fatalf("URL = %q, want preserved %q", got.URL, baseOld.URL)
		}
		if len(got.Purposes) != 0 || got.ConnectionChanged {
			t.Fatalf("unexpected disabled update result: %+v", got)
		}
	})

	t.Run("same url with new signing secret marks connection changed", func(t *testing.T) {
		got, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision:      4,
			Name:          "轮换密钥",
			Enabled:       true,
			Purposes:      []string{channelinput.PurposeAlert},
			SigningSecret: "whsec_rotated_02",
		}, baseOld)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Credential != "whsec_rotated_02" || got.ClearCredential || !got.ConnectionChanged {
			t.Fatalf("unexpected result: %+v", got)
		}
	})

	t.Run("same url with explicit clearSigningSecret succeeds and marks connection changed", func(t *testing.T) {
		got, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision:           4,
			Name:               "清除密钥",
			Enabled:            true,
			Purposes:           []string{channelinput.PurposeAlert},
			ClearSigningSecret: true,
		}, baseOld)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Credential != "" || !got.ClearCredential || !got.ConnectionChanged {
			t.Fatalf("unexpected result: %+v", got)
		}
	})

	t.Run("simultaneous signingSecret and clearSigningSecret rejected", func(t *testing.T) {
		_, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision:           4,
			Name:               "冲突密钥操作",
			Enabled:            true,
			Purposes:           []string{channelinput.PurposeAlert},
			SigningSecret:      "whsec_conflict",
			ClearSigningSecret: true,
		}, baseOld)
		requireFieldNames(t, err, "clearSigningSecret")
		requireFieldError(t, err, "clearSigningSecret", "whsec_conflict")
	})

	t.Run("changing url with existing signing secret requires re-entering secret", func(t *testing.T) {
		_, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 4,
			Name:     "换地址忘填密钥",
			Enabled:  true,
			Purposes: []string{channelinput.PurposeAlert},
			URL:      "https://hooks.example.org/v2/newToken",
		}, baseOld)
		requireFieldNames(t, err, "signingSecret")
	})

	t.Run("changing url with existing signing secret forbids clearSigningSecret workaround", func(t *testing.T) {
		_, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision:           4,
			Name:               "换地址尝试清除密钥",
			Enabled:            true,
			Purposes:           []string{channelinput.PurposeAlert},
			URL:                "https://hooks.example.org/v2/newToken",
			ClearSigningSecret: true,
		}, baseOld)
		requireFieldNames(t, err, "signingSecret", "clearSigningSecret")
	})

	t.Run("changing url with existing signing secret succeeds when new secret supplied", func(t *testing.T) {
		got, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision:      4,
			Name:          "换地址并重填密钥",
			Enabled:       true,
			Purposes:      []string{channelinput.PurposeAlert},
			URL:           "https://hooks.example.org:8443/v2/newToken",
			SigningSecret: "whsec_new_for_v2",
		}, baseOld)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.URL != "https://hooks.example.org:8443/v2/newToken" || got.Credential != "whsec_new_for_v2" || !got.ConnectionChanged || got.ClearCredential {
			t.Fatalf("unexpected result: %+v", got)
		}
	})

	t.Run("changing url without old secret allows empty secret but forbids clearSigningSecret", func(t *testing.T) {
		oldNoSecret := channelinput.Existing{
			Kind:          channelinput.KindWebhook,
			URL:           "https://hooks.example.org/v1",
			HasCredential: false,
			Revision:      2,
		}
		got, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 2,
			Name:     "无密钥换地址",
			Enabled:  true,
			Purposes: []string{channelinput.PurposeTask},
			URL:      "https://hooks.example.org/v2",
		}, oldNoSecret)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !got.ConnectionChanged {
			t.Fatalf("expected ConnectionChanged=true")
		}

		_, err = channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision:           2,
			Name:               "无密钥换地址且传清除",
			Enabled:            true,
			Purposes:           []string{channelinput.PurposeTask},
			URL:                "https://hooks.example.org/v2",
			ClearSigningSecret: true,
		}, oldNoSecret)
		requireFieldNames(t, err, "clearSigningSecret")
	})

	t.Run("cannot switch kind on update and smtp preserves or enforces password on host change", func(t *testing.T) {
		_, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 4,
			Name:     "尝试改方式",
			Kind:     channelinput.KindSMTP,
			Enabled:  false,
		}, baseOld)
		requireFieldError(t, err, "kind")

		oldSMTP := channelinput.SMTPConfig{
			Host: "127.0.0.1", Port: 2525, TLSMode: channelinput.SMTPTLSModeStartTLS,
			From: "ops@hiops.local", To: []string{"oncall@hiops.local"}, Username: "mailer",
		}
		enc, _ := channelinput.EncodeSMTPTarget(oldSMTP)
		existingSMTP := channelinput.Existing{Kind: channelinput.KindSMTP, Revision: 1, URL: enc, SMTP: &oldSMTP, HasCredential: true}
		kept, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 1,
			Name:     "只改名称",
			Enabled:  true,
			Purposes: []string{channelinput.PurposeAlert},
		}, existingSMTP)
		if err != nil || kept.ConnectionChanged || kept.SMTP == nil || kept.SMTP.Host != "127.0.0.1" {
			t.Fatalf("expected smtp metadata preserved on rename, got %+v err=%v", kept, err)
		}
		_, err = channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 1,
			Name:     "换主机未重填密码",
			Enabled:  true,
			Purposes: []string{channelinput.PurposeAlert},
			SMTPHost: "127.0.0.2",
		}, existingSMTP)
		requireFieldNames(t, err, "smtpPassword")
		cleared, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision:          1,
			Name:              "清认证",
			Enabled:           true,
			Purposes:          []string{channelinput.PurposeAlert},
			ClearSMTPPassword: true,
		}, existingSMTP)
		if err != nil || !cleared.ClearCredential || !cleared.ConnectionChanged || cleared.SMTP.Username != "" {
			t.Fatalf("expected clear smtp auth, got %+v err=%v", cleared, err)
		}
	})

	t.Run("enabling draft without saved url requires valid url without duplicate url error", func(t *testing.T) {
		draft := channelinput.Existing{Kind: channelinput.KindWebhook, Revision: 1}
		_, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 1,
			Name:     "草稿启用缺地址",
			Enabled:  true,
			Purposes: []string{channelinput.PurposeAlert},
		}, draft)
		requireFieldNames(t, err, "url")

		_, err = channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 1,
			Name:     "草稿启用无效地址",
			Enabled:  true,
			Purposes: []string{channelinput.PurposeAlert},
			URL:      "http://bad.example.org/hook",
		}, draft)
		fe, ok := httpx.AsFieldErrors(err)
		if !ok || len(fe.List()) != 1 || fe.List()[0].Field != "url" {
			t.Fatalf("expected single url field error, got %v", err)
		}
	})

	t.Run("revision non-positive returns field error, mismatch returns ErrRevisionConflict, zero old.Revision defers comparison", func(t *testing.T) {
		_, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 0,
			Name:     "版本号为零",
			Enabled:  false,
		}, baseOld)
		requireFieldError(t, err, "revision")
		if errors.Is(err, channelinput.ErrRevisionConflict) {
			t.Fatalf("non-positive revision must not match ErrRevisionConflict")
		}

		_, err = channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 3,
			Name:     "过期版本",
			Enabled:  true,
			Purposes: []string{channelinput.PurposeAlert},
			URL:      "https://hooks.example.org/v2",
		}, baseOld)
		if !errors.Is(err, channelinput.ErrRevisionConflict) {
			t.Fatalf("expected ErrRevisionConflict, got %v", err)
		}
		if _, ok := httpx.AsFieldErrors(err); ok {
			t.Fatalf("revision conflict must not unwrap as FieldErrors")
		}

		// When caller leaves old.Revision == 0 to call CheckRevision separately.
		got, err := channelinput.ValidateUpdate(channelinput.UpdateChannelRequest{
			Revision: 7,
			Name:     "外部检查版本",
			Enabled:  false,
		}, channelinput.Existing{Kind: channelinput.KindWebhook, URL: baseOld.URL})
		if err != nil {
			t.Fatalf("unexpected error when old.Revision==0: %v", err)
		}
		if got.URL != baseOld.URL {
			t.Fatalf("URL = %q, want %q", got.URL, baseOld.URL)
		}
	})
}

func TestValidateTestCheckRevisionParsePurposeAndNameKey(t *testing.T) {
	if err := channelinput.ValidateTest(channelinput.TestChannelRequest{Revision: 1}); err != nil {
		t.Fatalf("expected positive revision to pass, got %v", err)
	}
	for _, rev := range []int64{0, -1, -99} {
		err := channelinput.ValidateTest(channelinput.TestChannelRequest{Revision: rev})
		requireFieldError(t, err, "revision")
	}

	// CheckRevision
	if err := channelinput.CheckRevision(5, 5); err != nil {
		t.Fatalf("expected matching revision to pass, got %v", err)
	}
	for _, tc := range []struct {
		expected int64
		actual   int64
	}{
		{0, 0},
		{0, 1},
		{-2, 2},
	} {
		err := channelinput.CheckRevision(tc.expected, tc.actual)
		requireFieldError(t, err, "revision")
		if errors.Is(err, channelinput.ErrRevisionConflict) {
			t.Fatalf("CheckRevision(%d,%d) should be field error, not conflict", tc.expected, tc.actual)
		}
	}
	for _, tc := range []struct {
		expected int64
		actual   int64
	}{
		{1, 2},
		{3, 2},
		{1, 0},
	} {
		err := channelinput.CheckRevision(tc.expected, tc.actual)
		if !errors.Is(err, channelinput.ErrRevisionConflict) {
			t.Fatalf("CheckRevision(%d,%d) = %v, want ErrRevisionConflict", tc.expected, tc.actual, err)
		}
		if _, ok := httpx.AsFieldErrors(err); ok {
			t.Fatalf("CheckRevision(%d,%d) conflict must not be FieldErrors", tc.expected, tc.actual)
		}
	}

	// ParsePurpose
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"alert", channelinput.PurposeAlert},
		{"  ALERT ", channelinput.PurposeAlert},
		{"task", channelinput.PurposeTask},
		{" Task\t", channelinput.PurposeTask},
	} {
		got, err := channelinput.ParsePurpose(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ParsePurpose(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "   ", "sms_secret", "email"} {
		_, err := channelinput.ParsePurpose(bad)
		requireFieldError(t, err, "purpose", "sms_secret", "email")
	}

	// NormalizeNameKey
	if k1, k2 := channelinput.NormalizeNameKey("  Ops-Alert 群 "), channelinput.NormalizeNameKey("ops-alert 群"); k1 != k2 || k1 != "ops-alert 群" {
		t.Fatalf("NormalizeNameKey mismatch: %q vs %q", k1, k2)
	}
}

func TestAvailabilityAndErrorDistinction(t *testing.T) {
	ready := channelinput.State{
		Kind:     channelinput.KindWebhook,
		Enabled:  true,
		Purposes: []string{channelinput.PurposeAlert},
		HasURL:   true,
	}

	if avail := channelinput.EvaluateTestable(ready); !avail.Available || avail.Code != "" {
		t.Fatalf("expected ready channel testable, got %+v", avail)
	}
	if avail := channelinput.EvaluateAvailability(ready, channelinput.PurposeAlert); !avail.Available {
		t.Fatalf("expected alert available, got %+v", avail)
	}

	// Purpose mismatch
	mismatch := channelinput.EvaluateAvailability(ready, channelinput.PurposeTask)
	if mismatch.Available || mismatch.Code != channelinput.CodePurposeMismatch || mismatch.Reason == "" {
		t.Fatalf("expected purpose_mismatch, got %+v", mismatch)
	}

	// Invalid or empty purpose also unavailable
	if avail := channelinput.EvaluateAvailability(ready, ""); avail.Available || avail.Code != channelinput.CodePurposeMismatch {
		t.Fatalf("expected purpose_mismatch for empty purpose, got %+v", avail)
	}
	if avail := channelinput.EvaluateAvailability(ready, "other"); avail.Available || avail.Code != channelinput.CodePurposeMismatch {
		t.Fatalf("expected purpose_mismatch for unknown purpose, got %+v", avail)
	}

	// Testable does not require specific purpose, only enabled + supported kind + complete URL
	noPurposes := channelinput.State{Kind: channelinput.KindWebhook, Enabled: true, HasURL: true}
	if avail := channelinput.EvaluateTestable(noPurposes); !avail.Available {
		t.Fatalf("expected enabled webhook with URL to be testable, got %+v", avail)
	}
	if avail := channelinput.EvaluateAvailability(noPurposes, channelinput.PurposeAlert); avail.Available || avail.Code != channelinput.CodePurposeMismatch {
		t.Fatalf("expected purpose_mismatch when purposes empty, got %+v", avail)
	}

	// Disabled
	disabled := channelinput.State{Kind: channelinput.KindWebhook, Enabled: false, Purposes: []string{channelinput.PurposeAlert}, HasURL: true}
	if avail := channelinput.EvaluateTestable(disabled); avail.Available || avail.Code != channelinput.CodeDisabled {
		t.Fatalf("expected disabled, got %+v", avail)
	}
	if avail := channelinput.EvaluateAvailability(disabled, channelinput.PurposeAlert); avail.Available || avail.Code != channelinput.CodeDisabled {
		t.Fatalf("expected disabled, got %+v", avail)
	}

	// Incomplete config
	incomplete := channelinput.State{Kind: channelinput.KindWebhook, Enabled: true, Purposes: []string{channelinput.PurposeAlert}, HasURL: false}
	if avail := channelinput.EvaluateTestable(incomplete); avail.Available || avail.Code != channelinput.CodeIncompleteConfig {
		t.Fatalf("expected incomplete_config, got %+v", avail)
	}
	if avail := channelinput.EvaluateAvailability(incomplete, channelinput.PurposeAlert); avail.Available || avail.Code != channelinput.CodeIncompleteConfig {
		t.Fatalf("expected incomplete_config, got %+v", avail)
	}

	// SMTP is now supported when enabled and configured
	smtpOK := channelinput.State{Kind: channelinput.KindSMTP, Enabled: true, Purposes: []string{channelinput.PurposeAlert}, HasURL: true}
	if avail := channelinput.EvaluateTestable(smtpOK); !avail.Available {
		t.Fatalf("expected smtp testable, got %+v", avail)
	}
	if avail := channelinput.EvaluateAvailability(smtpOK, channelinput.PurposeAlert); !avail.Available {
		t.Fatalf("expected smtp available for alert, got %+v", avail)
	}
	// Unsupported kind (unknown and empty)
	for _, kind := range []string{"unknown", ""} {
		st := channelinput.State{Kind: kind, Enabled: true, Purposes: []string{channelinput.PurposeAlert}, HasURL: true}
		if avail := channelinput.EvaluateTestable(st); avail.Available || avail.Code != channelinput.CodeKindUnsupported {
			t.Fatalf("kind %q: expected kind_unsupported, got %+v", kind, avail)
		}
		if avail := channelinput.EvaluateAvailability(st, channelinput.PurposeAlert); avail.Available || avail.Code != channelinput.CodeKindUnsupported {
			t.Fatalf("kind %q: expected kind_unsupported, got %+v", kind, avail)
		}
	}

	// Pairwise error distinction: duplicate name vs revision conflict vs unavailable vs field errors
	_, fieldErr := channelinput.ParsePurpose("")
	revErr := channelinput.CheckRevision(1, 2)
	dupErr := channelinput.ErrDuplicateName

	if errors.Is(dupErr, channelinput.ErrRevisionConflict) || errors.Is(dupErr, channelinput.ErrChannelUnavailable) {
		t.Fatalf("ErrDuplicateName must be distinct from revision/unavailable errors")
	}
	if errors.Is(revErr, channelinput.ErrDuplicateName) || errors.Is(revErr, channelinput.ErrChannelUnavailable) {
		t.Fatalf("ErrRevisionConflict must be distinct from duplicate/unavailable errors")
	}
	unavailErr := channelinput.ErrChannelUnavailable
	if errors.Is(unavailErr, channelinput.ErrDuplicateName) || errors.Is(unavailErr, channelinput.ErrRevisionConflict) {
		t.Fatalf("ErrChannelUnavailable must be distinct from duplicate/revision errors")
	}
	for _, nonField := range []error{dupErr, revErr, unavailErr} {
		if _, ok := httpx.AsFieldErrors(nonField); ok {
			t.Fatalf("non-validation error %v must not unwrap as FieldErrors", nonField)
		}
	}
	if errors.Is(fieldErr, dupErr) || errors.Is(fieldErr, revErr) || errors.Is(fieldErr, channelinput.ErrChannelUnavailable) {
		t.Fatalf("FieldErrors must not match sentinel domain errors")
	}
}

func TestRedactionStringAndLogValue(t *testing.T) {
	secretURL := "https://hooks.example.org:8443/services/T123/B456/SecretPathToken?sig=SecretQueryVal"
	badURL := "https://admin:UserPassLeak@hooks.example.org/BadPath?k=LeakVal#FragLeak"
	secret := "whsec_SuperSecret999"

	forbidden := []string{
		"https://",
		"/services",
		"T123",
		"B456",
		"SecretPathToken",
		"SecretQueryVal",
		"sig=",
		"admin",
		"UserPassLeak",
		"BadPath",
		"LeakVal",
		"FragLeak",
		secret,
	}

	checkOutput := func(t *testing.T, label, out string, wantSubstr string) {
		t.Helper()
		for _, bad := range forbidden {
			if strings.Contains(out, bad) {
				t.Fatalf("%s leaked sensitive substring %q in output:\n%s", label, bad, out)
			}
		}
		if wantSubstr != "" && !strings.Contains(out, wantSubstr) {
			t.Fatalf("%s missing expected safe substring %q in output:\n%s", label, wantSubstr, out)
		}
	}

	logWithBothHandlers := func(t *testing.T, label string, val any, wantSubstr string) {
		t.Helper()
		checkOutput(t, label+"/Sprint", fmt.Sprint(val), wantSubstr)
		checkOutput(t, label+"/Sprintf+v", fmt.Sprintf("%+v", val), wantSubstr)

		var textBuf, jsonBuf bytes.Buffer
		slog.New(slog.NewTextHandler(&textBuf, nil)).Info("audit", "item", val)
		slog.New(slog.NewJSONHandler(&jsonBuf, nil)).Info("audit", "item", val)
		checkOutput(t, label+"/slogText", textBuf.String(), wantSubstr)
		checkOutput(t, label+"/slogJSON", jsonBuf.String(), wantSubstr)
	}

	createValid := channelinput.CreateChannelRequest{
		Name:          "值班群",
		Kind:          channelinput.KindWebhook,
		Enabled:       true,
		Purposes:      []string{channelinput.PurposeAlert},
		URL:           secretURL,
		SigningSecret: secret,
	}
	createBad := createValid
	createBad.URL = badURL

	updateValid := channelinput.UpdateChannelRequest{
		Revision:           3,
		Name:               "值班群",
		Kind:               channelinput.KindWebhook,
		Enabled:            true,
		Purposes:           []string{channelinput.PurposeAlert},
		URL:                secretURL,
		SigningSecret:      secret,
		ClearSigningSecret: false,
	}
	updateBad := updateValid
	updateBad.URL = badURL

	existingValid := channelinput.Existing{
		Kind:          channelinput.KindWebhook,
		URL:           secretURL,
		HasCredential: true,
		Revision:      3,
	}
	existingBad := existingValid
	existingBad.URL = badURL

	norm, err := channelinput.ValidateCreate(createValid)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	testReq := channelinput.TestChannelRequest{Revision: 3}

	smtp := channelinput.UpdateChannelRequest{
		Kind: channelinput.KindSMTP, SMTPHost: "smtp.example.org", SMTPPort: 587,
		SMTPTo: []string{"admin@example.org"}, SMTPUsername: "admin", ClearSMTPPassword: true,
	}
	logWithBothHandlers(t, "UpdateChannelRequest(smtp)", smtp, "smtp.example.org:587")
	if got := smtp.String(); !strings.Contains(got, "clearSmtpPassword=true") || strings.Contains(got, "clearSigningSecret=true") {
		t.Errorf("wrong credential change: %s", got)
	}
	cfg := channelinput.SMTPConfig{Host: smtp.SMTPHost, Port: smtp.SMTPPort, To: smtp.SMTPTo, Username: smtp.SMTPUsername}
	logWithBothHandlers(t, "Existing(smtp)", channelinput.Existing{Kind: smtp.Kind, SMTP: &cfg, HasCredential: true}, "hasSmtpPassword")
	logWithBothHandlers(t, "Normalized(smtp)", channelinput.Normalized{Kind: smtp.Kind, SMTP: &cfg, ClearCredential: true}, "clearSmtpPassword")
	smtp.ClearSMTPPassword, smtp.SMTPPassword = false, secret
	logWithBothHandlers(t, "UpdateChannelRequest(smtpPassword)", smtp, "smtp.example.org:587")

	logWithBothHandlers(t, "CreateChannelRequest(val)", createValid, "hooks.example.org:8443")
	logWithBothHandlers(t, "CreateChannelRequest(ptr)", &createValid, "hooks.example.org:8443")
	logWithBothHandlers(t, "CreateChannelRequest(badURL)", createBad, "")
	logWithBothHandlers(t, "UpdateChannelRequest(val)", updateValid, "hooks.example.org:8443")
	logWithBothHandlers(t, "UpdateChannelRequest(ptr)", &updateValid, "hooks.example.org:8443")
	logWithBothHandlers(t, "UpdateChannelRequest(badURL)", updateBad, "")
	logWithBothHandlers(t, "Existing(val)", existingValid, "hooks.example.org:8443")
	logWithBothHandlers(t, "Existing(ptr)", &existingValid, "hooks.example.org:8443")
	logWithBothHandlers(t, "Existing(badURL)", existingBad, "")
	logWithBothHandlers(t, "Normalized(val)", norm, "hooks.example.org:8443")
	logWithBothHandlers(t, "Normalized(ptr)", &norm, "hooks.example.org:8443")
	logWithBothHandlers(t, "TestChannelRequest(val)", testReq, "3")
	logWithBothHandlers(t, "TestChannelRequest(ptr)", &testReq, "3")
}

func TestFlatJSONAndOpenAPIReflectSchemaG01(t *testing.T) {
	// Verify exact flat JSON keys for UpdateChannelRequest.
	raw := `{"revision":2,"name":"告警群","kind":"webhook","enabled":true,"purposes":["alert"],"url":"https://hooks.example.org/h","signingSecret":"sec","clearSigningSecret":false}`
	var up channelinput.UpdateChannelRequest
	if err := json.Unmarshal([]byte(raw), &up); err != nil {
		t.Fatalf("unmarshal update request: %v", err)
	}
	if up.Revision != 2 || up.Name != "告警群" || up.Kind != "webhook" || !up.Enabled || len(up.Purposes) != 1 || up.URL != "https://hooks.example.org/h" || up.SigningSecret != "sec" {
		t.Fatalf("unexpected decoded UpdateChannelRequest: %#v", up)
	}

	// Verify G01 reflection schema: every property has Chinese label title, sensitive fields writeOnly.
	schemas := map[string]any{}
	openapi.ReflectSchema(channelinput.CreateChannelRequest{}, schemas)
	openapi.ReflectSchema(channelinput.UpdateChannelRequest{}, schemas)
	openapi.ReflectSchema(channelinput.TestChannelRequest{}, schemas)

	for _, name := range []string{"CreateChannelRequest", "UpdateChannelRequest", "TestChannelRequest"} {
		obj, ok := schemas[name].(map[string]any)
		if !ok {
			t.Fatalf("missing reflected schema %s", name)
		}
		props, _ := obj["properties"].(map[string]any)
		if len(props) == 0 {
			t.Fatalf("empty properties for schema %s", name)
		}
		for field, rawProp := range props {
			pm, _ := rawProp.(map[string]any)
			if title, _ := pm["title"].(string); strings.TrimSpace(title) == "" {
				t.Fatalf("schema %s.%s missing title (label tag)", name, field)
			}
		}
	}

	for _, name := range []string{"CreateChannelRequest", "UpdateChannelRequest"} {
		props := schemas[name].(map[string]any)["properties"].(map[string]any)
		for _, secretField := range []string{"url", "signingSecret", "smtpPassword"} {
			pm := props[secretField].(map[string]any)
			if wo, _ := pm["writeOnly"].(bool); !wo {
				t.Fatalf("schema %s.%s expected writeOnly=true, got %+v", name, secretField, pm)
			}
		}
	}
}
