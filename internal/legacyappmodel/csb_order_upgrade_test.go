package legacyappmodel

import (
	"context"
	"database/sql"
	"testing"
)

func TestCSBUpgradeProtectsExistingCompletedAndConflictingReceipts(t *testing.T) {
	f := newCSBNativeFixture(t)
	ctx := t.Context()
	tx, err := f.s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var schema string
	if err := tx.QueryRowContext(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	site := *f.reader
	site.connection.SourceApp = "new-local-source"
	sites := map[string]*CSBOrderReader{"other-environment": &site}
	oldFingerprint := csbReadScope("archived-environment", "legacy-source", site.connection.ProviderApp, "GET", site.connection.Endpoint)
	addCSBOldReceipt(t, ctx, tx, "first-order", "known", "legacy-source", oldFingerprint, "success")
	addCSBOldReceipt(t, ctx, tx, "duplicate-one", "collision", "legacy-source", oldFingerprint, "success")
	addCSBOldReceipt(t, ctx, tx, "duplicate-two", "collision", "legacy-source", oldFingerprint, "running")
	addCSBOldReceipt(t, ctx, tx, "stale-site", "unrelated", "legacy-source", "other-site-fingerprint", "success")
	for range 2 {
		if err := RestoreCSBOrderOwners(ctx, tx, "archived-environment", schema, sites); err != nil {
			t.Fatal(err)
		}
	}
	owner := service{parameterEnvironment: "archived-environment"}
	ok, err := csbOwnsNumber(ctx, tx, &site, owner.csbOwner("legacy-app", "first-order", "first-order-compute"), "known")
	if err != nil || !ok {
		t.Fatal("finished order could not retain its original receipt when its own site mapping was absent", err)
	}
	for _, id := range []string{"duplicate-one", "duplicate-two", "new-native-order"} {
		ok, err = claimCSBNumber(ctx, tx, &site, owner.csbOwner("legacy-app", id, id+"-compute"), "collision")
		if err != nil || ok {
			t.Fatal("one of several historical owners gained the disputed number", id, err)
		}
	}
	ok, err = claimCSBNumber(ctx, tx, &site, "new-owner", "known")
	if err != nil || ok {
		t.Fatal("native write adopted a previously confirmed number", err)
	}
	ok, err = claimCSBNumber(ctx, tx, &site, "new-owner", "unrelated")
	if err != nil || !ok {
		t.Fatal("an unrelated site blocked a new order", err)
	}
}

func addCSBOldReceipt(t *testing.T, ctx context.Context, tx *sql.Tx, id, number, source, fingerprint, status string) {
	t.Helper()
	task := id + "-compute"
	o := document{"appId": "legacy-app", "id": id, "executor": csbResourceExecutor, "esImportState": esImportCSBApproved,
		"esImportSourceApp": source, "csbActor": "prior-admin", "csbScope": fingerprint, "csbTaskId": task, "providerJobId": number,
		"providerPhase": csbDonePhase, "status": "running"}
	step := document{"appId": "legacy-app", "opsId": id, "taskId": task, "taskType": "createEC2", "esImportState": esImportPending,
		"esImportSourceApp": source, "csbOrderReceipt": number, "status": status}
	if err := saveCSBOrder(ctx, tx, o, step); err != nil {
		t.Fatal(err)
	}
}
