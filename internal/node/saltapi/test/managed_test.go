package saltapi_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/node/saltjob"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func TestManagedFilesV196UpgradePostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PG16")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// Reconstruct the full pre-upgrade business schema rather than a subset
	// of columns. A transaction-private schema never changes the test DB's
	// default search path or the registration of any other environment.
	namespace := "salt_v195_" + store.UID()
	if _, err = tx.Exec(`CREATE SCHEMA ` + namespace + `; SET LOCAL search_path TO ` + namespace + `,pg_catalog`); err != nil {
		t.Fatal(err)
	}
	var migration store.Migration
	for _, m := range app.SchemaMigrations() {
		if m.Version == 196 {
			migration = m
			break
		}
		if m.PerEnvironment {
			if _, err = tx.Exec(m.DDL); err != nil {
				t.Fatalf("v%d: %v", m.Version, err)
			}
		}
	}
	if migration.DDL != saltjob.ManagedFileJobSchema || !migration.PerEnvironment {
		t.Fatal("environment migration 196 missing")
	}
	if _, err = tx.Exec(`INSERT INTO node_salt_file_jobs(id,app_id,actor,source,destination,request_key,fingerprint,make_dirs)
 VALUES('old','app','owner','salt://file/old','/opt/hiops/files/old','old-key','old-hash',true);
 INSERT INTO node_salt_file_targets(job,ordinal,asset_id,host_name,host_ip,master_id,grant_id,master_revision,minion_id,sha256,rule_version,state,upstream_jid)
 VALUES('old',0,'asset','qa','192.0.2.1',1,gen_random_uuid(),1,'qa',repeat('b',64),gen_random_uuid(),'accepted','1234')`); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(migration.DDL); err != nil {
		t.Fatal(err)
	}
	var preserved bool
	if err = tx.QueryRow(`SELECT managed_backup IS NULL AND backup_path IS NULL AND make_dirs AND actor='owner'
 AND t.state='accepted' AND upstream_jid='1234' FROM node_salt_file_jobs j JOIN node_salt_file_targets t ON t.job=j.id`).Scan(&preserved); err != nil || !preserved {
		t.Fatal("legacy job changed", err)
	}
}

func TestManagedFilesAdmissionAndResultsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	db := h.EnvDB()
	base := "/api/v1/environments/" + h.EnvID + "/salt/"
	var master struct{ ID int64 }
	h.API("POST", base+"masters", obj{"endpoint": "https://127.0.0.1:18443", "address": "127.0.0.1", "username": "saltqa", "password": p609RandomHexKey(t)}, 201, &master)
	var targets []obj
	const src = "salt://file/p609/app.txt"
	const dst = "/opt/hiops/files/p609/app.txt"
	for j := 1; j <= 2; j++ {
		name, ip := fmt.Sprintf("qa-managed-%d", j), fmt.Sprintf("192.0.2.%d", j)
		id := createSaltAsset(t, h, name, ip)
		h.API("PUT", base+"bindings", obj{"assetId": id, "hostName": name, "hostIp": ip, "masterId": master.ID, "minionId": name}, 200, nil)
		var rule obj
		h.API("PUT", base+"managed-files", obj{"assetId": id, "source": src, "destination": dst, "sha256": strings.Repeat("a", 64)}, 200, &rule)
		delete(rule, "sha256")
		delete(rule, "source")
		delete(rule, "destination")
		targets = append(targets, rule)
	}
	send := func(key string, body any, want int) saltjob.ManagedFileJob {
		t.Helper()
		resp := h.DoRaw("POST", base+"managed-files/dispatch", body, map[string]string{httpx.IdempotencyKeyHeader: key})
		defer resp.Body.Close()
		var j saltjob.ManagedFileJob
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want || json.Unmarshal(b, &j) != nil || strings.Contains(string(b), "upstream") || strings.Contains(string(b), "secret") {
			var e httpx.ErrorEnvelope
			_ = json.Unmarshal(b, &e)
			t.Errorf("dispatch %s status %d want %d code %s", key, resp.StatusCode, want, e.Error.Code)
		}
		return j
	}
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	input := obj{"backup": true, "targets": targets}
	send("", input, 422)
	send("absent", obj{"targets": targets}, 422)
	send("duplicates", obj{"backup": false, "targets": []obj{targets[0], targets[0]}}, 422)
	send("injected", obj{"backup": true, "targets": targets, "destination": "/tmp/untrusted"}, 400)
	old := targets[1]["ruleVersion"]
	targets[1]["ruleVersion"] = ruleID
	send("stale", input, 409)
	targets[1]["ruleVersion"] = old
	run(`UPDATE node_salt_file_rules SET sha256=repeat('b',64) WHERE asset_id=$1`, targets[1]["assetId"])
	send("mismatch", input, 422)
	run(`UPDATE node_salt_file_rules SET sha256=repeat('a',64) WHERE asset_id=$1`, targets[1]["assetId"])
	run(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen,host_asset_id)
 VALUES('native-conflict',$1,'different','staging','192.0.2.234','managed-test',now(),$2)`, h.EnvID, targets[1]["assetId"])
	send("conflict", input, 403)
	run(`DELETE FROM node_agents WHERE id='native-conflict' AND project_id=$1`, h.EnvID)
	run(`UPDATE env_environments SET environment_class='production' WHERE id=$1`, h.EnvID)
	send("prod", input, 422)
	run(`UPDATE env_environments SET environment_class='staging' WHERE id=$1`, h.EnvID)
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM node_salt_file_jobs`).Scan(&count); err != nil || count != 0 {
		t.Fatal("partial admission", err)
	}
	var wg sync.WaitGroup
	jobs := make([]saltjob.ManagedFileJob, 2)
	for j := range jobs {
		wg.Go(func() { jobs[j] = send("concurrent", input, 202) })
	}
	wg.Wait()
	job := jobs[0]
	if len(job.JobID) != 32 || job.JobID != jobs[1].JobID || job.Status != "pending" || len(job.Items) != 2 || job.Items[0].BackupStatus != "pending" || job.Items[0].BackupPath == "" {
		t.Fatal("missing or duplicate admission")
	}
	if replay := send("concurrent", obj{"backup": true, "targets": []obj{targets[1], targets[0]}}, 202); replay.JobID != job.JobID {
		t.Fatal("reordered replay")
	}
	send("concurrent", obj{"backup": false, "targets": targets}, 409)
	send("overlap", input, 409)
	if err := db.QueryRow(`SELECT count(*) FROM node_salt_file_jobs`).Scan(&count); err != nil || count != 1 {
		t.Fatal("double admission", err)
	}
	const prefix = "managed-files/jobs/"
	url := base + prefix + job.JobID
	var result saltjob.ManagedFileJob
	h.API("GET", url, nil, 200, &result)
	if result.JobID != job.JobID || result.EnvID != h.EnvID || result.Items[0].AssetID != targets[0]["assetId"] {
		t.Fatal("result scope")
	}
	h.API("GET", "/api/v1/environments/main/salt/"+prefix+job.JobID, nil, 404, nil)
	h.API("GET", base+prefix+strings.Repeat("0", 32), nil, 404, nil)
	run(`UPDATE node_salt_file_targets SET state='failed',reason='未分发' WHERE job=$1 AND ordinal=0`, job.JobID)
	h.API("GET", url, nil, 200, &result)
	if result.Status != "pending" || result.Items[0].Reason != "未分发" || result.Items[0].BackupStatus != "failed" {
		t.Fatal("partial")
	}
	run(`UPDATE node_salt_file_targets SET state='unknown' WHERE job=$1 AND ordinal=1`, job.JobID)
	h.API("GET", url, nil, 200, &result)
	if result.Status != "unknown" {
		t.Fatal("ambiguous receipt")
	}
	job2 := send("next", obj{"backup": false, "targets": targets}, 202)
	if job2.JobID == job.JobID || job2.Backup || len(job2.Items) != 2 || job2.Items[0].BackupStatus != "skipped" {
		t.Fatal("explicit no backup")
	}
	run(`UPDATE node_salt_file_rules SET rule_version=gen_random_uuid()`)
	send("next", obj{"backup": false, "targets": targets}, 409)
	for range 2 {
		done, err := h.EnvServer().NodeService().ProcessSaltFiles(t.Context())
		if err != nil || !done {
			t.Fatal("worker", err)
		}
	}
	h.API("GET", base+prefix+job2.JobID, nil, http.StatusOK, &result)
	if result.Status != "failed" || result.Items[0].Reason == "" {
		t.Fatal("worker stale registration")
	}
	run(`UPDATE node_salt_minion_bindings SET grant_id=gen_random_uuid() WHERE asset_id=$1`, targets[1]["assetId"])
	h.API("GET", url, nil, 403, nil)
}
