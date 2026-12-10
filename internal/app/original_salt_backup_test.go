package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/node"
	"hiops/internal/node/salt"
	"hiops/internal/store"
)

func TestSaltFileBackupClaimScopeAndWorkerPostgres(t *testing.T) {
	f := newLifecycleDBFixture(t)
	app := f.server.legacyAppID()
	const host, asset = "backup-host", "asset-backup"
	const origin, source = "/opt/hiops/files/worker.conf", "salt://file/worker.conf"
	const version = origin + ".20260228102030"
	f.exec(`INSERT INTO ` + store.LegacyTablePrefix + `master_configs(id,endpoint,address,username,secret,properties,creator,updater) OVERRIDING SYSTEM VALUE
 VALUES(972,'https://127.0.0.1:1','192.0.2.222','fixture',decode('0011','hex'),'{}','fixture','fixture')`)
	f.exec(`INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES('cmdb_host_t',$1,jsonb_build_object(
 'id',$1::text,'appid',$2::text,'host_name',$3::text,'host_innerip','192.0.2.223','pip','972'))`, asset, app, host)
	f.exec(`INSERT INTO `+store.LegacyTablePrefix+`salt_minion_bindings(app_id,asset_id,host_name,host_ip,master_id,minion_id,actor)
 VALUES($1,$2,$3,'192.0.2.223',972,'backup-minion',$4)`, app, asset, host, f.actor)
	f.exec(`INSERT INTO `+store.LegacyTablePrefix+`salt_file_rules(app_id,asset_id,source,destination,sha256,grant_id,master_revision,actor)
 SELECT app_id,asset_id,$3,$4,$5,grant_id,1,$6 FROM `+store.LegacyTablePrefix+`salt_minion_bindings WHERE app_id=$1 AND asset_id=$2`,
		app, asset, source, origin, strings.Repeat("a", 64), f.actor)
	var grant string
	if err := f.server.DB.QueryRow("SELECT grant_id::text FROM "+store.LegacyTablePrefix+"salt_minion_bindings WHERE asset_id=$1", asset).Scan(&grant); err != nil {
		t.Fatal(err)
	}
	api := f.server.newOriginalAgentAPI()
	scope := saltScope{External: map[string]int64{grant: 1}}
	files, err := api.ReadSaltFilePresence(f.browser(), scope, []saltPresenceTarget{node.NewSaltPresenceTarget(host)}, origin)
	if err != nil || len(files) != 1 {
		t.Fatalf("read authorized rule: %v", err)
	}
	file := files[0]
	var httpErr *releaseError
	if _, err := api.BackupSaltTarget(f.browser(), scope, file, origin, version, true); !errors.As(err, &httpErr) || httpErr.Status != 404 {
		t.Fatalf("verification without a receipt must never create one: %v", err)
	}
	const clients = 8
	type claim struct {
		row saltBackupReceipt
		err error
	}
	claims := make(chan claim, clients)
	digest := strings.Repeat("b", 64)
	for range clients {
		go func() {
			row, err := api.ReserveSaltBackup(f.browser(), scope, file, origin, version, digest)
			claims <- claim{row, err}
		}()
	}
	var owner string
	var created int
	for range clients {
		got := <-claims
		if got.err != nil || got.row.Digest() != digest || got.row.Claim() == "" || !got.row.Live() ||
			owner != "" && owner != got.row.Claim() {
			t.Fatalf("version claim: %+v", got)
		}
		owner = got.row.Claim()
		if got.row.Created() {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("%d callers may write the same version", created)
	}
	again, err := api.ReserveSaltBackup(f.browser(), scope, file, origin, version, strings.Repeat("c", 64))
	if err != nil || again.Created() || again.Digest() != digest || again.Claim() != owner {
		t.Fatal("replay replaced the original checksum", again, err)
	}
	ruleHTTP := func(method, path string, body portalInput) portalInput {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, salt.SaltMinionFilesPath+path, bytes.NewReader(raw))
		r.Header.Set("X-HiOPS-Environment", "main")
		r.AddCookie(f.cookie)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		var data portalInput
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil {
			t.Fatal(w.Code, w.Body)
		}
		return data
	}
	collision := ruleHTTP("PUT", "", portalInput{"assetId": asset, "bindingVersion": grant, "expectedVersion": "", "source": source, "destination": version, "sha256": digest})
	if collision["code"] != "201" {
		t.Fatal("reserved backup could become a regular delivery destination", collision)
	}
	input := saltActionInput{Function: "cp.get_file", Client: "local_async", Targets: json.RawMessage(`["backup-host"]`), Args: []string{source, origin}}
	if _, err := api.SubmitSaltFile(f.browser(), scope, input); err != nil {
		t.Fatal(err)
	}
	work, err := f.server.claimSaltFile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	outcome := f.server.runSaltFileWork(t.Context(), work)
	if outcome.State() != "ready" {
		t.Fatal("worker did not defer to the active backup", outcome)
	}
	if err := f.server.finishSaltBackup(t.Context(), asset, version, owner, "unknown"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.server.currentSaltFileAuthority(t.Context(), work); err != nil {
		t.Fatal("settled backup continued blocking file delivery", err)
	}
	if _, err := api.ReserveSaltBackup(f.browser(), scope, file, origin, origin+".20260301121314", digest); !errors.As(err, &httpErr) || httpErr.Status != 409 {
		t.Fatal("backup overlapped with an active file distribution", err)
	}
	queryHistory := func() []any {
		return ruleHTTP("GET", "?assetId="+asset, nil)["data"].(map[string]any)["recentBackups"].([]any)
	}
	if recent := queryHistory(); len(recent) != 1 || recent[0].(map[string]any)["state"] != "unknown" {
		t.Fatal(recent)
	}
	f.exec("UPDATE "+store.LegacyTablePrefix+"salt_minion_bindings SET grant_id=gen_random_uuid() WHERE asset_id=$1", asset)
	if _, err := api.ReserveSaltBackup(f.browser(), scope, file, origin, version, ""); !errors.As(err, &httpErr) || httpErr.Status != 403 {
		t.Fatal("stale grant could inspect an old receipt", err)
	}
	if len(queryHistory()) != 0 {
		t.Fatal("new binding inherited the old backup history")
	}
}
