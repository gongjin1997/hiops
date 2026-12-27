package notification_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/notification"
	"hiops/internal/scheduler"
	"hiops/internal/store"
)

func (f *fixture) pauseOne() *waitForReceipt {
	p := &waitForReceipt{entered: make(chan struct{}), release: make(chan struct{})}
	f.hold.Store(p)
	return p
}

func (f *fixture) inFlight(c notification.Channel) (string, func()) {
	f.t.Helper()
	pause := f.pauseOne()
	id := f.submit(c, store.UID())
	finished := make(chan error, 1)
	go func() {
		_, err := f.s.SchedulerRunner().ProcessKindOnceForTest(f.t.Context(), notification.KindWebhook)
		finished <- err
	}()
	select {
	case <-pause.entered:
	case <-time.After(4 * time.Second):
		close(pause.release)
		f.t.Fatal("receiver not reached")
	}
	return id, func() {
		close(pause.release)
		if err := <-finished; err != nil {
			f.t.Fatal(err)
		}
	}
}

func TestNotificationLatestAcceptedTestPostgres(t *testing.T) {
	f := newFixture(t)
	c := f.create("异步", "alert")
	f.response.Store(503)
	older, releaseOld := f.inFlight(c)
	f.response.Store(204)
	current := f.submit(c, "latest")
	f.drain(notification.KindWebhook, 1)
	f.result(current, "succeeded")
	releaseOld()
	f.result(older, "failed")
	f.status("configured_tested")
	var list notification.ChannelList
	f.call("GET", channels, admin, "", nil, 200, &list)
	if len(list.Items) != 1 || list.Items[0].LastTest == nil || list.Items[0].LastTest.TestID != current {
		t.Fatal("late result replaced newer test")
	}
	oldRevision, releaseRevision := f.inFlight(c)
	f.status("configured_untested")
	f.call("PUT", channels+"/"+c.ID, admin, "changed", object{"name": c.Name, "revision": c.Revision, "enabled": true, "url": f.receiver.URL + "/new", "signingSecret": signing, "purposes": c.Purposes}, 200, &c)
	releaseRevision()
	f.result(oldRevision, "succeeded")
	f.status("configured_untested")
	f.call("GET", channels, admin, "", nil, 200, &list)
	if list.Items[0].LastTest != nil {
		t.Fatal("stale revision appeared in list")
	}
	f.response.Store(403)
	failed := f.submit(c, "failed")
	f.drain(notification.KindWebhook, 1)
	f.result(failed, "failed")
	second := f.create("另一项", "task")
	f.status("test_failed")
	f.response.Store(204)
	f.submit(second, "passed")
	f.drain(notification.KindWebhook, 1)
	f.status("test_failed")
	f.submit(c, "pending")
	f.status("configured_untested")
	f.drain(notification.KindWebhook, 1)
	f.status("configured_tested")
	t.Log("earlier failed receipt did not replace later success, response after changing address remained historical. Worst enabled current result wins")
}

func TestNotificationOutboundAndUnknownPostgres(t *testing.T) {
	f := newFixture(t)
	c := f.create("收件测试", "alert")
	for _, tc := range []struct {
		code   int32
		status string
	}{{302, "failed"}, {503, "failed"}, {0, "unknown"}, {200, "unknown"}} {
		f.response.Store(tc.code)
		id := f.submit(c, store.UID())
		f.drain(notification.KindWebhook, 1)
		f.result(id, tc.status)
		f.drain(notification.KindWebhook, 0)
	}
	f.status("configured_untested")
	f.response.Store(204)
	p := f.pauseOne()
	timeout := f.submit(c, "timeout")
	f.drain(notification.KindWebhook, 1)
	close(p.release)
	f.result(timeout, "unknown")
	f.status("configured_untested")
	f.count(`SELECT count(*) FROM scheduler_tasks WHERE kind='notification.webhook' AND state='reconcile'`, 3)
	f.seen("test,test,test,test,test")
	f.policy(false)
	f.call("POST", channels, admin, "blocked", object{"name": "拒绝", "kind": "webhook", "url": f.receiver.URL + target}, 422, nil)
	denied := f.submit(c, "denied")
	f.drain(notification.KindWebhook, 1)
	f.result(denied, "failed")
	f.seen("test,test,test,test,test")
	f.call("PUT", channels+"/"+c.ID, admin, "disable", object{"revision": 1, "name": c.Name, "enabled": false, "purposes": c.Purposes}, 200, &c)
	f.status("unconfigured")
	f.policy(true)
	// Use a second local TLS endpoint with a certificate for 127.0.0.1, not localhost.
	// Its deliberately untrusted identity must fail before any HTTP request reaches it.
	wrong := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("bad TLS identity received a request") }))
	defer wrong.Close()
	wrongHost := strings.Replace(wrong.URL, "127.0.0.1", "localhost", 1)
	f.call("PUT", system+"/settings/security", admin, "", object{"outboundStrict": true, "outboundAllowlist": []string{"127.0.0.1", "::1"}, "auditRetentionDays": 180}, 200, nil)
	var mismatch notification.Channel
	f.call("POST", channels, admin, "untrusted", object{"name": "证书", "kind": "webhook", "url": wrongHost, "enabled": true, "purposes": []string{"alert"}}, 201, &mismatch)
	id := f.submit(mismatch, "tls")
	f.drain(notification.KindWebhook, 1)
	f.result(id, "failed")
	f.call("PUT", channels+"/"+c.ID, admin, "unsigned", object{"name": c.Name, "revision": c.Revision, "enabled": true, "purposes": c.Purposes, "clearSigningSecret": true}, 200, &c)
	f.unsigned.Store(true)
	id = f.submit(c, "no-signature")
	f.drain(notification.KindWebhook, 1)
	f.result(id, "succeeded")
	t.Log("302 not followed, 503 no automatic test retry, reset, oversized body and timeout unknown. Revoked policy blocked delivery, hostname mismatch failed, optional unsigned send passed")
}

func TestNotificationCrashFencePostgres(t *testing.T) {
	f := newFixture(t)
	c := f.create("中断", "task")
	id := f.submit(c, "crash")
	// Model a worker exiting between external request and its result commit.
	_, inserted, err := scheduler.Enqueue(t.Context(), f.s.DB, scheduler.EnqueueInput{Kind: notification.KindWebhook, Env: scheduler.PlatformEnv, DedupeKey: id})
	if err != nil || !inserted {
		t.Fatal("unable to create crash fixture")
	}
	task, err := scheduler.Claim(t.Context(), f.s.DB, scheduler.Kind{Name: notification.KindWebhook}, "first")
	if err != nil || task == nil {
		t.Fatal("unable to claim")
	}
	if err = task.StartExternal(t.Context(), f.s.DB, id); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE scheduler_tasks SET lease_until=now()-interval '1 minute' WHERE id=$1`, task.ID)
	f.drain(notification.KindWebhook, 1)
	f.result(id, "unknown")
	if err = task.CompleteDB(t.Context(), f.s.DB); !errors.Is(err, scheduler.ErrLeaseLost) {
		t.Fatal("late claimant was not fenced")
	}
	f.drain(notification.KindWebhook, 0)
	f.seen("")
	f.count(`SELECT count(*) FROM scheduler_tasks WHERE kind='notification.webhook' AND state='reconcile'`, 1)
}

func TestNotificationRetryAndCancellationPostgres(t *testing.T) {
	f := newFixture(t)
	path, healthy := f.check()
	c := f.create("重试", "alert")
	route := f.bind(path, c.ID, []string{"triggered", "recovered"}, "operator")
	run := func(value bool) {
		t.Helper()
		healthy.Store(value)
		f.call("POST", path+"/run", "operator", "", nil, 200, nil)
	}
	due := func() {
		f.exec(`UPDATE scheduler_tasks SET run_after=clock_timestamp() WHERE kind='notification.webhook' AND state='queued'`)
	}
	f.response.Store(503)
	run(false)
	for i := range 3 {
		f.drain(notification.KindWebhook, 1)
		if i < 2 {
			f.count(`SELECT count(*) FROM scheduler_tasks WHERE kind='notification.webhook' AND state='queued' AND external_ref IS NULL AND run_after>updated_at`, 1)
			due()
		}
	}
	f.drain(notification.KindWebhook, 0)
	f.seen("triggered,triggered,triggered")
	if f.deliveries[0] != f.deliveries[1] || f.deliveries[1] != f.deliveries[2] {
		t.Fatal("retries used different delivery identities")
	}
	f.count(`SELECT count(*) FROM notification_deliveries WHERE status='failed' AND attempts=3`, 1)
	f.count(`SELECT count(*) FROM observe_incidents WHERE state='open'`, 1)
	f.response.Store(429)
	run(true)
	f.drain(notification.KindWebhook, 1)
	f.call("PUT", route, "operator", "unbind", object{"revision": 1, "channelIds": []string{}, "events": []string{}}, 200, nil)
	due()
	f.drain(notification.KindWebhook, 1)
	f.seen("triggered,triggered,triggered,recovered")
	f.response.Store(204)
	f.call("PUT", route, "operator", "rebind", object{"revision": 2, "channelIds": []string{c.ID}, "events": []string{"triggered"}}, 200, nil)
	run(false)
	f.call("PUT", channels+"/"+c.ID, admin, "disable", object{"revision": 1, "name": c.Name, "enabled": false, "purposes": c.Purposes}, 200, &c)
	f.drain(notification.KindWebhook, 1)
	f.seen("triggered,triggered,triggered,recovered")
	f.count(`SELECT count(*) FROM notification_deliveries WHERE status='cancelled'`, 2)
	f.count(`SELECT count(*) FROM observe_incidents WHERE state='open'`, 1)
	f.count(`SELECT count(*) FROM observe_incidents WHERE state='resolved'`, 1)
	t.Log("503 stopped after three attempts using one identity. Unbinding cancelled a 429 retry, disabling cancelled a queued event. Original incidents survived")
}
