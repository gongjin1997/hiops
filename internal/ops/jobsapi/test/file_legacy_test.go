package jobsapi_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"hiops/internal/keyring"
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
