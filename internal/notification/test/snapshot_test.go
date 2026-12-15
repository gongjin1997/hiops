package notification_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/notification"
	"hiops/internal/notification/message"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestSnapshotUpgradeReplayPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	all := app.SchemaMigrations()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var i int
	for i < len(all) && all[i].Version < 180 {
		i++
	}
	if i == len(all) || all[i].Version != 180 || all[i-1].Version != 179 || all[i].PerEnvironment {
		t.Fatal("missing upgrade path")
	}
	if err = store.ApplyMigrations(t.Context(), tx, all[:i]); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(`INSERT INTO notification_channels(id,name,name_key,kind,enabled,purposes)
 VALUES ('old','旧渠道','old','webhook',false,'{}');
 INSERT INTO notification_deliveries(id,purpose,source_id,event,event_version,channel_id,channel_revision)
 VALUES ('d','test','old','test','d','old',1)`)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.ApplyMigrations(t.Context(), tx, all[:i+1]); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(notification.SnapshotSchema); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = tx.QueryRow(`SELECT count(*) FROM notification_deliveries WHERE id='d' AND snapshot IS NULL AND status='pending' AND NOT enqueued AND attempts=0`).Scan(&n); err != nil || n != 1 {
		t.Fatal("prior queue changed")
	}
	if err = store.ApplyMigrations(t.Context(), tx, all); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO notification_deliveries(id,purpose,source_id,event,event_version,channel_id,channel_revision)
 VALUES('new','test','old','test','new','old',1)`); err != nil {
		t.Fatal(err)
	}
	if err = tx.QueryRow(`SELECT count(*) FROM notification_deliveries WHERE id='new' AND snapshot->>'channel'='旧渠道'`).Scan(&n); err != nil || n != 1 {
		t.Fatal("capture missing")
	}
	if _, err = tx.Exec(`UPDATE notification_deliveries SET snapshot='{}' WHERE id='new'`); err == nil {
		t.Fatal("mutable snapshot")
	}
}

func TestSnapshotReplayAfterEditsPostgres(t *testing.T) {
	f := newFixture(t)
	c := f.create("消息", "alert", "task")
	f.exec(`INSERT INTO system_settings(key,category,value) VALUES
 ('site.name','site','"合成站点"'),('site.timezone','site','"Asia/Tokyo"'),('server.external_url','runtime','"https://ops.example.com/prefix/"')
 ON CONFLICT(key) DO UPDATE SET value=excluded.value`)
	path, healthy := f.check()
	f.bind(path, c.ID, []string{"triggered", "recovered"}, "operator")
	f.call("POST", path+"/run", "operator", "", nil, 200, nil)
	f.exec(`UPDATE observe_checks SET name='变更后' WHERE project_id='main';
 UPDATE system_settings SET value='"新站点"' WHERE key='site.name';
 UPDATE system_settings SET value='""' WHERE key='server.external_url'`)
	f.response.Store(503)
	f.drain(notification.KindWebhook, 1)
	f.exec(`UPDATE env_environments SET name='更新的环境' WHERE id='main';
 UPDATE scheduler_tasks SET run_after=clock_timestamp() WHERE kind='notification.webhook' AND state='queued'`)
	f.response.Store(204)
	f.drain(notification.KindWebhook, 1)
	healthy.Store(true)
	f.call("POST", path+"/run", "operator", "", nil, 200, nil)
	f.drain(notification.KindWebhook, 1)
	flow := f.schedule()
	f.bind(flow, c.ID, []string{"failed"}, admin)
	run := f.start(flow)
	f.finish(run, "reject")
	f.drain(notification.KindWebhook, 1)
	f.seen("triggered,triggered,recovered,failed")
	f.mu.Lock()
	defer f.mu.Unlock()
	if !bytes.Equal(f.bodies[0], f.bodies[1]) {
		t.Fatal("retry changed bytes")
	}
	var m, r, j message.Envelope
	if json.Unmarshal(f.bodies[0], &m) != nil || json.Unmarshal(f.bodies[2], &r) != nil || json.Unmarshal(f.bodies[3], &j) != nil {
		t.Fatal("decode")
	}
	if m.Check == nil || m.Check.Name != "周期服务检查" || m.Check.LastRun.Total != 1 || m.Check.LastRun.Passed != 0 || m.Check.ConsecutiveFailures != 1 || m.Site != "合成站点" || m.EnvironmentName != "默认环境" || m.TimeZone != "Asia/Tokyo" || !strings.HasPrefix(m.Link, "https://ops.example.com/prefix/console/env/main/monitor/checks?check=") {
		t.Fatal("event snapshot drift")
	}
	if r.Check == nil || r.Check.Name != "变更后" || r.Check.RecoveredAt == nil || !r.Check.StartedAt.Equal(m.Check.StartedAt) || r.Site != "新站点" || r.EnvironmentName != "更新的环境" || r.Link != "" {
		t.Fatal("incorrect recovery snapshot")
	}
	if j.Task == nil || j.Task.Trigger != "manual" || j.Task.RunID != run.WorkflowRunID || j.Task.ScheduledAt != nil || j.Task.Workflow.Name != "检查编排" || j.Task.Steps.Failed != 1 || strings.Join(j.Task.FailedSteps, ",") != "review" {
		t.Fatal("task projection")
	}
	for _, b := range f.bodies {
		for _, bad := range []string{"127.0.0.1", "/health", "initial-admin", "operator", "fixture-execution-input", "startedBy", "reason", "config", "bindings", "executionSpec", "targetHost"} {
			if bytes.Contains(b, []byte(bad)) {
				t.Fatal("field outside message contract")
			}
		}
	}
}

func TestSnapshotAfterSourceDeletionPostgres(t *testing.T) {
	f := newFixture(t)
	c := f.create("告警", "alert")
	path, _ := f.check()
	f.bind(path, c.ID, []string{"triggered"}, "operator")
	f.call("POST", path+"/run", "operator", "", nil, 200, nil)
	var before, after []byte
	read := func(dst *[]byte) {
		t.Helper()
		if err := f.s.DB.QueryRow(`SELECT snapshot FROM notification_deliveries WHERE event='triggered'`).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	read(&before)
	f.call("DELETE", path, "operator", "", nil, 200, nil)
	f.drain(notification.KindWebhook, 1)
	read(&after)
	if !bytes.Equal(before, after) || !bytes.Contains(after, []byte("周期服务检查")) {
		t.Fatal("deletion rewrote snapshot")
	}
	f.count(`SELECT count(*) FROM notification_deliveries WHERE status='cancelled'`, 1)
	f.seen("")
}
