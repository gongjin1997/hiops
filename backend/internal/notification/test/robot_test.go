package notification_test

import (
	"context"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"hiops/internal/notification"
	"hiops/internal/notification/robot"
	"hiops/internal/outbound"
	"hiops/internal/store"
)

const wecomHost = "qyapi.weixin.qq.com"
const robotURL = "https://" + wecomHost + "/cgi-bin/webhook/send?key=fixture-hook-marker"

func (f *fixture) robotPolicy(hosts ...string) {
	f.t.Helper()
	f.call("PUT", system+"/settings/security", admin, "", object{"outboundStrict": true, "outboundAllowlist": hosts, "auditRetentionDays": 180}, 200, nil)
}

func TestRobotPolicyPostgres(t *testing.T) {
	f := newFixture(t)
	var addr atomic.Value
	addr.Store("203.0.113.11")
	outbound.SetOutboundLookupHostForTest(func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP(addr.Load().(string))}, nil
	})
	t.Cleanup(func() { outbound.SetOutboundLookupHostForTest(nil) })
	create := object{"name": "合成渠道", "enabled": true, "kind": "wecom", "url": robotURL, "purposes": []string{"alert"}}
	for _, list := range [][]string{{}, {"203.0.113.11"}, {"203.0.113.0/24", "open.feishu.cn"}} {
		f.robotPolicy(list...)
		w := f.call("POST", channels, admin, store.UID(), create, 422, nil)
		if !strings.Contains(w.Body.String(), wecomHost) || !strings.Contains(w.Body.String(), "VALIDATION_FAILED") {
			t.Fatal("missing policy hint")
		}
	}
	f.robotPolicy(wecomHost)
	for _, ip := range []string{"169.254.169.254", "127.0.0.1", "10.0.0.2"} {
		addr.Store(ip)
		f.call("POST", channels, admin, store.UID(), create, 422, nil)
		generic := object{"name": "普通", "enabled": true, "kind": "webhook", "url": robotURL, "purposes": []string{"alert"}}
		f.call("POST", channels, admin, store.UID(), generic, 422, nil)
	}
	addr.Store("203.0.113.11")
	for _, raw := range []string{"http://" + wecomHost, "https://" + wecomHost + ":444", "https://" + wecomHost + ".example", "https://open.feishu.cn", "https://" + wecomHost + "@open.feishu.cn"} {
		create["url"] = raw
		f.call("POST", channels, admin, store.UID(), create, 422, nil)
	}
	create["url"] = robotURL
	create["signingSecret"] = signing
	f.call("POST", channels, admin, store.UID(), create, 422, nil)
	f.count("SELECT count(*) FROM notification_channels", 0)
	f.count("SELECT count(*) FROM audit_platform_logs WHERE action='notification.channel.create'", 0)
	delete(create, "signingSecret")
	var c notification.Channel
	f.call("POST", channels, admin, store.UID(), create, 201, &c)
	f.count("SELECT count(*) FROM notification_channels WHERE kind='wecom' AND signing_enc IS NULL AND octet_length(url_enc)>0", 1)
	if c.Kind != "wecom" || c.URLHost != wecomHost || !c.HasURL || c.HasSigningSecret {
		t.Fatal("incorrect robot projection")
	}
	f.robotPolicy(wecomHost, "oapi.dingtalk.com", "open.feishu.cn", "127.0.0.1")
	for kind, host := range map[string]string{"dingtalk": "oapi.dingtalk.com", "feishu": "open.feishu.cn"} {
		create["name"], create["kind"], create["url"], create["signingSecret"] = kind, kind, "https://"+host+":443/fixture-hook-marker", signing
		var other notification.Channel
		f.call("POST", channels, admin, store.UID(), create, 201, &other)
		if other.Kind != kind || other.URLHost != host || !other.HasSigningSecret {
			t.Fatal("masked host and signing state")
		}
		f.call("PUT", channels+"/"+other.ID, admin, store.UID(), object{"name": kind, "enabled": true, "purposes": []string{"alert"}, "revision": 1}, 200, &other)
		if other.Kind != kind || !other.HasURL || !other.HasSigningSecret {
			t.Fatal("empty edit lost connection")
		}
	}
	id := f.submit(c, "policy")
	f.robotPolicy("oapi.dingtalk.com")
	// Any accidental dial must be refused even if the host check regresses.
	addr.Store("169.254.169.254")
	f.drain(notification.KindWebhook, 1)
	result := f.result(id, "failed")
	if !strings.Contains(result.Message, wecomHost) {
		t.Fatal("missing exact domain on revoked policy")
	}
	t.Log("revocation", result.Message)
	f.count("SELECT count(*) FROM notification_robot_slots", 0)
	f.seen("")
}

func TestRobotRateWindowsPostgres(t *testing.T) {
	f := newFixture(t)
	u, _ := url.Parse(robotURL)
	reserve := func(kind string, u *url.URL, want bool) {
		t.Helper()
		got, err := robot.Reserve(t.Context(), f.s.DB, kind, u)
		if err != nil || got != want {
			t.Fatalf("reserve %s got=%t want=%t err=%v", kind, got, want, err)
		}
	}
	var granted atomic.Int32
	var work sync.WaitGroup
	f.s.DB.SetMaxOpenConns(6)
	for range 24 {
		work.Go(func() {
			ok, err := robot.Reserve(t.Context(), f.s.DB, "wecom", u)
			if err != nil {
				t.Error(err)
			}
			if ok {
				granted.Add(1)
			}
		})
	}
	work.Wait()
	if granted.Load() != 20 {
		t.Fatalf("reserved %d", granted.Load())
	}
	u.RawQuery += "&extra=1"
	reserve("wecom", u, false)
	u.RawQuery = "key=another"
	reserve("wecom", u, true)
	f.exec("UPDATE notification_robot_slots SET reserved_at=now()-interval '61 seconds'")
	reserve("wecom", u, true)
	f.count("SELECT count(*) FROM notification_robot_slots", 1)
	u, _ = url.Parse("https://oapi.dingtalk.com/robot/send?access_token=sample")
	for range 20 {
		reserve("dingtalk", u, true)
	}
	u.RawQuery += "&timestamp=2&sign=changed"
	reserve("dingtalk", u, false)
	f.exec("DELETE FROM notification_robot_slots")
	u, _ = url.Parse("https://open.feishu.cn/open-apis/bot/v2/hook/sample")
	reserve("feishu", u, true)
	f.exec(`INSERT INTO notification_robot_slots(recipient,reserved_at) SELECT recipient,clock_timestamp() FROM notification_robot_slots CROSS JOIN generate_series(1,4);
 UPDATE notification_robot_slots SET reserved_at=statement_timestamp()`)
	reserve("feishu", u, false)
	f.exec(`INSERT INTO notification_robot_slots(recipient,reserved_at) SELECT recipient,clock_timestamp() FROM notification_robot_slots CROSS JOIN generate_series(1,19);
 UPDATE notification_robot_slots SET reserved_at=now()-interval '2 seconds'`)
	reserve("feishu", u, false)
	f.count("SELECT count(*) FROM notification_robot_slots WHERE length(recipient)=64", 100)
}

func TestRobotThrottleRetryPostgres(t *testing.T) {
	f := newFixture(t)
	f.robotPolicy(wecomHost)
	var lookups atomic.Int32
	// Only the save and four preflight checks may resolve. A second lookup
	// during a dial fails closed. Never resolve a real host.
	outbound.SetOutboundLookupHostForTest(func(context.Context, string) ([]net.IP, error) {
		if lookups.Add(1) > 1 {
			return nil, context.Canceled
		}
		return []net.IP{net.ParseIP("203.0.113.11")}, nil
	})
	t.Cleanup(func() { outbound.SetOutboundLookupHostForTest(nil) })
	var c notification.Channel
	f.call("POST", channels, admin, "test", object{"name": "限流", "enabled": true, "kind": "wecom", "url": robotURL, "purposes": []string{"alert"}}, 201, &c)
	u, _ := url.Parse(robotURL)
	for range 20 {
		ok, err := robot.Reserve(t.Context(), f.s.DB, "wecom", u)
		if err != nil || !ok {
			t.Fatal("fill rate window")
		}
	}
	id := f.submit(c, "limited")
	for attempt := 1; attempt <= 4; attempt++ {
		lookups.Store(0)
		f.drain(notification.KindWebhook, 1)
		if lookups.Load() != 1 {
			t.Fatal("unexpected network attempt")
		}
		if attempt == 4 {
			break
		}
		got := f.result(id, "pending")
		if !strings.Contains(got.Message, "一分钟后重试") {
			t.Fatal("missing rate limit message")
		}
		f.count(`SELECT count(*) FROM scheduler_tasks WHERE kind='notification.webhook' AND state='queued' AND external_ref IS NULL AND run_after>=updated_at+interval '59 seconds'`, 1)
		f.exec(`UPDATE scheduler_tasks SET run_after=clock_timestamp() WHERE kind='notification.webhook' AND state='queued'`)
	}
	t.Log("throttle", f.result(id, "failed").Message)
	f.drain(notification.KindWebhook, 0)
	f.count(`SELECT count(*) FROM notification_deliveries WHERE status='failed' AND attempts=4`, 1)
}
