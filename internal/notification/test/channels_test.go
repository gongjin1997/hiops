package notification_test

import (
	"strings"
	"testing"

	"hiops/internal/notification"
)

func TestNotificationManagementPostgres(t *testing.T) {
	f := newFixture(t)
	f.status("unconfigured")
	var list notification.ChannelList
	f.call("GET", channels, admin, "", nil, 200, &list)
	if list.Total != 0 || list.Items == nil || strings.Join(list.Capabilities.Kinds, ",") != "webhook,wecom,dingtalk,feishu,smtp" || strings.Join(list.Capabilities.Purposes, ",") != "alert,task" {
		t.Fatal("capabilities or empty collection")
	}
	f.call("GET", channels, "", "", nil, 401, nil)
	f.call("GET", channels, "readuser", "", nil, 403, nil)
	f.call("POST", channels, "operator", "forbidden", object{}, 403, nil)
	f.call("POST", channels, admin, "", object{}, 400, nil)
	f.call("POST", channels, admin, "unsupported-kind", object{"name": "sms", "kind": "sms"}, 422, nil)
	f.call("POST", channels, admin, "smtp-incomplete", object{"name": "mail", "kind": "smtp", "enabled": true, "purposes": []string{"alert"}}, 422, nil)
	f.call("POST", channels, admin, "inactive", object{"name": "inactive", "kind": "webhook"}, 201, nil)
	f.status("unconfigured")
	c := f.create("  Channel A  ", "task", "alert", "alert")
	if c.Name != "Channel A" || strings.Join(c.Purposes, ",") != "alert,task" {
		t.Fatal("normalization")
	}
	f.call("POST", channels, admin, "duplicate", object{"name": "channel a", "kind": "webhook"}, 422, nil)
	f.status("configured_untested")
	id := f.submit(c, "test")
	if id != f.submit(c, "test") {
		t.Fatal("test repeated")
	}
	f.call("GET", tests+id, "readuser", "", nil, 403, nil)
	f.call("POST", channels+"/"+c.ID+"/test", admin, "test", object{"revision": 2}, 409, nil)
	f.result(id, "pending")
	f.seen("")
	f.drain(notification.KindWebhook, 1)
	f.result(id, "succeeded")
	f.status("configured_tested")
	f.seen("test")
	f.drain(notification.KindWebhook, 0)
	raw := f.call("GET", options+"alert", "readuser", "", nil, 200, nil).Body.String()
	if strings.Contains(raw, "127.0.0.1") || strings.Contains(raw, "hasSigningSecret") || !strings.Contains(raw, c.ID) {
		t.Fatal("bad candidate projection")
	}
	f.call("GET", options+"task", "operator", "", nil, 200, nil)
	f.call("GET", options+"other", "operator", "", nil, 422, nil)
	f.call("GET", strings.Replace(options, "main", "other", 1)+"alert", "operator", "", nil, 404, nil)
	f.call("GET", channels, admin, "", nil, 200, &list)
	if list.Total != 2 || list.Items[0].LastTest == nil || list.Items[0].LastTest.TestID != id {
		t.Fatal("missing current test")
	}
	path := channels + "/" + c.ID
	f.call("PUT", path, admin, "invalid-secret", object{"name": c.Name, "revision": 1, "url": f.receiver.URL + "/changed", "clearSigningSecret": true}, 422, nil)
	f.call("PUT", path, admin, "disable", object{"name": c.Name, "revision": 1, "purposes": c.Purposes}, 200, &c)
	if c.Enabled || !c.HasURL || !c.HasSigningSecret || c.Revision != 2 {
		t.Fatal("disable did not preserve credentials")
	}
	f.call("PUT", path, admin, "stale", object{"name": c.Name, "revision": 1}, 409, nil)
	f.call("POST", path+"/test", admin, "disabled", object{"revision": 2}, 422, nil)
	f.status("unconfigured")
	var opts notification.NotificationOptions
	f.call("GET", options+"alert", admin, "", nil, 200, &opts)
	if len(opts.Items) != 0 {
		t.Fatal("disabled candidate")
	}
	f.call("PUT", path, admin, "clear", object{"name": c.Name, "revision": 2, "enabled": true, "purposes": c.Purposes, "clearSigningSecret": true}, 200, &c)
	if c.HasSigningSecret || c.LastTest != nil || !c.HasURL {
		t.Fatal("clearing signing key")
	}
	f.status("configured_untested")
	f.count(`SELECT count(*) FROM audit_platform_logs WHERE action='notification.channel.test'`, 1)
	f.count(`SELECT count(*) FROM notification_deliveries`, 1)
	t.Log("201 create, 202 pending, receipt succeeded, 409 stale, 422 duplicate and unavailable, 403 non-admin, 1 signed HTTPS receipt")
}
