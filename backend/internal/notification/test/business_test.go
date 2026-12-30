package notification_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/deploy/flow"
	"hiops/internal/notification"
	"hiops/internal/observe"
	"hiops/internal/store"
)

func (f *fixture) check() (string, *atomic.Bool) {
	healthy := &atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	}))
	f.t.Cleanup(srv.Close)
	var rule observe.CheckDefinition
	f.call("POST", main+"/checks", "operator", "", object{"name": "周期服务检查", "scopeType": "periodic", "checkType": "http", "executor": "platform", "periodSeconds": 3600, "attempts": 1, "timeoutSeconds": 2, "alertAfterFailures": 1,
		"config": object{"method": "GET", "url": srv.URL + "/health", "expectStatusMin": 200, "expectStatusMax": 299}}, 201, &rule)
	return main + "/checks/" + rule.ID, healthy
}

func (f *fixture) bind(path, cid string, events []string, actor string) string {
	f.t.Helper()
	route := path + "/notification-binding"
	var b notification.NotificationBinding
	f.call("GET", route, "readuser", "", nil, 200, &b)
	if b.Revision != 0 || b.Events == nil || b.ChannelIDs == nil {
		f.t.Fatal("missing empty binding")
	}
	in := object{"revision": 0, "channelIds": []string{cid}, "events": events}
	f.call("PUT", route, "readuser", "unauthorized", in, 403, nil)
	f.call("PUT", strings.Replace(route, "/main/", "/other/", 1), admin, "cross-project", in, 404, nil)
	f.call("PUT", route, actor, "bind", in, 200, &b)
	if b.Revision != 1 || len(b.ChannelIDs) != 1 || b.ChannelIDs[0] != cid {
		f.t.Fatal("incorrect binding")
	}
	f.call("PUT", route, actor, "bind", in, 200, &b)
	f.call("PUT", route, actor, "stale", in, 409, nil)
	return route
}

func TestNotificationAlertPostgres(t *testing.T) {
	f := newFixture(t)
	c := f.create("告警", "alert")
	path, healthy := f.check()
	route := f.bind(path, c.ID, []string{"triggered", "recovered"}, "operator")
	f.drain(observe.KindPeriodicCheck, 1)
	f.call("POST", path+"/run", "operator", "", nil, 200, nil)
	if err := f.s.ObserveService().SyncIncidents(t.Context(), "main"); err != nil {
		t.Fatal(err)
	}
	f.count(`SELECT count(*) FROM observe_incidents WHERE state='open'`, 1)
	f.drain(notification.KindWebhook, 1)
	f.seen("triggered")
	healthy.Store(true)
	f.call("POST", path+"/run", "operator", "", nil, 200, nil)
	f.call("POST", path+"/run", "operator", "", nil, 200, nil)
	f.drain(notification.KindWebhook, 1)
	f.seen("triggered,recovered")
	healthy.Store(false)
	f.call("POST", path+"/run", "operator", "", nil, 200, nil)
	f.drain(notification.KindWebhook, 1)
	f.exec(`UPDATE observe_checks SET status='disabled' WHERE environment_id='main'`)
	if err := f.s.ObserveService().SyncIncidents(t.Context(), "main"); err != nil {
		t.Fatal(err)
	}
	f.drain(notification.KindWebhook, 0)
	f.seen("triggered,recovered,triggered")
	f.count(`SELECT count(*) FROM observe_incidents WHERE state='resolved'`, 2)
	f.count(`SELECT count(*) FROM notification_deliveries WHERE purpose='alert' AND status='succeeded'`, 3)
	var b notification.NotificationBinding
	f.call("PUT", route, "operator", "clear", object{"revision": 1, "channelIds": []string{}, "events": []string{}}, 200, &b)
	if b.Revision != 2 || len(b.ChannelIDs) != 0 {
		t.Fatal("unbind version lost")
	}
	f.call("GET", route, "operator", "", nil, 200, &b)
	if b.Revision != 2 || len(b.Events) != 0 {
		t.Fatal("empty binding not versioned")
	}
	f.count(`SELECT count(*) FROM audit_env_events WHERE action='notification.binding.update'`, 2)
	t.Log("real periodic and manual checks, repeated failures, recovery, new episode, disable sweep. HTTPS receipts triggered, recovered, triggered")
}

func (f *fixture) schedule() string {
	f.t.Helper()
	var template struct{ ID string }
	f.call("POST", main+"/workflows/templates", admin, "", object{"spec": object{"name": "检查编排", "steps": []object{{"kind": "checkpoint", "key": "review", "after": []string{}}}}}, 201, &template)
	var schedule flow.ScheduleRecord
	f.call("POST", main+"/schedules", admin, "schedule", object{"name": "夜间检查", "templateId": template.ID, "revision": 1, "kind": "daily", "timezone": "UTC", "localStart": time.Now().UTC().Add(2 * time.Hour).Format(flow.ScheduleLocalLayout), "missedPolicy": "latest", "bindings": object{}}, 201, &schedule)
	return main + "/schedules/" + schedule.ID
}

func (f *fixture) start(path string) flow.ScheduleOccurrence {
	f.t.Helper()
	var run flow.ScheduleOccurrence
	f.call("POST", path+"/runs", admin, store.UID(), nil, 201, &run)
	if run.State != "started" || run.WorkflowRunID == "" {
		f.t.Fatal("not started")
	}
	f.drain(flow.KindFlowReconcile, 1)
	return run
}

func (f *fixture) finish(run flow.ScheduleOccurrence, action string) {
	f.t.Helper()
	f.call("POST", main+"/workflows/runs/"+run.WorkflowRunID+"/actions/"+action, admin, "", object{"key": "review", "reason": "fixture-execution-input"}, 200, nil)
	f.drain(flow.KindFlowReconcile, 1)
}

func TestNotificationLongTaskPostgres(t *testing.T) {
	f := newFixture(t)
	path := f.schedule()
	prior := f.start(path)
	c := f.create("任务", "task")
	route := f.bind(path, c.ID, []string{"succeeded", "failed"}, admin)
	f.call("PUT", route, "operator", "other-owner", object{"revision": 1, "channelIds": []string{}, "events": []string{}}, 403, nil)
	f.finish(prior, "approve")
	f.drain(notification.KindWebhook, 0)
	ok := f.start(path)
	f.finish(ok, "approve")
	f.call("POST", path+"/runs/"+ok.ID+"/replay", admin, "", nil, 200, nil)
	f.drain(notification.KindWebhook, 1)
	f.seen("succeeded")
	failed := f.start(path)
	f.finish(failed, "reject")
	f.drain(notification.KindWebhook, 1)
	f.seen("succeeded,failed")
	cancelled := f.start(path)
	f.finish(cancelled, "cancel")
	f.drain(notification.KindWebhook, 0)
	f.seen("succeeded,failed")
	f.count(`SELECT count(*) FROM flow_runs WHERE state='cancelled'`, 1)
	f.count(`SELECT count(*) FROM notification_deliveries WHERE purpose='task' AND status='succeeded'`, 2)
	if _, err := f.s.DB.Exec(`UPDATE flow_schedules SET execution_spec='{}'`); err == nil {
		t.Fatal("frozen schedule changed")
	}
	t.Log("checkpoint workflow through scheduler, before-bind run and cancellation omitted, occurrence replay deduplicated. HTTPS receipts succeeded, failed")
}
