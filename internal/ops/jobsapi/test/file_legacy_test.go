package jobsapi_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"hiops/internal/keyring"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/testkit/sampleproduct"
)

// Recreate the v177 job shape on isolated authenticated leases. Control
// migration timestamps stay untouched. A missing pin alone is not evidence
// of a legacy job, even under the correct lease and namespace.
func TestFileStorePre178ReceiptsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	backend := h.UseCollectionStore()
	p, q := newPeer(t, h, "old-pending"), newPeer(t, h, "missing-pin")
	// Jobs admitted since 2026-12-15 carry no execution account. The owner
	// keeps the same slots, with the node account in the user slot.
	account := ""
	run := peerRun(t, h, p.host)
	bad := peerRun(t, h, q.host)
	w, wrong := p.claim(t), q.claim(t)
	if w == nil || wrong == nil || bad.ID == run.ID {
		t.Fatal("missing authenticated leases")
	}
	db := h.EnvDB()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`DELETE FROM ops_collection_objects WHERE env_id=$1 AND target_id IN ($2,$3)`, h.EnvID, w.ID, wrong.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`UPDATE ops_basic_jobs SET parameters=parameters-'archivePin'
 WHERE fingerprint IN ($1,$2)`, collectionPrefix+w.ID, collectionPrefix+wrong.ID); err != nil {
		t.Fatal(err)
	}
	var job string
	err = tx.QueryRow(`UPDATE ops_basic_jobs SET deadline=(SELECT applied_at+interval '140 seconds' FROM store_schema_versions WHERE version=178)
 WHERE fingerprint=$1 RETURNING job`, collectionPrefix+w.ID).Scan(&job)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`UPDATE ops_jobs SET created_date=(SELECT applied_at-interval '10 seconds' FROM store_schema_versions WHERE version=178) WHERE job_oid=$1`, job); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	mustBind(t, h, "", 0, 1)
	data := []byte("private-marker-v177")
	if got := q.file(t, wrong, data, false); got != 422 {
		t.Fatalf("missing pin on new task allowed upload: %d", got)
	}
	if got := p.file(t, w, data, false); got != 200 {
		t.Fatalf("v177 in-flight upload status %d", got)
	}
	var sealed []byte
	if err = db.QueryRow("SELECT payload FROM ops_basic_jobs WHERE job=$1", job).Scan(&sealed); err != nil || len(sealed) == 0 || bytes.Contains(sealed, data) {
		t.Fatal("missing old sealed payload")
	}
	// Independent v177 authenticated owner construction. Do not use the new
	// storage/owner helpers to determine whether the old ciphertext is valid.
	owner, _ := json.Marshal([]string{h.EnvID, p.app, run.ID, run.Steps[0].ID, w.ID, job, p.client.Opts.NodeID, run.Actor, account, p.username, collectPath, p.host})
	key := h.Server.OpsService().CredentialKey
	plain, err := keyring.OpenBytes(key, collectionPrefix+string(owner), sealed)
	if err != nil || !bytes.Equal(plain, data) {
		t.Fatal("legacy owner changed")
	}
	historical, err := keyring.SealBytes(key, collectionPrefix+string(owner), data)
	if err != nil {
		t.Fatal("legacy fixture failed")
	}
	if _, err = db.Exec("UPDATE ops_basic_jobs SET payload=$1 WHERE job=$2", historical, job); err != nil {
		t.Fatal(err)
	}
	link := receiptLink(t, h, run)
	if !bytes.Equal(collectRequest(t, h, "GET", link, nil, nil, 200, nil), data) {
		t.Fatal("unbound history bytes")
	}
	mustBind(t, h, backend.ID, 1, 2)
	if !bytes.Equal(collectRequest(t, h, "GET", link, nil, nil, 200, nil), data) {
		t.Fatal("bound history bytes")
	}
	var unchanged bool
	if err = db.QueryRow(`SELECT payload=$1 AND NOT EXISTS(SELECT 1 FROM ops_basic_jobs WHERE fingerprint=$2 AND payload IS NOT NULL)
 FROM ops_basic_jobs WHERE job=$3`, historical, collectionPrefix+wrong.ID, job).Scan(&unchanged); err != nil || !unchanged || backend.Calls("GET")+backend.Calls("PUT") != 0 {
		t.Fatal("legacy data rewritten or implicitly redirected")
	}
	t.Log("v177-shaped active lease completed, independent legacy ciphertext read unchanged before/after selection, missing v178 pin did not enable SQL write")
}

// Salt history only follows a qualified parent, even when another kind of job
// or another application has a target or a log with an identical identifier.
func TestSaltJobHistoryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO ops_jobs(job_oid,appid,status,timeout,apply_type,content) VALUES ('original',$1,'fail',10,0,'private-marker')`, h.EnvID)
	exec(`INSERT INTO ops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline) VALUES ('original','runscript','{"arg":"private-marker"}','user','fixture',now());
 INSERT INTO ops_tasks(id,job_oid,status,task_type,task_params) VALUES ('task-a','original','running','script','private-marker');
 INSERT INTO ops_basic_targets(id,job,task,transport,node_name,address,environment,ordinal,status)
 VALUES ('target-a','original','task-a','salt','private-marker','192.0.2.14','staging',1,'fail');
 INSERT INTO ops_task_logs(task_oid,type,status,source,salt_job_oid,executed_result,created_date) VALUES
 ('task-a','runscript','running','private-marker','20261221120000000001','private-marker',now()),
 ('task-a','restore','fail','private-marker','20261221120000000001','private-marker',now()),
 ('task-a','private-marker','private-marker','private-marker','unrelated-id','private-marker',now())`)
	path := "/api/v1/environments/" + h.EnvID + "/ops/salt-jobs/original/history"
	h.API("GET", path, nil, 404, nil)
	exec(`INSERT INTO node_basic_salt_ops(target,app_id,kind,asset_id,grant_id,master_id,master_revision,minion_id,phase,salt_jid)
 VALUES ('target-a','other','runscript','fixture','00000000-0000-4000-9000-000000000001',1,1,'private-marker','finished','20261221120000000001')`)
	h.API("GET", path, nil, 404, nil)
	exec("UPDATE node_basic_salt_ops SET app_id=$1", h.EnvID)
	h.API("GET", "/api/v1/environments/main/ops/salt-jobs/original/history", nil, 404, nil)
	check := func(kind string) {
		t.Helper()
		var raw json.RawMessage
		h.API("GET", path, nil, 200, &raw)
		for _, marker := range []string{"private-marker", "192.0.2.14", "unrelated-id", "managedBackup"} {
			if bytes.Contains(raw, []byte(marker)) {
				t.Fatal("unexpected history field", marker)
			}
		}
		var got jobsapi.SaltJobHistory
		if err := json.Unmarshal(raw, &got); err != nil || got.Kind != kind || got.Status != "fail" || got.EnvID != h.EnvID || got.JobID != "original" || len(got.Tasks) != 1 {
			t.Fatal(got, err)
		}
		task := got.Tasks[0]
		if task.ID != "task-a" || task.Status != "fail" || len(task.Logs) != 3 {
			t.Fatal(task)
		}
		a, b, c := task.Logs[0], task.Logs[1], task.Logs[2]
		if a.ID >= b.ID || b.ID >= c.ID || a.Status != "fail" || b.Type != "restore" || b.Status != "fail" || b.TaskID != task.ID || b.CreatedAt == "" || b.SaltJobID != "20261221120000000001" || c.SaltJobID != "" || c.Type != "record" || c.Status != "unknown" {
			t.Fatal(task.Logs)
		}
	}
	check("runscript")
	exec(`UPDATE ops_basic_jobs SET kind='pushfile';UPDATE node_basic_salt_ops SET kind='pushfile'`)
	exec("UPDATE iam_users SET is_admin=false WHERE id='initial-admin'")
	exec(`INSERT INTO iam_memberships(project_id,user_id,role,level) VALUES($1,'initial-admin','viewer','read')
 ON CONFLICT(project_id,user_id) DO UPDATE SET role='viewer',level='read'`, h.EnvID)
	check("pushfile")
	exec("DELETE FROM iam_memberships WHERE user_id='initial-admin' AND project_id=$1", h.EnvID)
	h.API("GET", path, nil, 404, nil)
	var n int
	if err := db.QueryRow("SELECT count(*) FROM ops_task_logs WHERE task_oid='task-a' AND executed_result='private-marker'").Scan(&n); err != nil || n != 3 {
		t.Fatal("history mutated", n, err)
	}
}
