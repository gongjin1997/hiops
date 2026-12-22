//go:build saltintegration

package saltapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
	"hiops/internal/testkit/sampleproduct"
)

// Reuse the pinned, loopback-only fixture. The browser harness substitutes
// only the submitter; the server, queue, Salt and disk assertions are identical.
func p609ConsoleDelivery(t *testing.T, cfg p609SaltConfig) obj {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	base := "/api/v1/environments/" + h.EnvID + "/salt/"
	var master struct{ ID int64 }
	h.API("POST", base+"masters", obj{"endpoint": cfg.BaseURL, "address": "127.0.0.1", "username": cfg.Username, "password": cfg.Password}, 201, &master)
	masterURL := fmt.Sprintf("%smasters/%d", base, master.ID)
	var edited struct {
		Revision    int64
		HasPassword bool
	}
	h.API("PUT", masterURL, obj{"revision": 1, "endpoint": cfg.BaseURL, "address": "127.0.0.1", "username": cfg.Username}, 200, &edited)
	if edited.Revision != 2 || !edited.HasPassword {
		t.Fatal("master edit")
	}
	var scan struct {
		Status   string
		Revision int64
	}
	h.API("POST", masterURL+"/scan", obj{"revision": edited.Revision}, 200, &scan)
	if scan.Status != "ok" || scan.Revision != edited.Revision {
		t.Fatal("master probe")
	}
	const name, ip = "p609-console", "192.0.2.115"
	asset := createSaltAsset(t, h, name, ip)
	h.API("PUT", base+"bindings", obj{"assetId": asset, "hostName": name, "hostIp": ip, "masterId": master.ID, "minionId": cfg.MinionOk}, 200, nil)
	var sel saltjob.ManagedFileSelection
	h.API("PUT", base+"managed-files", obj{"assetId": asset, "source": cfg.FileSource, "destination": cfg.FileDest, "sha256": cfg.FileDigest}, 200, &sel)
	if sel.AssetID != asset || sel.MasterRevision != edited.Revision || sel.RuleVersion == "" {
		t.Fatal("rule scope")
	}
	const drift = "p609-drift-before-console\n"
	p609DockerExec(t, cfg.Container, "sh", "-c", `printf '%s' "$1" > "$2"`, "sh", drift, cfg.FileDest)
	orig, before, _ := p609ReadContainerFile(t, cfg.Container, cfg.FileDest)
	if string(orig) != drift || before == cfg.FileDigest {
		t.Fatal("initial drift")
	}
	var cand p609InspectReply
	h.API("POST", base+"inspect", obj{"mode": "candidates", "channel": "salt", "masterId": master.ID}, 200, &cand)
	if len(cand.Items) != 1 || cand.Items[0].AssetID != asset || cand.Items[0].Binding == "" {
		t.Fatal("missing inspection candidate")
	}
	check := func(want string) {
		t.Helper()
		var report p609InspectReply
		h.API("POST", base+"inspect", obj{"mode": "check", "targets": []obj{{"assetId": asset, "binding": cand.Items[0].Binding}}, "file": obj{"ruleVersion": sel.RuleVersion}}, 200, &report)
		if len(report.Items) != 1 || report.Items[0].AssetID != asset || report.Items[0].Status != "ok" || report.Items[0].FileStatus != want {
			t.Fatalf("inspection expected %s", want)
		}
	}
	check("mismatch")
	workerCtx, stop := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	worker := h.EnvServer().NodeService()
	go func() {
		for workerCtx.Err() == nil {
			_, err := worker.ProcessSaltFiles(workerCtx)
			if err != nil && workerCtx.Err() == nil {
				stopped <- err
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
		stopped <- nil
	}()
	defer func() {
		stop()
		if err := <-stopped; err != nil {
			t.Error("worker failed")
		}
	}()
	id := submitP609Managed(t, h, base, sel)
	var result saltjob.ManagedFileJob
	for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		h.API("GET", base+"managed-files/jobs/"+id, nil, 200, &result)
		if result.Status != "pending" {
			break
		}
	}
	if result.JobID != id || result.EnvID != h.EnvID || !result.Backup || len(result.Items) != 1 {
		t.Fatal("wrong console receipt")
	}
	item := result.Items[0]
	if result.Status != "succeeded" || item.State != "succeeded" || item.BackupStatus != "succeeded" ||
		item.AssetID != asset || item.MasterID != master.ID || item.MasterRevision != edited.Revision || item.MinionID != cfg.MinionOk ||
		item.RuleVersion != sel.RuleVersion || item.BindingVersion != sel.BindingVersion || item.BackupSHA256 != before || item.SHA256 != cfg.FileDigest ||
		!salt.ValidSaltFileBackup(cfg.FileDest, item.BackupPath) {
		t.Fatalf("job %s state %s backup %s reason %.96s", id, item.State, item.BackupStatus, item.Reason)
	}
	var jid, proof string
	var count int
	db := h.EnvDB()
	if err := db.QueryRow(`SELECT count(*) FROM node_salt_file_jobs WHERE managed_backup IS NOT NULL`).Scan(&count); err != nil || count != 1 {
		t.Fatal("expected exactly one admitted job")
	}
	if err := db.QueryRow(`SELECT t.upstream_jid,t.upstream_proof FROM node_salt_file_targets t JOIN node_salt_file_jobs j ON j.id=t.job
 JOIN node_salt_file_backups b ON b.app_id=j.app_id AND b.asset_id=t.asset_id AND b.version_path=t.backup_path AND b.rule_version=t.rule_version
 WHERE j.id=$1 AND t.asset_id=$2 AND t.rule_version::text=$3 AND t.master_id=$4 AND t.minion_id=$5 AND t.state='succeeded'
 AND t.backup_path=$6 AND b.source_sha256=$7 AND b.state='succeeded' AND j.managed_backup AND t.sha256=$8`,
		id, asset, sel.RuleVersion, master.ID, cfg.MinionOk, item.BackupPath, before, cfg.FileDigest).Scan(&jid, &proof); err != nil || !p609JIDPattern.MatchString(jid) || !p609ProofPattern.MatchString(proof) {
		t.Fatal("missing linked receipt")
	}
	archived, backupSum, _ := p609ReadContainerFile(t, cfg.Container, item.BackupPath)
	now, finalSum, _ := p609ReadContainerFile(t, cfg.Container, cfg.FileDest)
	if string(archived) != drift || backupSum != before || string(now) != p609ApprovedBody || finalSum != cfg.FileDigest {
		t.Fatal("unexpected Minion bytes")
	}
	check("match")
	if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action='node.salt.managed_file.submit' AND resource_id=$2`, h.EnvID, id).Scan(&count); err != nil || count != 1 {
		t.Fatal("submission audit")
	}
	t.Logf("P609 managed job=%s jid=%s matched rule, backup and final bytes", id, jid)
	return obj{"envId": h.EnvID, "assetId": asset, "masterId": master.ID, "minionId": cfg.MinionOk, "masterRevision": edited.Revision, "probe": scan.Status,
		"ruleVersion": sel.RuleVersion, "bindingVersion": sel.BindingVersion, "jobId": id, "upstreamJid": jid, "state": item.State,
		"source": cfg.FileSource, "destination": cfg.FileDest, "approvedSha256": cfg.FileDigest, "beforeSha256": before, "backupPath": item.BackupPath,
		"backupStatus": item.BackupStatus, "backupSha256": backupSum, "finalSha256": finalSum, "inspection": []string{"mismatch", "match"},
		"submitted": 1, "submissionAudits": count, "verifiedReceipt": true}
}

func submitP609Managed(t *testing.T, h *sampleproduct.ClusterHarness, base string, sel saltjob.ManagedFileSelection) string {
	t.Helper()
	var id string
	for range 2 {
		code, raw := p609DoWithAuth(t, h.HTTP.URL, h.HTTP.Client(), h.AdminCookie, h.CSRFCookie, http.MethodPost, base+"managed-files/dispatch",
			obj{"targets": []saltjob.ManagedFileSelection{sel}, "backup": true}, map[string]string{httpx.IdempotencyKeyHeader: "p609-console"})
		var job saltjob.ManagedFileJob
		if code != 202 || json.Unmarshal(raw, &job) != nil || len(job.JobID) != 32 || id != "" && id != job.JobID {
			t.Fatalf("console admission %d", code)
		}
		id = job.JobID
	}
	return id
}
