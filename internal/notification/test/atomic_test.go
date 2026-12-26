package notification_test

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/keyring/rotate"
	"hiops/internal/notification"
	"hiops/internal/store"
)

func pair(f *fixture, method, path, user string, keys [2]string, body any) [2]*httptest.ResponseRecorder {
	ready := make(chan struct{})
	done := make(chan *httptest.ResponseRecorder, 2)
	for _, key := range keys {
		go func() { <-ready; done <- f.request(method, path, user, key, body) }()
	}
	close(ready)
	return [2]*httptest.ResponseRecorder{<-done, <-done}
}

func TestNotificationConcurrentWritesPostgres(t *testing.T) {
	f := newFixture(t)
	create := object{"name": "并发", "kind": "webhook", "enabled": true, "url": f.receiver.URL + target, "signingSecret": signing, "purposes": []string{"alert"}}
	requests := pair(f, "POST", channels, admin, [2]string{"create", "create"}, create)
	var c notification.Channel
	if requests[0].Code != 201 || requests[1].Code != 201 || requests[0].Body.String() != requests[1].Body.String() ||
		requests[0].Header().Get(httpx.IdempotencyReplayedHeader) == requests[1].Header().Get(httpx.IdempotencyReplayedHeader) ||
		json.Unmarshal(requests[0].Body.Bytes(), &c) != nil {
		t.Fatal("concurrent create did not replay once")
	}
	f.count(`SELECT count(*) FROM audit_platform_logs WHERE action='notification.channel.create'`, 1)
	f.call("POST", channels, admin, "create", object{"kind": "webhook", "name": "changed"}, 409, nil)
	path := channels + "/" + c.ID
	requests = pair(f, "POST", path+"/test", admin, [2]string{"test", "test"}, object{"revision": 1})
	if requests[0].Code != 202 || requests[1].Code != 202 || requests[0].Body.String() != requests[1].Body.String() {
		t.Fatal("test idempotency")
	}
	f.count(`SELECT count(*) FROM notification_deliveries`, 1)
	f.count(`SELECT count(*) FROM audit_platform_logs WHERE action='notification.channel.test'`, 1)
	work := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := f.s.SchedulerRunner().ProcessKindOnceForTest(t.Context(), notification.KindWebhook)
			work <- err
		}()
	}
	for i := 0; i < 2; i++ {
		if err := <-work; err != nil {
			t.Fatal(err)
		}
	}
	f.seen("test")
	check, _ := f.check()
	binding := object{"revision": 0, "channelIds": []string{c.ID}, "events": []string{"triggered"}}
	requests = pair(f, "PUT", check+"/notification-binding", "operator", [2]string{"bind1", "bind2"}, binding)
	codes := []int{requests[0].Code, requests[1].Code}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{200, 409}) {
		t.Fatalf("initial binding race %v", codes)
	}
	f.count(`SELECT count(*) FROM notification_bindings WHERE revision=1`, 1)
	f.count(`SELECT count(*) FROM audit_env_events WHERE action='notification.binding.update'`, 1)
	requests = pair(f, "PUT", path, admin, [2]string{"update1", "update2"}, object{"name": "并发", "revision": 1, "enabled": true, "purposes": []string{"alert"}})
	codes = []int{requests[0].Code, requests[1].Code}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{200, 409}) {
		t.Fatalf("update race %v", codes)
	}
	requests = pair(f, "POST", channels, admin, [2]string{"new1", "new2"}, object{"name": "重名", "kind": "webhook"})
	codes = []int{requests[0].Code, requests[1].Code}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{201, 422}) {
		t.Fatalf("name race %v", codes)
	}
	t.Log("two writers and two consumers. One create, one test, one signed receipt. Initial binding and edit return 200/409, duplicate names 201/422")
}

func TestNotificationAtomicRollbackPostgres(t *testing.T) {
	f := newFixture(t)
	in := object{"name": "事务", "kind": "webhook", "enabled": true, "url": f.receiver.URL + target, "signingSecret": signing, "purposes": []string{"alert"}}
	f.exec(`CREATE FUNCTION reject_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture rejected'; END $$;
 CREATE TRIGGER reject_replay BEFORE INSERT ON api_idempotency_keys FOR EACH ROW EXECUTE FUNCTION reject_write()`)
	f.call("POST", channels, admin, "new", in, 500, nil)
	f.count(`SELECT count(*) FROM notification_channels`, 0)
	f.count(`SELECT count(*) FROM audit_platform_logs WHERE action LIKE 'notification.%'`, 0)
	f.exec(`DROP TRIGGER reject_replay ON api_idempotency_keys`)
	var c notification.Channel
	f.call("POST", channels, admin, "new", in, 201, &c)
	f.exec(`CREATE TRIGGER reject_test BEFORE INSERT ON audit_platform_logs FOR EACH ROW EXECUTE FUNCTION reject_write()`)
	f.call("POST", channels+"/"+c.ID+"/test", admin, "one", object{"revision": 1}, 500, nil)
	f.count(`SELECT count(*) FROM notification_deliveries`, 0)
	f.count(`SELECT count(*) FROM api_idempotency_keys WHERE scope_key LIKE 'atomic:%'`, 1)
	f.exec(`DROP TRIGGER reject_test ON audit_platform_logs`)
	f.submit(c, "one")
	f.drain(notification.KindWebhook, 1)
	f.seen("test")
	f.count(`SELECT count(*) FROM api_idempotency_keys WHERE scope_key LIKE 'atomic:%'`, 2)
	t.Log("replay store failure rolled back channel and audit. Audit failure rolled back accepted test. Same key retried once after repair")
}

func TestNotificationKeyringAndRedactionPostgres(t *testing.T) {
	f := newFixture(t)
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	c := f.create("加密测试", "task")
	path := channels + "/" + c.ID
	var urlBefore, signBefore []byte
	get := func() ([]byte, []byte) {
		var u, s []byte
		if err := f.s.DB.QueryRow(`SELECT url_enc,signing_enc FROM notification_channels WHERE id=$1`, c.ID).Scan(&u, &s); err != nil {
			t.Fatal(err)
		}
		if sensitive(string(u)) || sensitive(string(s)) || len(s) == 0 || len(u) == 0 {
			t.Fatal("plaintext or missing channel material")
		}
		return u, s
	}
	urlBefore, signBefore = get()
	f.call("PUT", path, admin, "edit", object{"revision": 1, "name": "留空沿用", "enabled": true, "purposes": c.Purposes}, 200, &c)
	u, s := get()
	if !bytes.Equal(u, urlBefore) || !bytes.Equal(s, signBefore) {
		t.Fatal("empty edit replaced ciphertext")
	}
	f.response.Store(503)
	id := f.submit(c, "test")
	f.drain(notification.KindWebhook, 1)
	f.result(id, "failed")
	f.drain(notification.KindWebhook, 0)
	f.seen("test")
	for _, sql := range []string{
		`SELECT row_to_json(a)::text FROM audit_platform_logs a WHERE action LIKE 'notification.%'`,
		`SELECT convert_from(response_body,'UTF8')||scope_key||idem_key FROM api_idempotency_keys WHERE scope_key LIKE 'atomic:%'`,
		`SELECT row_to_json(d)::text FROM notification_deliveries d`,
		`SELECT row_to_json(t)::text FROM scheduler_tasks t WHERE kind='notification.webhook'`,
	} {
		rows, err := f.s.DB.Query(sql)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for rows.Next() {
			var raw string
			if err = rows.Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if sensitive(raw) {
				t.Fatal("sensitive content persisted")
			}
			count++
		}
		rows.Close()
		if rows.Err() != nil || count == 0 {
			t.Fatal("empty proof")
		}
	}
	if sensitive(logs.String()) {
		t.Fatal("sensitive server log")
	}
	f.exec(`ALTER TABLE approval_notification_channels RENAME TO archived_channels; ALTER TABLE approval_webhook_deliveries RENAME TO archived_deliveries`)
	k1, k2 := strings.Repeat("38", 32), strings.Repeat("4c", 32)
	both, err := keyring.New("k2", map[string]string{"k1": k1, "k2": k2}, "k1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = both.Open("notification-url:"+store.UID(), u); err == nil {
		t.Fatal("wrong channel accepted")
	}
	if _, err = both.Open("notification-signing:"+c.ID, u); err == nil {
		t.Fatal("wrong field accepted")
	}
	if _, err = rotate.RotateAll(t.Context(), f.s.DB, both, "main", 1); err != nil {
		t.Fatal(err)
	}
	fresh, err := keyring.New("k2", map[string]string{"k2": k2}, "")
	if err != nil {
		t.Fatal(err)
	}
	report, err := rotate.VerifyAll(t.Context(), f.s.DB, fresh, "main")
	if err != nil || report.FailedCount != 0 || report.LegacyCount != 0 {
		t.Fatalf("verify failed %v", err)
	}
	var checked int64
	for _, sc := range report.Stores {
		if sc.Store == "notification_channels" {
			checked = sc.Active
		}
	}
	if checked != 2 {
		t.Fatalf("active notification credentials=%d", checked)
	}
	u, s = get()
	raw, e := fresh.Open("notification-url:"+c.ID, u)
	ss, e2 := fresh.Open("notification-signing:"+c.ID, s)
	if e != nil || e2 != nil || string(raw) != f.receiver.URL+target || string(ss) != signing {
		t.Fatal("rotation did not preserve channel values")
	}
	f.count(`SELECT count(*) FROM notification_channels WHERE revision=2`, 1)
	t.Log("both credential fields opened with new key only. No raw URL, signing material or recipient diagnostic found in logs, audit, queue or replay response")
}
