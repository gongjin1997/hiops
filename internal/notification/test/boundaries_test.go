package notification_test

import (
	"strings"
	"testing"

	"hiops/internal/flow"
	"hiops/internal/notification"
	"hiops/internal/observe"
	"hiops/internal/store"
)

func TestNotificationSmallPoolPostgres(t *testing.T) {
	f := newFixture(t)
	f.s.DB.SetMaxOpenConns(1)
	c := f.create("有限连接", "task")
	id := f.submit(c, "test")
	if id != f.submit(c, "test") {
		t.Fatal("single connection replay failed")
	}
	f.drain(notification.KindWebhook, 1)
	f.result(id, "succeeded")
}

func TestNotificationRuleLifecyclePostgres(t *testing.T) {
	f := newFixture(t)
	c := f.create("生命周期", "alert")
	path, _ := f.check()
	route := f.bind(path, c.ID, []string{"triggered", "recovered"}, "operator")
	f.call("POST", path+"/run", "operator", "", nil, 200, nil)
	f.count(`SELECT count(*) FROM notification_deliveries WHERE status='pending'`, 1)
	id := strings.TrimPrefix(path, main+"/checks/")
	rule, err := f.s.ObserveService().GetCheck(t.Context(), "main", id)
	if err != nil {
		t.Fatal(err)
	}
	rule.AlertAfterFailures = 2
	f.call("PUT", path, "operator", "", rule, 200, nil)
	if err = f.s.ObserveService().SyncIncidents(t.Context(), "main"); err != nil {
		t.Fatal(err)
	}
	f.count(`SELECT count(*) FROM notification_deliveries WHERE event='recovered'`, 0)
	f.call("DELETE", path, "operator", "", nil, 200, nil)
	f.count(`SELECT count(*) FROM notification_bindings`, 0)
	f.call("POST", main+"/checks", "operator", "", rule, 201, nil)
	f.call("PUT", route, "operator", "new-binding", object{"revision": 0, "channelIds": []string{c.ID}, "events": []string{"triggered"}}, 200, nil)
	f.drain(notification.KindWebhook, 1)
	f.seen("")
	f.count(`SELECT count(*) FROM notification_deliveries WHERE status='cancelled'`, 1)
	t.Log("same source ID, same channel and same binding revision after deletion. Old delivery cancelled with zero receipts")
}

func TestNotificationScheduledFlowPostgres(t *testing.T) {
	f := newFixture(t)
	c := f.create("定时", "task")
	path := f.schedule()
	f.bind(path, c.ID, []string{"succeeded", "failed"}, admin)
	f.exec(`UPDATE flow_schedules SET next_run_at=clock_timestamp()-interval '1 second' WHERE project_id='main'`)
	f.drain(flow.KindFlowSchedule, 1)
	f.drain(flow.KindFlowSchedule, 0)
	f.drain(flow.KindFlowReconcile, 1)
	var run flow.ScheduleOccurrence
	if err := f.s.DB.QueryRow(`SELECT id,workflow_run_id FROM flow_schedule_occurrences WHERE project_id='main' AND trigger_kind='scheduled' AND state='started'`).Scan(&run.ID, &run.WorkflowRunID); err != nil {
		t.Fatal(err)
	}
	f.finish(run, "approve")
	f.drain(notification.KindWebhook, 1)
	f.seen("succeeded")
	f.count(`SELECT count(*) FROM notification_deliveries WHERE purpose='task' AND event='succeeded'`, 1)
	// A newly-bound channel may never inherit a prior launch.
	next := f.start(path)
	other := f.create("新渠道", "task")
	f.call("PUT", path+"/notification-binding", admin, "replace", object{"revision": 1, "channelIds": []string{other.ID}, "events": []string{"failed"}}, 200, nil)
	f.finish(next, "reject")
	f.drain(notification.KindWebhook, 0)
	f.seen("succeeded")
	f.count(`SELECT count(*) FROM flow_runs WHERE state='failed'`, 1)
	t.Log("scheduled occurrence advanced by flow.schedule and flow.reconcile, later binding could not inherit an in-flight run")
}

func TestNotificationBindingFiltersPostgres(t *testing.T) {
	f := newFixture(t)
	path, _ := f.check()
	f.drain(observe.KindPeriodicCheck, 1)
	f.drain(notification.KindWebhook, 0)
	f.status("unconfigured")
	f.count(`SELECT count(*) FROM observe_incidents WHERE state='open'`, 1)
	wrong := f.create("仅任务", "task")
	var disabled notification.Channel
	f.call("POST", channels, admin, "off", object{"kind": "webhook", "name": "关闭", "purposes": []string{"alert"}}, 201, &disabled)
	f.call("POST", channels+"/"+disabled.ID+"/test", admin, "bad", object{"revision": disabled.Revision}, 422, nil)
	route := path + "/notification-binding"
	for _, id := range []string{wrong.ID, disabled.ID, store.UID()} {
		f.call("PUT", route, "operator", store.UID(), object{"revision": 0, "events": []string{"triggered"}, "channelIds": []string{id}}, 422, nil)
	}
	f.call("PUT", route, "operator", "bad-event", object{"revision": 0, "events": []string{"failed"}, "channelIds": []string{wrong.ID}}, 422, nil)
	f.call("PUT", route, "operator", "missing", object{"events": []string{}, "channelIds": []string{}}, 422, nil)
	f.call("PUT", route, "operator", "", object{"revision": 0, "events": []string{}, "channelIds": []string{}}, 400, nil)
	f.count(`SELECT count(*) FROM notification_bindings`, 0)
	a := f.create("第二项", "alert")
	f.bind(path, a.ID, []string{"triggered"}, "operator")
	f.drain(notification.KindWebhook, 0)
	f.call("POST", path+"/run", "operator", "", nil, 200, nil)
	f.drain(notification.KindWebhook, 0)
	f.seen("")
	var list notification.ChannelList
	f.call("GET", channels+"?page=1&pageSize=1&filter[enabled]=true&sort=name", admin, "", nil, 200, &list)
	if list.Total != 2 || len(list.Items) != 1 {
		t.Fatal("pagination")
	}
	f.call("GET", channels+"?q=channel-not-found", admin, "", nil, 200, &list)
	if list.Total != 0 || list.Items == nil || len(list.Items) != 0 {
		t.Fatal("empty search")
	}
	// Invalid targets, non-HTTPS and unconfigured channels cannot be used.
	for _, raw := range []string{"http://127.0.0.1", "https://169.254.169.254", "https://127.0.0.1:65536", "https://u:p@127.0.0.1"} {
		f.call("POST", channels, admin, store.UID(), object{"kind": "webhook", "name": "无效地址", "url": raw}, 422, nil)
	}
}

func TestNotificationOldStatusAndIsolationPostgres(t *testing.T) {
	f := newFixture(t)
	f.exec(`INSERT INTO approval_notification_channels(id,project_id,kind,name,enabled,secret_enc) VALUES('history','main','webhook','历史',true,decode('aa','hex'));
 INSERT INTO approval_webhook_deliveries(id,project_id,channel_id,approval_type,approval_id,event,target_url,status) VALUES('history','main','history','change','a','created','redacted','pending')`)
	f.status("unconfigured")
	for _, k := range f.s.SchedulerRunner().Kinds() {
		if strings.HasPrefix(k.Name, "approval.") {
			t.Fatal("retired scheduler still registered")
		}
	}
	f.drain(notification.KindWebhook, 0)
	f.seen("")
	f.count(`SELECT count(*) FROM approval_webhook_deliveries WHERE status='pending' AND attempts=0`, 1)
	for _, env := range []string{"main", "other"} {
		var view struct {
			Configured bool
			Status     string
		}
		f.call("GET", api+"/environments/"+env+"/integrations/k8s_cluster", admin, "", nil, 200, &view)
		if view.Configured || view.Status != "unconfigured" {
			t.Fatal("unexpected cluster fallback")
		}
	}
	f.call("GET", system+"/integrations/k8s_cluster", admin, "", nil, 404, nil)
}
